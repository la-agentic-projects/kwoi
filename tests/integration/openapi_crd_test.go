package integration

import (
	"encoding/json"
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
