// Package compatibility runs identical API operations against a real Kubernetes reference
// cluster and against KWOI and compares status codes, reasons and selected response fields.
//
// Requires KWOI_REFERENCE_KUBECONFIG (e.g. a kind cluster); skipped otherwise.
package compatibility

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/app"
	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/testenv"
)

type target struct {
	name string
	rc   *rest.Config
	http *http.Client
	ns   string
}

type result struct {
	Code     int
	Reason   string
	Fields   map[string]any
	Warnings []string
}

// norm replaces the target's namespace (part of per-target CRD groups) in string fields and
// adds the response warnings as field "warnings".
func (r result) norm(tg *target) result {
	if r.Fields == nil {
		r.Fields = map[string]any{}
	}
	for k, v := range r.Fields {
		if s, ok := v.(string); ok {
			r.Fields[k] = strings.ReplaceAll(s, tg.ns, "NS")
		}
	}
	var w []string
	for _, x := range r.Warnings {
		w = append(w, strings.ReplaceAll(x, tg.ns, "NS"))
	}
	r.Fields["warnings"] = w
	return r
}

func (t *target) do(method, path, contentType, body string) result {
	req, _ := http.NewRequest(method, strings.TrimSuffix(t.rc.Host, "/")+path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		return result{Code: -1, Reason: err.Error()}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	r := result{Code: resp.StatusCode, Fields: m, Warnings: resp.Header.Values("Warning")}
	if m != nil && m["kind"] == "Status" {
		r.Reason, _ = m["reason"].(string)
	}
	return r
}

// withToken returns a target that authenticates with a bearer token only (no client certificate).
func (t *target) withToken(token string) *target {
	rc := rest.AnonymousClientConfig(t.rc)
	rc.BearerToken = token
	tr, err := rest.TransportFor(rc)
	if err != nil {
		panic(err)
	}
	return &target{name: t.name, rc: rc, http: &http.Client{Transport: tr, Timeout: 30 * time.Second}, ns: t.ns}
}

func field(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func newTarget(t *testing.T, name string, rc *rest.Config) *target {
	tr, err := rest.TransportFor(rc)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{name: name, rc: rc, http: &http.Client{Transport: tr, Timeout: 30 * time.Second}, ns: fmt.Sprintf("compat-%d", time.Now().UnixNano()%1e6)}
	cs := kubernetes.NewForConfigOrDie(rc)
	_, err = cs.CoreV1().Namespaces().Create(context.Background(), nsObj(tg.ns), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.CoreV1().Namespaces().Delete(context.Background(), tg.ns, metav1.DeleteOptions{}) })
	return tg
}

func TestCompatibility(t *testing.T) {
	kc := os.Getenv("KWOI_REFERENCE_KUBECONFIG")
	if kc == "" {
		t.Skip("KWOI_REFERENCE_KUBECONFIG not set; reference comparison skipped")
	}
	refCfg, err := clientcmd.BuildConfigFromFlags("", kc)
	if err != nil {
		t.Fatal(err)
	}
	cfg := app.DefaultConfig()
	cfg.API.Listen = "127.0.0.1:0"
	t.Logf("storage: %s", testenv.Storage(&cfg, "compatibility"))
	sim, err := app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Stop(context.Background())
	ccfg := sim.Clusters.Defaults()
	ccfg.Nodes = 1 // like the single-node kind reference (DaemonSet counts)
	c, err := sim.Clusters.Create("compat", ccfg)
	if err != nil {
		t.Fatal(err)
	}
	cr := sim.Server.Credentials(c)
	kwoiCfg := &rest.Config{Host: cr.Server, BearerToken: cr.Token, TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}}
	time.Sleep(500 * time.Millisecond) // let both clusters create default ServiceAccounts
	targets := []*target{newTarget(t, "reference", refCfg), newTarget(t, "kwoi", kwoiCfg)}
	time.Sleep(time.Second)

	type scenario struct {
		name    string
		run     func(tg *target) result
		compare []string // additional dotted field paths to compare
	}
	cm := func(ns, name string, extra string) string {
		return fmt.Sprintf(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":%q,"namespace":%q%s},"data":{"a":"1"}}`, name, ns, extra)
	}
	deploy := func(ns string) string {
		return fmt.Sprintf(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"d","namespace":%q},"spec":{"replicas":1,"selector":{"matchLabels":{"a":"b"}},"template":{"metadata":{"labels":{"a":"b"}},"spec":{"containers":[{"name":"c","image":"nginx"}]}}}}`, ns)
	}
	const jsonCT, mergeCT, jsonPatchCT = "application/json", "application/merge-patch+json", "application/json-patch+json"
	scenarios := []scenario{
		{"get missing", func(tg *target) result {
			return tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/configmaps/missing", "", "")
		}, []string{"details.kind", "details.name", "message"}},
		{"create", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/configmaps", jsonCT, cm(tg.ns, "c1", ""))
		}, []string{"kind", "metadata.name", "metadata.generation", "data.a"}},
		{"create duplicate", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/configmaps", jsonCT, cm(tg.ns, "c1", ""))
		}, []string{"details.kind", "message"}},
		{"update stale resourceVersion", func(tg *target) result {
			return tg.do("PUT", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", jsonCT, cm(tg.ns, "c1", `,"resourceVersion":"1"`))
		}, []string{"message"}},
		{"update name mismatch", func(tg *target) result {
			return tg.do("PUT", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", jsonCT, cm(tg.ns, "other", ""))
		}, nil},
		{"create namespace mismatch", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/configmaps", jsonCT, cm("default", "c2", ""))
		}, []string{"message"}},
		{"create in missing namespace", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/does-not-exist/configmaps", jsonCT, cm("does-not-exist", "c3", ""))
		}, []string{"message", "details.kind"}},
		{"create invalid name", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/configmaps", jsonCT, cm(tg.ns, "Bad_Name", ""))
		}, []string{"details.kind"}},
		{"strict unknown field", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/configmaps?fieldValidation=Strict", jsonCT,
				`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"s"},"bogus":1}`)
		}, nil},
		{"dry-run create", func(tg *target) result {
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/configmaps?dryRun=All", jsonCT, cm(tg.ns, "dry", ""))
			g := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/configmaps/dry", "", "")
			r.Fields = map[string]any{"after": g.Code}
			return r
		}, []string{"after"}},
		{"merge patch", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", mergeCT, `{"data":{"b":"2"}}`)
		}, []string{"data.b", "data.a"}},
		{"json patch failing test", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", jsonPatchCT, `[{"op":"test","path":"/data/a","value":"zzz"}]`)
		}, nil},
		{"patch missing object", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/nope", mergeCT, `{"data":{"b":"2"}}`)
		}, []string{"details.kind"}},
		{"unsupported patch type", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", "application/x-unknown", `{}`)
		}, nil},
		{"list", func(tg *target) result {
			r := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/configmaps", "", "")
			items, _ := r.Fields["items"].([]any)
			first, _ := items[0].(map[string]any)
			r.Fields = map[string]any{"kind": r.Fields["kind"], "itemHasKind": first["kind"] != nil, "hasRV": field(r.Fields, "metadata", "resourceVersion") != nil}
			return r
		}, []string{"kind", "itemHasKind", "hasRV"}},
		{"create deployment generation", func(tg *target) result {
			return tg.do("POST", "/apis/apps/v1/namespaces/"+tg.ns+"/deployments", jsonCT, deploy(tg.ns))
		}, []string{"metadata.generation", "spec.strategy.type", "spec.revisionHistoryLimit", "spec.progressDeadlineSeconds", "spec.template.spec.containers.0.imagePullPolicy"}},
		{"scale subresource", func(tg *target) result {
			return tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/deployments/d/scale", "", "")
		}, []string{"kind", "apiVersion", "spec.replicas", "status.selector"}},
		{"delete", func(tg *target) result {
			return tg.do("DELETE", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", "", "")
		}, []string{"kind", "status", "details.name", "details.kind"}},
		{"delete missing", func(tg *target) result {
			return tg.do("DELETE", "/api/v1/namespaces/"+tg.ns+"/configmaps/c1", "", "")
		}, nil},
		{"invalid propagation policy", func(tg *target) result {
			return tg.do("DELETE", "/apis/apps/v1/namespaces/"+tg.ns+"/deployments/d?propagationPolicy=Sideways", "", "")
		}, nil},
		{"server-side apply create", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/ssa?fieldManager=alice", "application/apply-patch+yaml",
				`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"ssa"},"data":{"k":"1"}}`)
		}, []string{"data.k", "metadata.managedFields.0.manager", "metadata.managedFields.0.operation"}},
		{"server-side apply conflict", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/ssa?fieldManager=bob", "application/apply-patch+yaml",
				`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"ssa"},"data":{"k":"2"}}`)
		}, []string{"details.causes.0.reason", "details.causes.0.field"}},
		{"server-side apply force", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/ssa?fieldManager=bob&force=true", "application/apply-patch+yaml",
				`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"ssa"},"data":{"k":"2"}}`)
		}, []string{"data.k"}},
		{"server-side apply without fieldManager", func(tg *target) result {
			return tg.do("PATCH", "/api/v1/namespaces/"+tg.ns+"/configmaps/ssa2", "application/apply-patch+yaml",
				`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"ssa2"}}`)
		}, nil},
		{"create CRD", func(tg *target) result {
			crd := fmt.Sprintf(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"widgets.%s.example.com"},
"spec":{"group":"%s.example.com","scope":"Namespaced","names":{"plural":"widgets","kind":"Widget"},
"versions":[{"name":"v1alpha1","served":true,"storage":false,"schema":{"openAPIV3Schema":{"type":"object","x-kubernetes-preserve-unknown-fields":true}}},
{"name":"v1","served":true,"storage":true,"subresources":{"status":{}},"schema":{"openAPIV3Schema":{"type":"object","x-kubernetes-preserve-unknown-fields":true}}}]}}`, tg.ns, tg.ns)
			r := tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT, crd)
			time.Sleep(3 * time.Second) // establishment is asynchronous on both servers
			g := tg.do("GET", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets."+tg.ns+".example.com", "", "")
			r.Fields = map[string]any{"finalizers": field(r.Fields, "metadata", "finalizers"), "finalizersLater": field(g.Fields, "metadata", "finalizers"),
				"accepted": field(g.Fields, "status", "acceptedNames", "kind"),
				"stored":   field(g.Fields, "status", "storedVersions")}
			return r
		}, []string{"finalizers", "finalizersLater", "accepted", "stored"}},
		{"create custom resource", func(tg *target) result {
			return tg.do("POST", "/apis/"+tg.ns+".example.com/v1/namespaces/"+tg.ns+"/widgets", jsonCT,
				`{"apiVersion":"`+tg.ns+`.example.com/v1","kind":"Widget","metadata":{"name":"w1"},"spec":{"size":3},"status":{"phase":"x"}}`)
		}, []string{"kind", "metadata.generation", "spec.size", "status"}},
		{"custom resource other version", func(tg *target) result {
			r := tg.do("GET", "/apis/"+tg.ns+".example.com/v1alpha1/namespaces/"+tg.ns+"/widgets/w1", "", "")
			av, _ := r.Fields["apiVersion"].(string)
			r.Fields["version"] = av[strings.LastIndex(av, "/")+1:]
			return r
		}, []string{"version", "spec.size"}},
		{"custom resource strategic merge patch", func(tg *target) result {
			return tg.do("PATCH", "/apis/"+tg.ns+".example.com/v1/namespaces/"+tg.ns+"/widgets/w1", "application/strategic-merge-patch+json", `{"spec":{"size":4}}`)
		}, nil},
		{"custom resource merge patch generation", func(tg *target) result {
			return tg.do("PATCH", "/apis/"+tg.ns+".example.com/v1/namespaces/"+tg.ns+"/widgets/w1", mergeCT, `{"spec":{"size":4},"status":{"phase":"ignored"}}`)
		}, []string{"metadata.generation", "spec.size", "status"}},
		{"custom resource status patch", func(tg *target) result {
			return tg.do("PATCH", "/apis/"+tg.ns+".example.com/v1/namespaces/"+tg.ns+"/widgets/w1/status", mergeCT, `{"spec":{"size":9},"status":{"phase":"Ready"}}`)
		}, []string{"metadata.generation", "spec.size", "status.phase"}},
		{"delete CRD", func(tg *target) result {
			r := tg.do("DELETE", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/widgets."+tg.ns+".example.com", "", "")
			time.Sleep(3 * time.Second)
			g := tg.do("GET", "/apis/"+tg.ns+".example.com/v1/namespaces/"+tg.ns+"/widgets", "", "")
			r.Fields = map[string]any{"listAfter": g.Code}
			return r
		}, []string{"listAfter"}},
		// CRD schema validation (pruning, defaulting, validation, ratcheting).
		{"create CRD without schema", func(tg *target) result {
			return tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT, crdJSON(tg, "noschemas", "NoSchema", "")).norm(tg)
		}, []string{"message"}},
		{"create CRD with non-structural schema", func(tg *target) result {
			return tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT,
				crdJSON(tg, "nonstructurals", "NonStructural", `,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"properties":{"a":{"type":"string"}}}}}}`)).norm(tg)
		}, []string{"message"}},
		{"create CRD without root type", func(tg *target) result {
			return tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT,
				crdJSON(tg, "roottypes", "RootType", `,"schema":{"openAPIV3Schema":{"properties":{"spec":{"type":"object"}}}}`)).norm(tg)
		}, []string{"message"}},
		{"create CRD with invalid default", func(tg *target) result {
			return tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT,
				crdJSON(tg, "baddefaults", "BadDefault", `,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"type":"object","properties":{"a":{"type":"integer","default":"x"}}}}}}`)).norm(tg)
		}, []string{"message"}},
		{"create CRD with preserveUnknownFields", func(tg *target) result {
			crd := strings.Replace(crdJSON(tg, "preserves", "Preserve", `,"schema":{"openAPIV3Schema":{"type":"object"}}`), `"scope"`, `"preserveUnknownFields":true,"scope"`, 1)
			return tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT, crd).norm(tg)
		}, []string{"message"}},
		{"create CRD with schema", func(tg *target) result {
			r := tg.do("POST", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions", jsonCT, crdJSON(tg, "gadgets", "Gadget", gadgetSchema))
			time.Sleep(3 * time.Second) // establishment is asynchronous on both servers
			return r
		}, nil},
		{"custom resource unknown fields", func(tg *target) result {
			return tg.do("POST", gadgets(tg, ""), jsonCT,
				gadget(tg, "g1", `"bogusmeta":1`, `"spec":{"size":3,"extra":1,"free":{"a":{"b":1}}},"bogus":2,"status":{"phase":"Ready"}`)).norm(tg)
		}, []string{"warnings", "spec", "status", "bogus", "metadata.bogusmeta"}},
		{"custom resource unknown fields strict", func(tg *target) result {
			return tg.do("POST", gadgets(tg, "?fieldValidation=Strict"), jsonCT,
				gadget(tg, "g2", `"bogusmeta":1`, `"spec":{"size":3,"extra":1},"bogus":2`)).norm(tg)
		}, []string{"message"}},
		{"custom resource unknown fields ignored", func(tg *target) result {
			return tg.do("POST", gadgets(tg, "?fieldValidation=Ignore"), jsonCT, gadget(tg, "g3", "", `"spec":{"size":3,"extra":1}`)).norm(tg)
		}, []string{"warnings", "spec"}},
		{"custom resource invalid values", func(tg *target) result {
			r := tg.do("POST", gadgets(tg, ""), jsonCT,
				gadget(tg, "g4", "", `"spec":{"size":"x","color":"green","tags":["a","a"],"labels":{"k":1},"name":"ABCDEFG"}`)).norm(tg)
			// The order of schema errors is not deterministic, not even in kube-apiserver.
			var causes []string
			cs, _ := field(r.Fields, "details", "causes").([]any)
			for _, c := range cs {
				cm, _ := c.(map[string]any)
				causes = append(causes, fmt.Sprint(cm["reason"], " ", cm["field"], ": ", cm["message"]))
			}
			sort.Strings(causes)
			r.Fields["causes"] = causes
			return r
		}, []string{"causes"}},
		{"custom resource missing required field", func(tg *target) result {
			return tg.do("POST", gadgets(tg, ""), jsonCT, gadget(tg, "g5", "", `"spec":{}`)).norm(tg)
		}, []string{"message"}},
		{"custom resource above maximum", func(tg *target) result {
			return tg.do("POST", gadgets(tg, ""), jsonCT, gadget(tg, "g6", "", `"spec":{"size":11}`)).norm(tg)
		}, []string{"message"}},
		{"custom resource null defaulted", func(tg *target) result {
			return tg.do("POST", gadgets(tg, ""), jsonCT, gadget(tg, "g7", "", `"spec":{"size":1,"color":null}`)).norm(tg)
		}, []string{"spec"}},
		{"custom resource merge patch unknown field", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g1"), mergeCT, `{"spec":{"y":1,"size":4}}`).norm(tg)
		}, []string{"warnings", "spec", "metadata.generation"}},
		{"custom resource merge patch invalid", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g1"), mergeCT, `{"spec":{"size":0}}`).norm(tg)
		}, []string{"message"}},
		{"custom resource put invalid", func(tg *target) result {
			g := tg.do("GET", gadgets(tg, "/g1"), "", "")
			rv, _ := field(g.Fields, "metadata", "resourceVersion").(string)
			return tg.do("PUT", gadgets(tg, "/g1"), jsonCT, gadget(tg, "g1", `"resourceVersion":"`+rv+`"`, `"spec":{"color":"pink","size":2}`)).norm(tg)
		}, []string{"message"}},
		{"custom resource status invalid", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g1/status"), mergeCT, `{"status":{"phase":"Bad","x":1}}`).norm(tg)
		}, []string{"message", "warnings"}},
		{"custom resource status valid", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g1/status"), mergeCT, `{"spec":{"size":9},"status":{"phase":"Pending","x":1}}`).norm(tg)
		}, []string{"warnings", "spec", "status"}},
		{"custom resource apply unknown field", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g8?fieldManager=t"), "application/apply-patch+yaml", gadget(tg, "g8", "", `"spec":{"size":2,"extra":1}`)).norm(tg)
		}, []string{"message"}},
		{"custom resource apply unknown fields", func(tg *target) result {
			r := tg.do("PATCH", gadgets(tg, "/g8?fieldManager=t&fieldValidation=Ignore"), "application/apply-patch+yaml",
				gadget(tg, "g8", `"namespace":"`+tg.ns+`","bogusmeta":1`, `"spec":{"size":2,"aa":2},"top":1`)).norm(tg)
			// kube-apiserver reports a varying subset of several undeclared fields (seen: 1 of 3,
			// 3 of 3): compare the prefix and that every reported path is an undeclared field.
			msg, _ := r.Fields["message"].(string)
			prefix, rest, _ := strings.Cut(msg, "): ")
			r.Fields["prefix"] = prefix
			ok := rest != ""
			for _, line := range strings.Split(strings.TrimPrefix(rest, "errors:"), "\n") {
				if line = strings.TrimSpace(line); line == "" {
					continue
				}
				path, what, _ := strings.Cut(line, ": ")
				ok = ok && what == "field not declared in schema" && (path == ".metadata.bogusmeta" || path == ".spec.aa" || path == ".top")
			}
			r.Fields["onlyUndeclared"] = ok
			return r
		}, []string{"prefix", "onlyUndeclared"}},
		{"custom resource apply invalid", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g9?fieldManager=t"), "application/apply-patch+yaml", gadget(tg, "g9", "", `"spec":{"size":20}`)).norm(tg)
		}, []string{"message"}},
		{"custom resource apply defaults", func(tg *target) result {
			return tg.do("PATCH", gadgets(tg, "/g10?fieldManager=t"), "application/apply-patch+yaml", gadget(tg, "g10", "", `"spec":{"size":2,"free":{"x":1}}`)).norm(tg)
		}, []string{"spec"}},
		{"custom resource validation ratcheting", func(tg *target) result {
			if r := tg.do("POST", gadgets(tg, ""), jsonCT, gadget(tg, "g20", "", `"spec":{"size":5}`)); r.Code != http.StatusCreated {
				return r
			}
			r := tg.do("PATCH", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/gadgets."+tg.ns+".example.com", jsonPatchCT,
				`[{"op":"replace","path":"/spec/versions/0/schema/openAPIV3Schema/properties/spec/properties/size/maximum","value":4}]`)
			if r.Code != http.StatusOK {
				return r
			}
			time.Sleep(3 * time.Second) // the new schema is served asynchronously
			unrelated := tg.do("PATCH", gadgets(tg, "/g20"), mergeCT, `{"spec":{"color":"blue"}}`)
			changed := tg.do("PATCH", gadgets(tg, "/g20"), mergeCT, `{"spec":{"size":6}}`).norm(tg)
			r.Fields = map[string]any{"unrelated": unrelated.Code, "changed": changed.Code, "changedMessage": changed.Fields["message"]}
			return r
		}, []string{"unrelated", "changed", "changedMessage"}},
		{"CRD update with invalid default", func(tg *target) result {
			// A changed schema is validated again (unchanged versions are not).
			return tg.do("PATCH", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/gadgets."+tg.ns+".example.com", jsonPatchCT,
				`[{"op":"add","path":"/spec/versions/0/schema/openAPIV3Schema/properties/spec/properties/n","value":{"type":"integer","default":"x"}}]`).norm(tg)
		}, []string{"message"}},
		{"delete CRD with schema", func(tg *target) result {
			return tg.do("DELETE", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/gadgets."+tg.ns+".example.com", "", "")
		}, nil},
		{"persistent volume of a bound claim", func(tg *target) result {
			// kind provisions with local-path (WaitForFirstConsumer: the pod triggers binding);
			// KWOI binds at once. Compared: the PersistentVolume and its reclaim.
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/persistentvolumeclaims", jsonCT,
				`{"apiVersion":"v1","kind":"PersistentVolumeClaim","metadata":{"name":"data"},"spec":{"storageClassName":"standard","accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}}}}`)
			if r.Code != http.StatusCreated {
				return r
			}
			tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/pods", jsonCT, fmt.Sprintf(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"pvuser","namespace":%q},"spec":{"terminationGracePeriodSeconds":0,"containers":[{"name":"c","image":"registry.k8s.io/pause:3.10","volumeMounts":[{"name":"d","mountPath":"/d"}]}],"volumes":[{"name":"d","persistentVolumeClaim":{"claimName":"data"}}]}}`, tg.ns))
			var pvc result
			for start := time.Now(); time.Since(start) < 90*time.Second; time.Sleep(time.Second) {
				if pvc = tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/persistentvolumeclaims/data", "", ""); field(pvc.Fields, "status", "phase") == "Bound" {
					break
				}
			}
			volume, _ := field(pvc.Fields, "spec", "volumeName").(string)
			pv := tg.do("GET", "/api/v1/persistentvolumes/"+volume, "", "")
			pv.Fields["claimUIDMatches"] = field(pv.Fields, "spec", "claimRef", "uid") == field(pvc.Fields, "metadata", "uid")
			pv.Fields["nameIsPVCUID"] = volume == "pvc-"+fmt.Sprint(field(pvc.Fields, "metadata", "uid"))
			tg.do("DELETE", "/api/v1/namespaces/"+tg.ns+"/pods/pvuser", "", "")
			tg.do("DELETE", "/api/v1/namespaces/"+tg.ns+"/persistentvolumeclaims/data", "", "")
			pv.Fields["gone"] = false
			for start := time.Now(); time.Since(start) < 90*time.Second; time.Sleep(time.Second) {
				if g := tg.do("GET", "/api/v1/persistentvolumes/"+volume, "", ""); g.Code == http.StatusNotFound {
					pv.Fields["gone"] = true
					break
				}
			}
			return pv
		}, []string{"kind", "metadata.finalizers", "spec.accessModes", "spec.capacity", "spec.persistentVolumeReclaimPolicy", "spec.storageClassName",
			"spec.volumeMode", "spec.claimRef.kind", "spec.claimRef.apiVersion", "spec.claimRef.name", "status.phase", "claimUIDMatches", "nameIsPVCUID", "gone"}},
		{"create validating webhook configuration", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/validatingwebhookconfigurations", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingWebhookConfiguration","metadata":{"name":"`+tg.ns+`"},"webhooks":[{"name":"v.kwoi.dev","admissionReviewVersions":["v1"],"sideEffects":"None","clientConfig":{"url":"https://example.invalid/v"},"rules":[{"operations":["CREATE"],"apiGroups":[""],"apiVersions":["v1"],"resources":["configmaps"]}],"namespaceSelector":{"matchLabels":{"never":"match"}}}]}`)
		}, []string{"kind", "metadata.generation", "webhooks.0.timeoutSeconds", "webhooks.0.failurePolicy", "webhooks.0.matchPolicy", "webhooks.0.objectSelector", "webhooks.0.rules.0.scope"}},
		{"create mutating webhook configuration", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/mutatingwebhookconfigurations", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"MutatingWebhookConfiguration","metadata":{"name":"`+tg.ns+`"},"webhooks":[{"name":"m.kwoi.dev","admissionReviewVersions":["v1"],"sideEffects":"None","clientConfig":{"url":"https://example.invalid/m"},"rules":[{"operations":["CREATE"],"apiGroups":[""],"apiVersions":["v1"],"resources":["configmaps"]}],"namespaceSelector":{"matchLabels":{"never":"match"}}}]}`)
		}, []string{"kind", "metadata.generation", "webhooks.0.timeoutSeconds", "webhooks.0.reinvocationPolicy", "webhooks.0.matchPolicy"}},
		{"delete webhook configurations", func(tg *target) result {
			r := tg.do("DELETE", "/apis/admissionregistration.k8s.io/v1/validatingwebhookconfigurations/"+tg.ns, "", "")
			m := tg.do("DELETE", "/apis/admissionregistration.k8s.io/v1/mutatingwebhookconfigurations/"+tg.ns, "", "")
			r.Fields = map[string]any{"mutatingDelete": m.Code}
			return r
		}, []string{"mutatingDelete"}},
		{"create validating admission policy", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingAdmissionPolicy","metadata":{"name":"`+tg.ns+`"},"spec":{"matchConstraints":{"resourceRules":[{"apiGroups":["apps"],"apiVersions":["v1"],"operations":["CREATE"],"resources":["deployments"]}]},"validations":[{"expression":"object.spec.replicas <= 5"}]}}`)
		}, []string{"kind", "metadata.generation", "spec.failurePolicy", "spec.matchConstraints.matchPolicy", "spec.matchConstraints.namespaceSelector", "spec.matchConstraints.objectSelector", "spec.matchConstraints.resourceRules.0.scope"}},
		{"update validating admission policy spec bumps generation", func(tg *target) result {
			return tg.do("PATCH", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/"+tg.ns, mergeCT, `{"spec":{"failurePolicy":"Ignore"}}`)
		}, []string{"metadata.generation", "spec.failurePolicy"}},
		{"create validating admission policy binding", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingAdmissionPolicyBinding","metadata":{"name":"`+tg.ns+`"},"spec":{"policyName":"`+tg.ns+`","validationActions":["Deny"],"matchResources":{"resourceRules":[{"apiGroups":["apps"],"apiVersions":["v1"],"operations":["CREATE"],"resources":["deployments"]}]}}}`)
		}, []string{"kind", "metadata.generation", "spec.matchResources.matchPolicy", "spec.matchResources.namespaceSelector", "spec.matchResources.resourceRules.0.scope"}},
		{"binding without policyName is invalid", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"ValidatingAdmissionPolicyBinding","metadata":{"name":"`+tg.ns+`-x"},"spec":{"validationActions":["Deny"]}}`)
		}, []string{"reason"}},
		{"create mutating admission policy", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/mutatingadmissionpolicies", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"MutatingAdmissionPolicy","metadata":{"name":"`+tg.ns+`"},"spec":{"reinvocationPolicy":"Never","matchConstraints":{"resourceRules":[{"apiGroups":[""],"apiVersions":["v1"],"operations":["CREATE"],"resources":["configmaps"]}]},"mutations":[{"patchType":"ApplyConfiguration","applyConfiguration":{"expression":"Object{metadata: Object.metadata{labels: {\"a\": \"b\"}}}"}}]}}`)
		}, []string{"kind", "metadata.generation", "spec.failurePolicy", "spec.matchConstraints.matchPolicy", "spec.matchConstraints.objectSelector"}},
		{"mutating admission policy without reinvocationPolicy is invalid", func(tg *target) result {
			return tg.do("POST", "/apis/admissionregistration.k8s.io/v1/mutatingadmissionpolicies", jsonCT,
				`{"apiVersion":"admissionregistration.k8s.io/v1","kind":"MutatingAdmissionPolicy","metadata":{"name":"`+tg.ns+`-x"},"spec":{"mutations":[{"patchType":"ApplyConfiguration","applyConfiguration":{"expression":"Object{}"}}]}}`)
		}, []string{"reason"}},
		{"delete admission policies", func(tg *target) result {
			r := tg.do("DELETE", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings/"+tg.ns, "", "")
			p := tg.do("DELETE", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/"+tg.ns, "", "")
			m := tg.do("DELETE", "/apis/admissionregistration.k8s.io/v1/mutatingadmissionpolicies/"+tg.ns, "", "")
			r.Fields = map[string]any{"policyDelete": p.Code, "mutatingDelete": m.Code}
			return r
		}, []string{"policyDelete", "mutatingDelete"}},
		{"create certificate signing request", func(tg *target) result {
			return tg.do("POST", "/apis/certificates.k8s.io/v1/certificatesigningrequests", jsonCT, csrJSON(tg.ns, csrPEM, `"usages":["client auth"]`))
		}, []string{"kind", "metadata.generation", "spec.signerName", "spec.usages", "status"}},
		{"approve certificate signing request", func(tg *target) result {
			get := tg.do("GET", "/apis/certificates.k8s.io/v1/certificatesigningrequests/"+tg.ns, "", "")
			o := get.Fields
			o["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Approved", "status": "True", "reason": "E2E", "message": "approved"}}}
			o["spec"].(map[string]any)["signerName"] = "example.com/ignored" // approval ignores spec changes
			b, _ := json.Marshal(o)
			return tg.do("PUT", "/apis/certificates.k8s.io/v1/certificatesigningrequests/"+tg.ns+"/approval", jsonCT, string(b))
		}, []string{"spec.signerName", "status.conditions.0.type", "status.conditions.0.status", "status.conditions.0.reason"}},
		{"certificate signing request keeps its spec", func(tg *target) result {
			return tg.do("PATCH", "/apis/certificates.k8s.io/v1/certificatesigningrequests/"+tg.ns, mergeCT, `{"spec":{"usages":["server auth"]},"metadata":{"labels":{"a":"b"}}}`)
		}, []string{"spec.usages", "metadata.labels", "status.conditions.0.type"}},
		{"certificate signing request with a bad request", func(tg *target) result {
			return tg.do("POST", "/apis/certificates.k8s.io/v1/certificatesigningrequests", jsonCT, csrJSON(tg.ns+"-bad", []byte("hello"), `"usages":["client auth"]`))
		}, []string{"reason"}},
		{"certificate signing request without usages", func(tg *target) result {
			return tg.do("POST", "/apis/certificates.k8s.io/v1/certificatesigningrequests", jsonCT, csrJSON(tg.ns+"-nousages", csrPEM, `"usages":[]`))
		}, []string{"reason"}},
		{"delete certificate signing request", func(tg *target) result {
			return tg.do("DELETE", "/apis/certificates.k8s.io/v1/certificatesigningrequests/"+tg.ns, "", "")
		}, nil},
		{"pod default tolerations", func(tg *target) result {
			// DefaultTolerationSeconds admission: only the missing not-ready toleration is added.
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/pods", jsonCT, `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"tol"},
"spec":{"tolerations":[{"key":"node.kubernetes.io/unreachable","operator":"Exists","effect":"NoExecute","tolerationSeconds":30}],
"containers":[{"name":"c","image":"registry.k8s.io/pause:3.10"}]}}`)
		}, []string{"spec.tolerations"}},
		{"image pull failure and progress deadline", func(tg *target) result {
			// Task 17: pulls from a .invalid registry fail; the rollout exceeds its deadline.
			r := tg.do("POST", "/apis/apps/v1/namespaces/"+tg.ns+"/deployments", jsonCT, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"pull"},
"spec":{"replicas":1,"progressDeadlineSeconds":10,"selector":{"matchLabels":{"app":"pull"}},"template":{"metadata":{"labels":{"app":"pull"}},
"spec":{"containers":[{"name":"c","image":"kwoi.invalid/missing:1"}]}}}}`)
			if r.Code != http.StatusCreated {
				return r
			}
			var d result
			cond := func(t string) map[string]any {
				cs, _ := field(d.Fields, "status", "conditions").([]any)
				for _, c := range cs {
					if m, _ := c.(map[string]any); m["type"] == t {
						return m
					}
				}
				return nil
			}
			for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
				d = tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/deployments/pull", "", "")
				if c := cond("Progressing"); c != nil && c["reason"] == "ProgressDeadlineExceeded" {
					break
				}
			}
			pods := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods?labelSelector=app%3Dpull", "", "")
			items, _ := pods.Fields["items"].([]any)
			out := map[string]any{"pods": len(items)}
			for k, c := range map[string]map[string]any{"progressing": cond("Progressing"), "available": cond("Available")} {
				if c != nil {
					msg, _ := c["message"].(string)
					if i, j := strings.Index(msg, `"`), strings.LastIndex(msg, `"`); i >= 0 && j > i {
						msg = msg[:i] + `"RS"` + msg[j+1:] // ReplicaSet name
					}
					out[k] = fmt.Sprintf("%v/%v/%s", c["status"], c["reason"], msg)
				}
			}
			out["unavailableReplicas"] = field(d.Fields, "status", "unavailableReplicas")
			if len(items) == 1 {
				p, _ := items[0].(map[string]any)
				out["phase"] = field(p, "status", "phase")
				conds, _ := field(p, "status", "conditions").([]any)
				for _, c := range conds {
					m, _ := c.(map[string]any)
					out["pod"+fmt.Sprint(m["type"])] = fmt.Sprintf("%v/%v/%v", m["status"], m["reason"], m["message"])
				}
				css, _ := field(p, "status", "containerStatuses").([]any)
				if len(css) == 1 {
					cs, _ := css[0].(map[string]any)
					reason := fmt.Sprint(field(cs, "state", "waiting", "reason"))
					if reason == "ErrImagePull" || reason == "ImagePullBackOff" {
						reason = "ErrImagePull|ImagePullBackOff" // alternates over time in both
					}
					out["waiting"] = reason
					out["container"] = fmt.Sprintf("ready=%v started=%v restarts=%v imageID=%q", cs["ready"], cs["started"], cs["restartCount"], cs["imageID"])
				}
			}
			d.Fields = out
			return d
		}, []string{"pods", "progressing", "available", "unavailableReplicas", "phase", "podReady", "podContainersReady", "podPodScheduled",
			"podInitialized", "podPodReadyToStartContainers", "waiting", "container"}},
		{"create job defaults", func(tg *target) result {
			r := tg.do("POST", "/apis/batch/v1/namespaces/"+tg.ns+"/jobs", jsonCT, jobJSON("defaults", "", "exit 0"))
			uid := field(r.Fields, "metadata", "uid")
			sel, _ := field(r.Fields, "spec", "selector", "matchLabels").(map[string]any)
			tl, _ := field(r.Fields, "spec", "template", "metadata", "labels").(map[string]any)
			ml, _ := field(r.Fields, "metadata", "labels").(map[string]any)
			r.Fields["selectorIsUID"] = len(sel) == 1 && sel["batch.kubernetes.io/controller-uid"] == uid
			r.Fields["templateLabels"] = labelKeys(tl, uid)
			r.Fields["jobLabels"] = labelKeys(ml, uid)
			return r
		}, []string{"selectorIsUID", "templateLabels", "jobLabels", "spec.backoffLimit", "spec.completions", "spec.parallelism",
			"spec.completionMode", "spec.suspend", "spec.manualSelector", "spec.podReplacementPolicy"}},
		{"job completes", func(tg *target) result {
			return runJob(tg, jobJSON("done", `"completions":2,"parallelism":1,`, "exit 0"), "Complete")
		}, jobCompare},
		{"indexed job completes", func(tg *target) result {
			return runJob(tg, jobJSON("indexed", `"completions":2,"parallelism":2,"completionMode":"Indexed",`, "exit 0"), "Complete")
		}, append([]string{"status.completedIndexes", "podHostname", "podEnv", "podIndexLabel"}, jobCompare...)},
		{"job backoff limit", func(tg *target) result {
			if tg.name == "kwoi" { // the simulator runs no commands: make container starts fail
				_, _ = sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.Workload = &cluster.WorkloadFaults{PodFailureRate: 1}; return nil })
				defer sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.Workload = nil; return nil })
			}
			return runJob(tg, jobJSON("fail", `"backoffLimit":1,`, "exit 1"), "Failed")
		}, jobCompare},
		{"deployment pod-template-hash", func(tg *target) result {
			r := tg.do("POST", "/apis/apps/v1/namespaces/"+tg.ns+"/deployments", jsonCT, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"hash"},
"spec":{"replicas":1,"selector":{"matchLabels":{"app":"hash"}},"template":{"metadata":{"labels":{"app":"hash"}},"spec":{"containers":[{"name":"c","image":"nginx:latest","imagePullPolicy":"IfNotPresent"}]}}}}`)
			if r.Code != http.StatusCreated {
				return r
			}
			out := result{Code: r.Code, Fields: map[string]any{}}
			for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
				rs := tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/replicasets?labelSelector=app%3Dhash", "", "")
				if items, _ := rs.Fields["items"].([]any); len(items) == 1 {
					m, _ := items[0].(map[string]any)
					out.Fields["replicaSetName"] = field(m, "metadata", "name")
					out.Fields["podTemplateHash"] = field(m, "metadata", "labels", "pod-template-hash")
					break
				}
			}
			return out
		}, []string{"replicaSetName", "podTemplateHash"}},
		{"statefulset create, update and scale", func(tg *target) result {
			// Task 27: ordered pods, claims from volumeClaimTemplates, revisions, RollingUpdate.
			body := `{"apiVersion":"apps/v1","kind":"StatefulSet","metadata":{"name":"db"},"spec":{"serviceName":"db","replicas":2,
"selector":{"matchLabels":{"app":"db"}},"template":{"metadata":{"labels":{"app":"db"}},"spec":{"containers":[{"name":"c","image":"nginx:latest","imagePullPolicy":"IfNotPresent"}]}},
"volumeClaimTemplates":[{"metadata":{"name":"data"},"spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}}}}]}}`
			r := tg.do("POST", "/apis/apps/v1/namespaces/"+tg.ns+"/statefulsets", jsonCT, body)
			if r.Code != http.StatusCreated {
				return r
			}
			out := result{Code: r.Code, Fields: map[string]any{}}
			spec, _ := r.Fields["spec"].(map[string]any)
			for _, f := range []string{"podManagementPolicy", "updateStrategy", "revisionHistoryLimit", "persistentVolumeClaimRetentionPolicy", "volumeClaimTemplates"} {
				out.Fields["spec_"+f] = spec[f]
			}
			steps := []struct{ name, patch string }{{"create", ""}, {"update", `{"spec":{"template":{"metadata":{"labels":{"v":"2"}}}}}`}, {"scale", `{"spec":{"replicas":1}}`}}
			for _, step := range steps {
				if step.patch != "" {
					tg.do("PATCH", "/apis/apps/v1/namespaces/"+tg.ns+"/statefulsets/db", "application/merge-patch+json", step.patch)
				}
				s := waitStatefulSet(tg, "db")
				p := step.name + "_"
				out.Fields[p+"status"] = field(s.Fields, "status")
				pods := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods?labelSelector=app%3Ddb", "", "")
				items, _ := pods.Fields["items"].([]any)
				var names []string
				for _, it := range items {
					m, _ := it.(map[string]any)
					if field(m, "metadata", "deletionTimestamp") != nil {
						continue
					}
					names = append(names, fmt.Sprintf("%v labels=%v hostname=%v subdomain=%v claim=%v", field(m, "metadata", "name"), field(m, "metadata", "labels"),
						field(m, "spec", "hostname"), field(m, "spec", "subdomain"), lookup(m, []string{"spec", "volumes", "0", "persistentVolumeClaim", "claimName"})))
				}
				sort.Strings(names)
				out.Fields[p+"pods"] = strings.Join(names, "; ")
				pvcs := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/persistentvolumeclaims?labelSelector=app%3Ddb", "", "")
				var claims []string
				pi, _ := pvcs.Fields["items"].([]any)
				for _, it := range pi {
					m, _ := it.(map[string]any)
					claims = append(claims, fmt.Sprintf("%v labels=%v phase=%v capacity=%v owners=%v", field(m, "metadata", "name"), field(m, "metadata", "labels"),
						field(m, "status", "phase"), field(m, "status", "capacity"), field(m, "metadata", "ownerReferences")))
				}
				sort.Strings(claims)
				out.Fields[p+"claims"] = strings.Join(claims, "; ")
				crs := tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/controllerrevisions?labelSelector=app%3Ddb", "", "")
				var revs []string
				ci, _ := crs.Fields["items"].([]any)
				for _, it := range ci {
					m, _ := it.(map[string]any)
					data, _ := json.Marshal(m["data"])
					revs = append(revs, fmt.Sprintf("%v rev=%v labels=%v data=%s", field(m, "metadata", "name"), m["revision"], field(m, "metadata", "labels"), data))
				}
				sort.Strings(revs)
				out.Fields[p+"revisions"] = strings.Join(revs, "; ")
			}
			return out
		}, []string{"spec_podManagementPolicy", "spec_updateStrategy", "spec_revisionHistoryLimit", "spec_persistentVolumeClaimRetentionPolicy",
			"spec_volumeClaimTemplates", "create_status", "create_pods", "create_claims", "create_revisions", "update_status", "update_pods",
			"update_claims", "update_revisions", "scale_status", "scale_pods", "scale_claims", "scale_revisions"}},
		{"daemonset rollout", func(tg *target) result {
			// Task 26: one pod per node, revisions and the RollingUpdate of a template change.
			body := `{"apiVersion":"apps/v1","kind":"DaemonSet","metadata":{"name":"agent"},"spec":{"selector":{"matchLabels":{"app":"agent"}},
"template":{"metadata":{"labels":{"app":"agent"}},"spec":{"containers":[{"name":"c","image":"nginx:latest","imagePullPolicy":"IfNotPresent"}]}}}}`
			r := tg.do("POST", "/apis/apps/v1/namespaces/"+tg.ns+"/daemonsets", jsonCT, body)
			if r.Code != http.StatusCreated {
				return r
			}
			out := result{Code: r.Code, Fields: map[string]any{}}
			out.Fields["updateStrategy"] = field(r.Fields, "spec", "updateStrategy")
			out.Fields["revisionHistoryLimit"] = field(r.Fields, "spec", "revisionHistoryLimit")
			for gen, patch := range []string{"", `{"spec":{"template":{"metadata":{"labels":{"v":"2"}}}}}`} {
				if patch != "" {
					tg.do("PATCH", "/apis/apps/v1/namespaces/"+tg.ns+"/daemonsets/agent", "application/merge-patch+json", patch)
				}
				p := fmt.Sprintf("rev%d_", gen+1)
				ds := waitDaemonSet(tg, "agent")
				out.Fields[p+"status"] = field(ds.Fields, "status")
				out.Fields[p+"templateGeneration"] = field(ds.Fields, "metadata", "annotations", "deprecated.daemonset.template.generation")
				pods := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods?labelSelector=app%3Dagent", "", "")
				items, _ := pods.Fields["items"].([]any)
				var live []map[string]any
				for _, it := range items {
					if m, _ := it.(map[string]any); field(m, "metadata", "deletionTimestamp") == nil {
						live = append(live, m)
					}
				}
				out.Fields[p+"pods"] = len(live)
				if len(live) > 0 {
					pod := live[0]
					out.Fields[p+"podLabels"] = field(pod, "metadata", "labels")
					out.Fields[p+"podTolerations"] = field(pod, "spec", "tolerations")
					aff, _ := json.Marshal(field(pod, "spec", "affinity"))
					out.Fields[p+"podAffinityPinned"] = strings.Contains(string(aff), `"matchFields":[{"key":"metadata.name","operator":"In"`)
					gn, _ := field(pod, "metadata", "generateName").(string)
					out.Fields[p+"podGenerateName"] = gn
				}
				crs := tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/controllerrevisions?labelSelector=app%3Dagent", "", "")
				var revs []string
				ci, _ := crs.Fields["items"].([]any)
				for _, it := range ci {
					m, _ := it.(map[string]any)
					data, _ := json.Marshal(m["data"])
					revs = append(revs, fmt.Sprintf("%v rev=%v labels=%v data=%s", field(m, "metadata", "name"), m["revision"], field(m, "metadata", "labels"), data))
				}
				sort.Strings(revs)
				out.Fields[p+"revisions"] = strings.Join(revs, "; ")
			}
			return out
		}, []string{"updateStrategy", "revisionHistoryLimit", "rev1_status", "rev1_templateGeneration", "rev1_pods", "rev1_podLabels",
			"rev1_podTolerations", "rev1_podAffinityPinned", "rev1_podGenerateName", "rev1_revisions", "rev2_status", "rev2_templateGeneration",
			"rev2_pods", "rev2_podLabels", "rev2_podTolerations", "rev2_podAffinityPinned", "rev2_revisions"}},
		{"pod for unknown scheduler", func(tg *target) result {
			// No scheduler named kwoi-compat-none runs: the pod stays Pending, untouched (task 28).
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/pods", jsonCT, fmt.Sprintf(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"unsched","namespace":%q},"spec":{"schedulerName":"kwoi-compat-none","containers":[{"name":"c","image":"nginx"}]}}`, tg.ns))
			if r.Code != http.StatusCreated {
				return r
			}
			time.Sleep(3 * time.Second)
			return tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods/unsched", "", "")
		}, []string{"spec.schedulerName", "spec.nodeName", "status.phase", "status.conditions"}},
		{"replicationcontroller scale", func(tg *target) result {
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/replicationcontrollers", jsonCT, fmt.Sprintf(`{"apiVersion":"v1","kind":"ReplicationController","metadata":{"name":"rc","namespace":%q},"spec":{"replicas":0,"selector":{"app":"rc"},"template":{"metadata":{"labels":{"app":"rc"}},"spec":{"containers":[{"name":"c","image":"nginx"}]}}}}`, tg.ns))
			if r.Code != http.StatusCreated {
				return r
			}
			return tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/replicationcontrollers/rc/scale", "", "")
		}, []string{"kind", "apiVersion", "spec.replicas", "status.selector"}},
		{"resourceslice field selector", func(tg *target) result {
			return tg.do("GET", "/apis/resource.k8s.io/v1/resourceslices?fieldSelector=spec.nodeName%3Dnone%2Cspec.driver%3Dx%2Cspec.pool.name%3Dp", "", "")
		}, []string{"kind", "items"}},
		{"volumeattachment unknown field selector", func(tg *target) result {
			return tg.do("GET", "/apis/storage.k8s.io/v1/volumeattachments?fieldSelector=spec.nodeName%3Dx", "", "")
		}, nil},
		{"tokenrequest defaults", func(tg *target) result {
			if r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts", jsonCT, `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"tok"}}`); r.Code != http.StatusCreated {
				return r
			}
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","spec":{}}`)
			if tok, _ := lookup(r.Fields, []string{"status", "token"}).(string); tok != "" {
				// the token authenticates (discovery is allowed for every authenticated user)
				r.Fields["withToken"] = tg.withToken(tok).do("GET", "/api", "", "").Code
				r.Fields["withForgedToken"] = tg.withToken(tok[:len(tok)-4]+"AAAA").do("GET", "/api", "", "").Code
			}
			return r
		}, []string{"kind", "apiVersion", "metadata.name", "spec.audiences", "spec.expirationSeconds", "spec.boundObjectRef", "withToken", "withForgedToken"}},
		{"tokenrequest short expiration", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"expirationSeconds":60}}`)
		}, []string{"message", "details.kind"}},
		{"tokenrequest too long expiration", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"expirationSeconds":5000000000}}`)
		}, []string{"message"}},
		{"tokenrequest custom audience", func(tg *target) result {
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"audiences":["vault"]}}`)
			if tok, _ := lookup(r.Fields, []string{"status", "token"}).(string); tok != "" {
				r.Fields["withToken"] = tg.withToken(tok).do("GET", "/api", "", "").Code // not for the API server
			}
			return r
		}, []string{"spec.audiences", "withToken"}},
		{"tokenrequest missing serviceaccount", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/nope/token", jsonCT, `{}`)
		}, []string{"message", "details.kind"}},
		{"tokenrequest bound to missing secret", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"boundObjectRef":{"kind":"Secret","apiVersion":"v1","name":"nope"}}}`)
		}, []string{"message"}},
		{"tokenrequest bound to configmap", func(tg *target) result {
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"boundObjectRef":{"kind":"ConfigMap","apiVersion":"v1","name":"c1"}}}`)
		}, []string{"message"}},
		{"tokenrequest bound uid mismatch", func(tg *target) result {
			if r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/secrets", jsonCT, `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"bs"}}`); r.Code != http.StatusCreated {
				return r
			}
			return tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"boundObjectRef":{"kind":"Secret","name":"bs","uid":"00000000-0000-0000-0000-000000000000"}}}`)
		}, []string{"message"}},
		{"tokenrequest bound to secret, secret deleted", func(tg *target) result {
			r := tg.do("POST", "/api/v1/namespaces/"+tg.ns+"/serviceaccounts/tok/token", jsonCT, `{"spec":{"boundObjectRef":{"kind":"Secret","name":"bs"}}}`)
			tok, _ := lookup(r.Fields, []string{"status", "token"}).(string)
			if tok == "" {
				return r
			}
			r.Fields["before"] = tg.withToken(tok).do("GET", "/api", "", "").Code
			tg.do("DELETE", "/api/v1/namespaces/"+tg.ns+"/secrets/bs", "", "")
			// kube-apiserver caches successful token authentications for 10 s, KWOI checks every
			// request: compare the state reached within 15 s.
			for start := time.Now(); time.Since(start) < 15*time.Second; time.Sleep(500 * time.Millisecond) {
				if r.Fields["eventually"] = tg.withToken(tok).do("GET", "/api", "", "").Code; r.Fields["eventually"] == http.StatusUnauthorized {
					break
				}
			}
			return r
		}, []string{"spec.boundObjectRef.kind", "before", "eventually"}},
		{"unknown resource", func(tg *target) result {
			return tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/unicorns", "", "")
		}, []string{"message"}},
	}
	mismatches := 0
	for _, sc := range scenarios {
		ref, got := sc.run(targets[0]), sc.run(targets[1])
		ok := ref.Code == got.Code && ref.Reason == got.Reason
		var diffs []string
		for _, f := range sc.compare {
			parts := strings.Split(f, ".")
			rv, gv := lookup(ref.Fields, parts), lookup(got.Fields, parts)
			if fmt.Sprint(rv) != fmt.Sprint(gv) {
				diffs = append(diffs, fmt.Sprintf("%s: reference=%v kwoi=%v", f, rv, gv))
			}
		}
		status := "MATCH"
		if !ok || len(diffs) > 0 {
			status = "DIFF"
			mismatches++
		}
		t.Logf("%-5s %-32s reference=%d/%s kwoi=%d/%s %v", status, sc.name, ref.Code, ref.Reason, got.Code, got.Reason, diffs)
		if os.Getenv("KWOI_COMPAT_VERBOSE") != "" {
			for _, f := range sc.compare {
				t.Logf("        %s = %v", f, lookup(got.Fields, strings.Split(f, ".")))
			}
		}
		if !ok {
			t.Errorf("%s: status differs: reference %d %s, kwoi %d %s", sc.name, ref.Code, ref.Reason, got.Code, got.Reason)
		}
		for _, d := range diffs {
			t.Errorf("%s: %s", sc.name, d)
		}
	}
	t.Logf("%d/%d scenarios match", len(scenarios)-mismatches, len(scenarios))
}

