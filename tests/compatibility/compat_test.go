// Package compatibility runs identical API operations against a real Kubernetes reference
// cluster and against KWOI and compares status codes, reasons and selected response fields.
//
// Requires KWOI_REFERENCE_KUBECONFIG (e.g. a kind cluster); skipped otherwise.
package compatibility

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/app"
)

type target struct {
	name string
	rc   *rest.Config
	http *http.Client
	ns   string
}

type result struct {
	Code   int
	Reason string
	Fields map[string]any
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
	r := result{Code: resp.StatusCode, Fields: m}
	if m != nil && m["kind"] == "Status" {
		r.Reason, _ = m["reason"].(string)
	}
	return r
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
	sim, err := app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer sim.Stop(context.Background())
	c, err := sim.Clusters.Create("compat", sim.Clusters.Defaults())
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
