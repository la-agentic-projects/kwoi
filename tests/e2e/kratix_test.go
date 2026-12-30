package e2e

// Kratix with simulated clusters as Destinations (scripts/e2e.sh flux && scripts/e2e.sh kratix,
// docs/integrations.md). Kratix runs unmodified in the management cluster and writes each
// Destination's documents into an S3 bucket (BucketStateStore); Flux in the management cluster
// reads the bucket and applies each Destination's dependencies/ and resources/ paths to its
// simulated cluster (Kustomization spec.kubeConfig.secretRef). Results come from the simulated
// clusters' APIs and from Kratix' and Flux' status, never mocked.

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/apiserver"
)

var (
	destinationGVR = schema.GroupVersionResource{Group: "platform.kratix.io", Version: "v1alpha1", Resource: "destinations"}
	promiseGVR     = schema.GroupVersionResource{Group: "platform.kratix.io", Version: "v1alpha1", Resource: "promises"}
	demoGVR        = schema.GroupVersionResource{Group: "kwoi.dev", Version: "v1", Resource: "demos"}
)

const (
	kratixLabel   = "kwoi.dev/kratix-e2e"
	kratixPromise = "kwoi-demo"
	kratixNS      = "kratix-demo" // namespace the Promise creates in every Destination
)

func kratixInstalled(t *testing.T) {
	t.Helper()
	if _, err := mgmtDyn.Resource(promiseGVR).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		t.Skipf("Kratix not installed (scripts/e2e.sh flux && scripts/e2e.sh kratix): %v", err)
	}
	fluxInstalled(t)
}

// kratixPromiseObj: dependencies (Namespace + ConfigMap) go to every Destination; a resource
// request (kind Demo) runs a real pipeline Job in the management cluster that writes a ConfigMap,
// which Kratix schedules to one matching Destination.
func kratixPromiseObj() map[string]any {
	script := `set -e
name=$(sed -n 's/^  name: *//p' /kratix/input/object.yaml | head -1)
msg=$(sed -n 's/^  message: *//p' /kratix/input/object.yaml | head -1)
cat > /kratix/output/configmap.yaml <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: demo-$name
  namespace: ` + kratixNS + `
data:
  message: "$msg"
EOF`
	return map[string]any{
		"apiVersion": "platform.kratix.io/v1alpha1", "kind": "Promise",
		"metadata": map[string]any{"name": kratixPromise, "labels": map[string]any{kratixLabel: "true"}},
		"spec": map[string]any{
			"api": map[string]any{
				"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
				"metadata": map[string]any{"name": "demos.kwoi.dev"},
				"spec": map[string]any{
					"group": "kwoi.dev", "scope": "Namespaced",
					"names": map[string]any{"kind": "Demo", "plural": "demos", "singular": "demo"},
					"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
						"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "properties": map[string]any{
							"spec": map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string"}}},
						}}}}},
				},
			},
			"dependencies": []any{
				map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": kratixNS}},
				map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
					"metadata": map[string]any{"name": "promise-dependency", "namespace": kratixNS},
					"data":     map[string]any{"promise": kratixPromise}},
			},
			"workflows": map[string]any{"resource": map[string]any{"configure": []any{
				map[string]any{"apiVersion": "platform.kratix.io/v1alpha1", "kind": "Pipeline",
					"metadata": map[string]any{"name": "write-configmap"},
					"spec": map[string]any{"containers": []any{map[string]any{
						"name": "write", "image": "busybox:1.37", "command": []any{"sh", "-c", script}}}}},
			}}},
		},
	}
}

// registerKratixDestination makes simulated cluster cr a Kratix Destination and lets Flux apply
// its two state-store paths to it.
func registerKratixDestination(t *testing.T, cr apiserver.Credentials, labels map[string]any) {
	t.Helper()
	lbl := map[string]any{kratixLabel: "true"}
	secret := fluxKubeconfigSecret(t, cr, lbl)
	dl := map[string]any{kratixLabel: "true"}
	for k, v := range labels {
		dl[k] = v
	}
	applyU(t, destinationGVR, map[string]any{"apiVersion": "platform.kratix.io/v1alpha1", "kind": "Destination",
		"metadata": map[string]any{"name": cr.Name, "labels": dl},
		"spec": map[string]any{"path": cr.Name, "cleanup": "all",
			"stateStoreRef": map[string]any{"kind": "BucketStateStore", "name": "kwoi-s3"}}})
	for _, part := range []string{"dependencies", "resources"} {
		applyU(t, kustomizationGVR, map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
			"metadata": map[string]any{"name": cr.Name + "-kratix-" + part, "namespace": fluxNS, "labels": lbl},
			"spec": map[string]any{"interval": "1m", "retryInterval": "10s", "prune": true, "timeout": "2m",
				"path":       "./destinations/" + cr.Name + "/" + part,
				"sourceRef":  map[string]any{"kind": "Bucket", "name": "kratix"},
				"kubeConfig": map[string]any{"secretRef": map[string]any{"name": secret}}}})
	}
}

func cleanupKratix(t *testing.T, prefix string) {
	_ = mgmtDyn.Resource(demoGVR).Namespace("default").DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{})
	_ = mgmtDyn.Resource(promiseGVR).Delete(ctx, kratixPromise, metav1.DeleteOptions{})
	eventually(t, 3*time.Minute, "Promise deleted", func() (bool, string) {
		_, err := mgmtDyn.Resource(promiseGVR).Get(ctx, kratixPromise, metav1.GetOptions{})
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})
	_ = mgmtDyn.Resource(destinationGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: kratixLabel})
	deleteFluxObjects(t, kratixLabel)
	_, _ = admin.DeleteClusters(false, prefix)
}