func lookup(m map[string]any, parts []string) any {
	var cur any = m
	for _, p := range parts {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[p]
		case []any:
			var i int
			fmt.Sscanf(p, "%d", &i)
			if i >= len(c) {
				return nil
			}
			cur = c[i]
		default:
			return nil
		}
	}
	return cur
}

// jobJSON is a Job whose container runs cmd on kind (KWOI only simulates it).
func jobJSON(name, spec, cmd string) string {
	return fmt.Sprintf(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":%q},"spec":{%s"template":{"spec":{"restartPolicy":"Never",
"containers":[{"name":"c","image":"nginx:latest","imagePullPolicy":"IfNotPresent","command":["sh","-c",%q]}]}}}}`, name, spec, cmd)
}

// labelKeys lists label keys, with the Job's UID shown as "UID".
func labelKeys(m map[string]any, uid any) string {
	var out []string
	for k, v := range m {
		if v == uid {
			v = "UID"
		}
		out = append(out, fmt.Sprintf("%s=%v", k, v))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

var jobCompare = []string{"status.succeeded", "status.failed", "status.active", "status.ready", "status.terminating",
	"status.uncountedTerminatedPods", "hasStartTime", "hasCompletionTime", "conditions", "pods", "podPhase", "podFinalizers",
	"podGenerateName", "podConditions", "podContainer"}

// runJob creates a Job, waits up to 90 s for the condition and summarizes Job and pod state.
func runJob(tg *target, body, cond string) result {
	r := tg.do("POST", "/apis/batch/v1/namespaces/"+tg.ns+"/jobs", "application/json", body)
	if r.Code != http.StatusCreated {
		return r
	}
	name, _ := field(r.Fields, "metadata", "name").(string)
	var j result
	conds := func() string {
		cs, _ := field(j.Fields, "status", "conditions").([]any)
		var out []string
		for _, c := range cs {
			m, _ := c.(map[string]any)
			out = append(out, fmt.Sprintf("%v=%v/%v/%v", m["type"], m["status"], m["reason"], m["message"]))
		}
		return strings.Join(out, "; ")
	}
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		j = tg.do("GET", "/apis/batch/v1/namespaces/"+tg.ns+"/jobs/"+name, "", "")
		if strings.Contains(conds(), cond+"=True") {
			break
		}
	}
	j.Fields["conditions"] = conds()
	j.Fields["hasStartTime"] = field(j.Fields, "status", "startTime") != nil
	j.Fields["hasCompletionTime"] = field(j.Fields, "status", "completionTime") != nil
	pods := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods?labelSelector=batch.kubernetes.io%2Fjob-name%3D"+name, "", "")
	items, _ := pods.Fields["items"].([]any)
	j.Fields["pods"] = len(items)
	if len(items) > 0 {
		p, _ := items[0].(map[string]any)
		j.Fields["podPhase"] = field(p, "status", "phase")
		j.Fields["podFinalizers"] = field(p, "metadata", "finalizers")
		gn, _ := field(p, "metadata", "generateName").(string)
		j.Fields["podGenerateName"] = strings.TrimPrefix(gn, name)
		j.Fields["podHostname"] = field(p, "spec", "hostname") != nil
		j.Fields["podEnv"] = lookup(p, []string{"spec", "containers", "0", "env"})
		labels, _ := field(p, "metadata", "labels").(map[string]any)
		_, j.Fields["podIndexLabel"] = labels["batch.kubernetes.io/job-completion-index"]
		var pc []string
		cs, _ := field(p, "status", "conditions").([]any)
		for _, c := range cs {
			m, _ := c.(map[string]any)
			pc = append(pc, fmt.Sprintf("%v=%v/%v/%v", m["type"], m["status"], m["reason"], m["message"]))
		}
		sort.Strings(pc)
		j.Fields["podConditions"] = strings.Join(pc, "; ")
		st, _ := lookup(p, []string{"status", "containerStatuses", "0"}).(map[string]any)
		term, _ := field(st, "state", "terminated").(map[string]any)
		j.Fields["podContainer"] = fmt.Sprintf("ready=%v started=%v exit=%v reason=%v", st["ready"], st["started"], term["exitCode"], term["reason"])
	}
	return j
}

// waitDaemonSet waits up to 90 s until a DaemonSet observed its generation and all its pods
// are updated and available, then returns it.
func waitDaemonSet(tg *target, name string) result {
	var ds result
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		ds = tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/daemonsets/"+name, "", "")
		st, _ := ds.Fields["status"].(map[string]any)
		gen := field(ds.Fields, "metadata", "generation")
		if st != nil && st["observedGeneration"] == gen && st["desiredNumberScheduled"] != nil && st["desiredNumberScheduled"] == st["numberAvailable"] &&
			st["desiredNumberScheduled"] == st["updatedNumberScheduled"] && st["numberAvailable"] != float64(0) {
			pods := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods?labelSelector=app%3D"+name, "", "")
			if items, _ := pods.Fields["items"].([]any); len(items) == int(st["desiredNumberScheduled"].(float64)) {
				break
			}
		}
	}
	return ds
}

// waitStatefulSet waits up to 120 s until a StatefulSet observed its generation, all replicas
// are ready on the update revision and no pod is terminating.
func waitStatefulSet(tg *target, name string) result {
	var s result
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		s = tg.do("GET", "/apis/apps/v1/namespaces/"+tg.ns+"/statefulsets/"+name, "", "")
		st, _ := s.Fields["status"].(map[string]any)
		want := field(s.Fields, "spec", "replicas")
		if st == nil || st["observedGeneration"] != field(s.Fields, "metadata", "generation") || st["replicas"] != want ||
			st["readyReplicas"] != want || st["updatedReplicas"] != want || st["currentRevision"] != st["updateRevision"] {
			continue
		}
		pods := tg.do("GET", "/api/v1/namespaces/"+tg.ns+"/pods?labelSelector=app%3D"+name, "", "")
		if items, _ := pods.Fields["items"].([]any); float64(len(items)) == want {
			break
		}
	}
	return s
}

// csrPEM is a PEM certificate request for the CSR scenarios.
var csrPEM = func() []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "kwoi-compat"}}, key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}()

func csrJSON(name string, req []byte, usages string) string {
	return `{"apiVersion":"certificates.k8s.io/v1","kind":"CertificateSigningRequest","metadata":{"name":"` + name +
		`"},"spec":{"request":"` + base64.StdEncoding.EncodeToString(req) + `","signerName":"example.com/kwoi",` + usages + `}}`
}

const gadgetSchema = `,"subresources":{"status":{}},"schema":{"openAPIV3Schema":{"type":"object","properties":{
"spec":{"type":"object","required":["size"],"properties":{
"size":{"type":"integer","minimum":1,"maximum":10},
"color":{"type":"string","enum":["red","blue"],"default":"red"},
"tags":{"type":"array","x-kubernetes-list-type":"set","items":{"type":"string"}},
"free":{"type":"object","x-kubernetes-preserve-unknown-fields":true},
"labels":{"type":"object","additionalProperties":{"type":"string"}},
"name":{"type":"string","pattern":"^[a-z]+$","maxLength":5}}},
"status":{"type":"object","properties":{"phase":{"type":"string","enum":["Pending","Ready"]}}}}}}`

// crdJSON returns a namespaced CRD <plural>.<ns>.example.com with one version v1; version is
// appended to the version object (schema, subresources).
func crdJSON(tg *target, plural, kind, version string) string {
	return fmt.Sprintf(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"%s.%s.example.com"},
"spec":{"group":"%s.example.com","scope":"Namespaced","names":{"plural":%q,"kind":%q},
"versions":[{"name":"v1","served":true,"storage":true%s}]}}`, plural, tg.ns, tg.ns, plural, kind, version)
}

func gadgets(tg *target, suffix string) string {
	return "/apis/" + tg.ns + ".example.com/v1/namespaces/" + tg.ns + "/gadgets" + suffix
}

// gadget returns a Gadget; meta is appended to metadata, rest to the object.
func gadget(tg *target, name, meta, rest string) string {
	if meta != "" {
		meta = "," + meta
	}
	return fmt.Sprintf(`{"apiVersion":"%s.example.com/v1","kind":"Gadget","metadata":{"name":%q%s},%s}`, tg.ns, name, meta, rest)
}
