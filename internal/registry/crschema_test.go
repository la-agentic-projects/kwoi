package registry

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/resources"
)

const testSchema = `{"type":"object","properties":{
"spec":{"type":"object","required":["size"],"properties":{
"size":{"type":"integer","minimum":1,"maximum":10},
"color":{"type":"string","enum":["red","blue"],"default":"red"},
"tags":{"type":"array","x-kubernetes-list-type":"set","items":{"type":"string"}},
"free":{"type":"object","x-kubernetes-preserve-unknown-fields":true}}},
"status":{"type":"object","properties":{"phase":{"type":"string","enum":["Pending","Ready"]}}}}}`

func mustMap(t testing.TB, s string) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// customRes returns a custom resource whose compiled schema is in the cache (no CRD needed).
func customRes(t testing.TB, sch map[string]any) *resources.Resource {
	t.Helper()
	h := SchemaHash(sch)
	if _, err, _ := cachedSchema(h, sch); err != nil {
		t.Fatal(err)
	}
	return &resources.Resource{GVK: schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Gadget"},
		GVR: schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "gadgets"}, Custom: true, Unstructured: true, HasStatus: true, SchemaHash: h}
}

func TestSchemaCacheSharedAndCompiledOnce(t *testing.T) {
	sch := mustMap(t, testSchema)
	h := SchemaHash(sch)
	var wg sync.WaitGroup
	got := make([]*crSchema, 32)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], _, _ = cachedSchema(h, mustMap(t, testSchema)) // equal schema, other map
		}(i)
	}
	wg.Wait()
	for _, s := range got {
		if s == nil || s != got[0] {
			t.Fatal("equal schemas must share one compiled schema")
		}
	}
	if s, _, ok := cachedSchema(h, nil); !ok || s != got[0] {
		t.Fatal("lookup without schema must hit the cache")
	}
	if _, _, ok := cachedSchema("missing", nil); ok {
		t.Fatal("unknown hash without schema must miss")
	}
}

func TestPruneDefaultValidate(t *testing.T) {
	r := New(cat)
	res := customRes(t, mustMap(t, testSchema))
	u := &unstructured.Unstructured{Object: mustMap(t, `{"apiVersion":"example.com/v1","kind":"Gadget",
		"metadata":{"name":"g","bogus":1},"spec":{"size":3,"extra":1,"free":{"a":{"b":1}}},"top":2}`)}
	unknown := r.PruneUnknown(nil, res, u)
	if strings.Join(unknown, ",") != "metadata.bogus,spec.extra,top" {
		t.Fatalf("unknown fields: %v", unknown)
	}
	if fmt.Sprint(u.Object["spec"]) != "map[color:red free:map[a:map[b:1]] size:3]" || u.Object["top"] != nil {
		t.Fatalf("pruned/defaulted object: %v", u.Object)
	}
	if errs := r.admitCustom(nil, res, u, nil, false); len(errs) != 0 {
		t.Fatalf("valid object rejected: %v", errs)
	}
	bad := &unstructured.Unstructured{Object: mustMap(t, `{"apiVersion":"example.com/v1","kind":"Gadget","metadata":{"name":"g"},
		"spec":{"size":11,"color":"green","tags":["a","a"]}}`)}
	errs := r.admitCustom(nil, res, bad, nil, false)
	var fields []string
	for _, e := range errs {
		fields = append(fields, e.Field)
	}
	if got := strings.Join(fields, ","); !strings.Contains(got, "spec.size") || !strings.Contains(got, "spec.color") || !strings.Contains(got, "spec.tags[1]") {
		t.Fatalf("errors: %v", errs)
	}
}