func configMapIn(c kubernetes.Interface, ns, name string) (map[string]string, error) {
	cm, err := c.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return cm.Data, nil
}

func conditionTrue(u *unstructured.Unstructured, typ string) bool {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == typ && m["status"] == "True" {
			return true
		}
	}
	return false
}

func TestKratix(t *testing.T) {
	setup(t)
	kratixInstalled(t)
	const prefix = "krx-e2e-"
	cleanupKratix(t, prefix)
	t.Cleanup(func() { cleanupKratix(t, prefix) })

	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "krx-e2e", Count: 3, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != 3 {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	sims := map[string]kubernetes.Interface{}
	for i, cr := range creds {
		registerKratixDestination(t, cr, map[string]any{"env": []string{"dev", "dev", "prod"}[i]})
		sims[cr.Name] = simClientFor(cr)
	}

	t.Run("destinations-ready", func(t *testing.T) {
		for _, cr := range creds {
			eventually(t, 3*time.Minute, "Destination "+cr.Name+" Ready", func() (bool, string) {
				u, err := mgmtDyn.Resource(destinationGVR).Get(ctx, cr.Name, metav1.GetOptions{})
				if err != nil {
					return false, err.Error()
				}
				return conditionTrue(u, "Ready"), fmt.Sprint(u.Object["status"])
			})
			for _, part := range []string{"dependencies", "resources"} {
				waitFluxReady(t, kustomizationGVR, cr.Name+"-kratix-"+part, "True", 3*time.Minute)
			}
		}
	})

	t.Run("promise-dependencies-in-every-destination", func(t *testing.T) {
		applyU(t, promiseGVR, kratixPromiseObj())
		eventually(t, 3*time.Minute, "Promise available", func() (bool, string) {
			u, err := mgmtDyn.Resource(promiseGVR).Get(ctx, kratixPromise, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			st, _, _ := unstructured.NestedString(u.Object, "status", "status")
			return st == "Available", fmt.Sprint(u.Object["status"])
		})
		for _, cr := range creds {
			eventually(t, 3*time.Minute, "dependency ConfigMap in "+cr.Name, func() (bool, string) {
				d, err := configMapIn(sims[cr.Name], kratixNS, "promise-dependency")
				return err == nil && d["promise"] == kratixPromise, fmt.Sprint(d, err)
			})
		}
	})

	var target string
	t.Run("resource-request-pipeline-and-scheduling", func(t *testing.T) {
		applyU(t, demoGVR, map[string]any{"apiVersion": "kwoi.dev/v1", "kind": "Demo",
			"metadata": map[string]any{"name": "hello", "namespace": "default"},
			"spec":     map[string]any{"message": "from-kratix"}})
		eventually(t, 5*time.Minute, "request ConfigMap written by the pipeline in one destination", func() (bool, string) {
			var found []string
			for _, cr := range creds {
				if d, err := configMapIn(sims[cr.Name], kratixNS, "demo-hello"); err == nil && d["message"] == "from-kratix" {
					found = append(found, cr.Name)
				}
			}
			if len(found) == 1 {
				target = found[0]
			}
			return len(found) == 1, fmt.Sprintf("found in %v", found)
		})
		u, err := mgmtDyn.Resource(demoGVR).Namespace("default").Get(ctx, "hello", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("request scheduled to %s; Demo status: %v", target, u.Object["status"])
	})

	t.Run("delete-request-removes-workload", func(t *testing.T) {
		if target == "" {
			t.Skip("no target destination from the previous step")
		}
		if err := mgmtDyn.Resource(demoGVR).Namespace("default").Delete(ctx, "hello", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Minute, "request ConfigMap pruned from "+target, func() (bool, string) {
			_, err := configMapIn(sims[target], kratixNS, "demo-hello")
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})
}

// TestKratixScale: one Promise with dependencies scheduled to N simulated clusters
// (KWOI_KRATIX_CLUSTERS, default 100); measures the time until the dependency ConfigMap exists in
// every simulated cluster.
func TestKratixScale(t *testing.T) {
	setup(t)
	kratixInstalled(t)
	n := 100
	if v, err := strconv.Atoi(os.Getenv("KWOI_KRATIX_CLUSTERS")); err == nil && v > 0 {
		n = v
	}
	const prefix = "krs-e2e-"
	cleanupKratix(t, prefix)
	t.Cleanup(func() { cleanupKratix(t, prefix) })
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "krs-e2e", Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != n {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	t0 := time.Now()
	for _, cr := range creds {
		registerKratixDestination(t, cr, nil)
	}
	t.Logf("registered %d destinations in %.0fs", n, time.Since(t0).Seconds())
	t1 := time.Now()
	applyU(t, promiseGVR, kratixPromiseObj())
	sims := make([]kubernetes.Interface, n)
	for i, cr := range creds {
		sims[i] = simClientFor(cr)
	}
	eventually(t, time.Duration(10+n/20)*time.Minute, fmt.Sprintf("dependency ConfigMap in all %d clusters", n), func() (bool, string) {
		ok := 0
		var missing []string
		for i, c := range sims {
			if _, err := configMapIn(c, kratixNS, "promise-dependency"); err == nil {
				ok++
			} else if len(missing) < 3 {
				missing = append(missing, creds[i].Name)
			}
		}
		return ok == n, fmt.Sprintf("%d/%d (missing e.g. %s)", ok, n, strings.Join(missing, ","))
	})
	t.Logf("Promise dependencies in all %d simulated clusters after %.0fs", n, time.Since(t1).Seconds())
	for k, u := range containerUsage(t) {
		if strings.HasPrefix(k, "kratix-platform-system/") || strings.HasPrefix(k, "flux-system/") {
			t.Logf("  %s %.0f MiB %.2f cores", k, u.WorkingSetMiB, u.CPUCores)
		}
	}
}
