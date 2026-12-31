package integration

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/kube-openapi/pkg/util/proto"
)

const schemaCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: rules.monitoring.kwoi.dev}
spec:
  group: monitoring.kwoi.dev
  scope: Namespaced
  names: {plural: rules, singular: rule, kind: Rule, listKind: RuleList}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            properties:
              groups:
                type: array
                items:
                  type: object
                  properties:
                    name: {type: string}
                    interval: {type: string, nullable: true}
                    limit: {x-kubernetes-int-or-string: true, anyOf: [{type: integer}, {type: string}]}
                  required: [name]
                x-kubernetes-list-type: map
                x-kubernetes-list-map-keys: [name]
`

// TestCustomResourceOpenAPI: CRD schemas are published in /openapi/v2 and /openapi/v3, as
// Argo CD (server-side diff, GVK parser built from /openapi/v2) and kubectl explain need.
func TestCustomResourceOpenAPI(t *testing.T) {
	c, rc := newCluster(t, 0)
	cs, dc := clients(t, rc)
	installCRD(t, dc, schemaCRD)
	gvk := schema.GroupVersionKind{Group: "monitoring.kwoi.dev", Version: "v1", Kind: "Rule"}

	// v2 (protobuf, like client-go discovery): the same parser gitops-engine builds.
	var parser *managedfields.GvkParser
	eventually(t, 10*time.Second, "CRD schema in /openapi/v2", func() (bool, error) {
		doc, err := cs.Discovery().OpenAPISchema()
		if err != nil {
			return false, err
		}
		models, err := proto.NewOpenAPIData(doc)
		if err != nil {
			return false, err
		}
		parser, err = managedfields.NewGVKParser(models, false)
		return err == nil && parser.Type(gvk) != nil, err
	})
	if parser.Type(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}) == nil {
		t.Fatal("built-in types missing from v2 after adding a CRD")
	}

	// v3: a document for the custom group version containing the kind with its list-map keys.
	paths, err := cs.Discovery().OpenAPIV3().Paths()
	if err != nil {
		t.Fatal(err)
	}
	gv, ok := paths["apis/monitoring.kwoi.dev/v1"]
	if !ok {
		t.Fatalf("v3 paths: no custom group version")
	}
	raw, err := gv.Schema("application/json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	rule := d.Components.Schemas["dev.kwoi.monitoring.v1.Rule"]
	if rule == nil || d.Components.Schemas["io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta"] == nil {
		t.Fatalf("v3 schemas: %d entries, Rule present=%v", len(d.Components.Schemas), rule != nil)
	}
	if b, _ := json.Marshal(rule); !strings.Contains(string(b), `"x-kubernetes-list-map-keys":["name"]`) {
		t.Fatalf("v3 Rule schema lost list-map keys: %s", b)
	}

	// kubectl explain resolves the custom type.
	out, err := kubectl(t, c, "explain", "rules.spec.groups")
	if err != nil || !strings.Contains(out, "interval") {
		t.Fatalf("kubectl explain: %v\n%s", err, out)
	}

	// Clusters without CRDs keep serving the shared base document.
	_, rcPlain := newCluster(t, 0)
	csPlain, _ := clients(t, rcPlain)
	doc, err := csPlain.Discovery().OpenAPISchema()
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range doc.GetDefinitions().GetAdditionalProperties() {
		if strings.HasPrefix(def.GetName(), "dev.kwoi.monitoring") {
			t.Fatal("custom definition leaked into another cluster's OpenAPI")
		}
	}
}

// TestCustomResourceOpenAPINoRetention: OpenAPI documents of CRD sets that no live cluster
// uses are released (intermediate sets while CRDs are installed one by one, deleted clusters).
func TestCustomResourceOpenAPINoRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in -short mode")
	}
	// A large schema (~1.5 MB in v2+v3+protobuf per document) makes retention visible.
	var props strings.Builder
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&props, "                f%04d: {type: string, description: %q}\n", i, strings.Repeat("x", 120))
	}
	crd := func(i int) string {
		return fmt.Sprintf(`
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: big%[1]ds.retention.kwoi.dev}
spec:
  group: retention.kwoi.dev
  scope: Namespaced
  names: {plural: big%[1]ds, singular: big%[1]d, kind: Big%[1]d}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            properties:
%[2]s`, i, props.String())
	}
	heap := func() uint64 {
		var ms runtime.MemStats
		for i := 0; i < 3; i++ {
			runtime.GC()
		}
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}
	// Warm up one-time lazy initialization (CRD schema validation's CEL environment and
	// feature gates) so that only retained documents count.
	wc, wrc := newCluster(t, 0)
	_, wdc := clients(t, wrc)
	installCRD(t, wdc, crd(99))
	if err := sim.Clusters.Delete(wc.Name); err != nil {
		t.Fatal(err)
	}
	base := heap()
	for k := 0; k < 8; k++ {
		c, rc := newCluster(t, 0)
		cs, dc := clients(t, rc)
		for i := 0; i < 5; i++ { // 5 intermediate CRD sets per cluster
			installCRD(t, dc, crd(i))
			eventually(t, 10*time.Second, "openapi has new CRD", func() (bool, error) {
				doc, err := cs.Discovery().OpenAPISchema()
				if err != nil {
					return false, err
				}
				for _, d := range doc.GetDefinitions().GetAdditionalProperties() {
					if d.GetName() == fmt.Sprintf("dev.kwoi.retention.v1.Big%d", i) {
						return true, nil
					}
				}
				return false, fmt.Errorf("Big%d not yet published", i)
			})
		}
		if err := sim.Clusters.Delete(c.Name); err != nil {
			t.Fatal(err)
		}
	}
	after := heap()
	t.Logf("heap: %.1f MiB before, %.1f MiB after 40 CRD sets on 8 deleted clusters", float64(base)/(1<<20), float64(after)/(1<<20))
	// Retaining the documents would keep ~60 MB (40 sets × ~1.5 MB). Without retention the heap
	// still grows by 11–14 MiB locally and up to ~26 MiB in CI's etcd profile (noise).
	if after > base+40<<20 {
		t.Fatalf("OpenAPI documents retained: heap grew by %d MiB", (after-base)>>20)
	}
}