func TestValidationRatcheting(t *testing.T) {
	r := New(cat)
	loose := mustMap(t, testSchema)
	strict := mustMap(t, strings.Replace(testSchema, `"maximum":10`, `"maximum":4`, 1))
	old := &unstructured.Unstructured{Object: mustMap(t, `{"apiVersion":"example.com/v1","kind":"Gadget","metadata":{"name":"g"},"spec":{"size":5}}`)}
	if errs := r.admitCustom(nil, customRes(t, loose), old.DeepCopy(), nil, false); len(errs) != 0 {
		t.Fatal(errs)
	}
	res := customRes(t, strict)
	unrelated := old.DeepCopy()
	unrelated.Object["spec"].(map[string]any)["color"] = "blue"
	if errs := r.admitCustom(nil, res, unrelated, old, false); len(errs) != 0 {
		t.Fatalf("unchanged invalid value must ratchet: %v", errs)
	}
	changed := old.DeepCopy()
	changed.Object["spec"].(map[string]any)["size"] = int64(6)
	if errs := r.admitCustom(nil, res, changed, old, false); len(errs) != 1 || errs[0].Field != "spec.size" {
		t.Fatalf("changed invalid value must fail: %v", errs)
	}
	// Status writes validate only the status (against the status schema).
	st := old.DeepCopy()
	st.Object["status"] = map[string]any{"phase": "Bad"}
	if errs := r.admitCustom(nil, res, st, old, true); len(errs) != 1 || errs[0].Field != "status.phase" {
		t.Fatalf("status validation: %v", errs)
	}
}

func TestCRDSchemaValidation(t *testing.T) {
	crd := func(versions string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: mustMap(t, `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition",
			"metadata":{"name":"gadgets.example.com"},"spec":{"group":"example.com","scope":"Namespaced","names":{"plural":"gadgets","kind":"Gadget"},
			"versions":`+versions+`}}`)}
	}
	cases := []struct{ name, versions, want string }{
		{"valid", `[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":` + testSchema + `}}]`, ""},
		{"missing schema", `[{"name":"v1","served":true,"storage":true}]`, "spec.versions[0].schema.openAPIV3Schema: Required value"},
		{"non-structural", `[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{}}}}}]`,
			"spec.validation.openAPIV3Schema.properties[spec].type: Required value"},
		{"per-version path", `[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object"}}},
			{"name":"v2","served":true,"storage":false,"schema":{"openAPIV3Schema":{"type":"object","properties":{"a":{"type":"integer","default":"x"}}}}}]`,
			"spec.versions[1].schema.openAPIV3Schema.properties[a].default"},
	}
	for _, c := range cases {
		errs := validateCRD(crd(c.versions), nil)
		if got := errs.ToAggregate(); (c.want == "") != (got == nil) || (got != nil && !strings.Contains(got.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.name, got, c.want)
		}
	}
	// Updates do not revalidate an unchanged schema and require one only if all versions had one.
	old := crd(`[{"name":"v1","served":true,"storage":true}]`)
	if errs := validateCRD(crd(`[{"name":"v1","served":true,"storage":true}]`), old); len(errs) != 0 {
		t.Errorf("schema-less CRD update: %v", errs)
	}
}

// BenchmarkAdmitCustom measures pruning, defaulting and validation of one write of a custom
// resource with a 60-field schema (the cost added per custom resource write).
func BenchmarkAdmitCustom(b *testing.B) {
	props := []string{}
	obj := []string{}
	for i := 0; i < 20; i++ {
		props = append(props, fmt.Sprintf(`"s%d":{"type":"string","maxLength":64},"n%d":{"type":"integer","minimum":0},"o%d":{"type":"object","properties":{"x":{"type":"string","default":"d"}}}`, i, i, i))
		obj = append(obj, fmt.Sprintf(`"s%d":"value","n%d":%d,"o%d":{}`, i, i, i, i))
	}
	sch := mustMap(b, `{"type":"object","properties":{"spec":{"type":"object","properties":{`+strings.Join(props, ",")+`}}}}`)
	r := New(cat)
	res := customRes(b, sch)
	src := `{"apiVersion":"example.com/v1","kind":"Gadget","metadata":{"name":"g","namespace":"ns","labels":{"a":"b"}},"spec":{` + strings.Join(obj, ",") + `}}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		u := &unstructured.Unstructured{Object: mustMap(b, src)}
		b.StartTimer()
		if errs := r.admitCustom(nil, res, u, nil, false); len(errs) != 0 {
			b.Fatal(errs)
		}
	}
}
