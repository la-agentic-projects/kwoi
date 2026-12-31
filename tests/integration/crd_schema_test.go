package integration

import (
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

var sprocketGVR = schema.GroupVersionResource{Group: "schema.example.com", Version: "v1", Resource: "sprockets"}

const sprocketCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: sprockets.schema.example.com}
spec:
  group: schema.example.com
  scope: Namespaced
  names: {plural: sprockets, kind: Sprocket}
  versions:
  - name: v1
    served: true
    storage: true
    subresources: {status: {}}
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec:
            type: object
            required: [teeth]
            properties:
              teeth: {type: integer, minimum: 3}
              finish: {type: string, enum: [matte, gloss], default: matte}
          status:
            type: object
            properties:
              worn: {type: boolean}
`

// warnings collects response warnings (client-go WarningHandler).
type warnings struct {
	sync.Mutex
	msgs []string
}

func (w *warnings) HandleWarningHeader(_ int, _ string, msg string) {
	w.Lock()
	defer w.Unlock()
	w.msgs = append(w.msgs, msg)
}

func sprocket(name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "schema.example.com/v1", "kind": "Sprocket",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "spec": spec}}
}

// TestCustomResourceSchema: custom resources are pruned, defaulted and validated against the
// CRD schema in every cluster (with client-go; tests/compatibility compares with kind).
func TestCustomResourceSchema(t *testing.T) {
	for i := 0; i < 2; i++ { // two clusters with the same CRD share the compiled schema
		_, rc := newCluster(t, 0)
		w := &warnings{}
		rc.WarningHandler = w
		_, dc := clients(t, rc)
		installCRD(t, dc, sprocketCRD)
		res := dc.Resource(sprocketGVR).Namespace("default")

		got, err := res.Create(ctx, sprocket("s1", map[string]any{"teeth": int64(12), "bogus": true}), metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if spec := got.Object["spec"].(map[string]any); spec["finish"] != "matte" || spec["bogus"] != nil {
			t.Fatalf("cluster %d: not defaulted/pruned: %v", i, spec)
		}
		if strings.Join(w.msgs, ";") != `unknown field "spec.bogus"` {
			t.Fatalf("cluster %d: warnings %q", i, w.msgs)
		}

		_, err = res.Create(ctx, sprocket("s2", map[string]any{"teeth": int64(1), "finish": "chrome"}), metav1.CreateOptions{})
		if !apierrors.IsInvalid(err) {
			t.Fatalf("cluster %d: invalid object: want Invalid, got %v", i, err)
		}
		if msg := err.Error(); !strings.Contains(msg, "spec.teeth") || !strings.Contains(msg, `spec.finish: Unsupported value: "chrome"`) {
			t.Fatalf("cluster %d: %v", i, err)
		}

		_, err = res.Create(ctx, sprocket("s3", map[string]any{"teeth": int64(5), "x": 1}), metav1.CreateOptions{FieldValidation: "Strict"})
		if !apierrors.IsBadRequest(err) || !strings.Contains(err.Error(), `strict decoding error: unknown field "spec.x"`) {
			t.Fatalf("cluster %d: strict: %v", i, err)
		}

		if _, err := res.Patch(ctx, "s1", types.MergePatchType, []byte(`{"spec":{"teeth":2}}`), metav1.PatchOptions{}); !apierrors.IsInvalid(err) {
			t.Fatalf("cluster %d: invalid patch: want Invalid, got %v", i, err)
		}
		if _, err := res.Patch(ctx, "s1", types.MergePatchType, []byte(`{"status":{"worn":"yes"}}`), metav1.PatchOptions{}, "status"); !apierrors.IsInvalid(err) {
			t.Fatalf("cluster %d: invalid status: want Invalid, got %v", i, err)
		}
		st, err := res.Patch(ctx, "s1", types.MergePatchType, []byte(`{"status":{"worn":true}}`), metav1.PatchOptions{}, "status")
		if err != nil || st.Object["status"].(map[string]any)["worn"] != true {
			t.Fatalf("cluster %d: status: %v", i, err)
		}

		// Server-side apply: undeclared fields fail like kube-apiserver's typed patch (500).
		applied := sprocket("s4", map[string]any{"teeth": int64(4), "extra": 1})
		_, err = res.Apply(ctx, "s4", applied, metav1.ApplyOptions{FieldManager: "test"})
		if !apierrors.IsInternalError(err) || !strings.Contains(err.Error(), ".spec.extra: field not declared in schema") {
			t.Fatalf("cluster %d: apply with undeclared field: %v", i, err)
		}
		delete(applied.Object["spec"].(map[string]any), "extra")
		if got, err := res.Apply(ctx, "s4", applied, metav1.ApplyOptions{FieldManager: "test"}); err != nil || got.Object["spec"].(map[string]any)["finish"] != "matte" {
			t.Fatalf("cluster %d: apply: %v %v", i, err, got)
		}
	}
}

func TestCRDSchemaRequired(t *testing.T) {
	_, rc := newCluster(t, 0)
	_, dc := clients(t, rc)
	noSchema := fromYAML(t, strings.Replace(sprocketCRD, "    subresources: {status: {}}\n    schema:", "    subresources: {status: {}}\n    unused:", 1))
	_, err := dc.Resource(crdGVR).Create(ctx, noSchema, metav1.CreateOptions{})
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.versions[0].schema.openAPIV3Schema: Required value") {
		t.Fatalf("CRD without schema: %v", err)
	}
	nonStructural := fromYAML(t, strings.Replace(sprocketCRD, "teeth: {type: integer, minimum: 3}", "teeth: {minimum: 3}", 1))
	_, err = dc.Resource(crdGVR).Create(ctx, nonStructural, metav1.CreateOptions{})
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.validation.openAPIV3Schema.properties[spec].properties[teeth].type: Required value") {
		t.Fatalf("non-structural CRD: %v", err)
	}
}
