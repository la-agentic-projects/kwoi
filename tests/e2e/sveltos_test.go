package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/argocd"
)

var (
	sveltosClusterGVR = schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "sveltosclusters"}
	clusterSummaryGVR = schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clustersummaries"}
	clusterProfileGVR = schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterprofiles"}
	classifierGVR     = schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "classifiers"}
	sveltosNS         = "sveltos-sim"
)

func sveltosInstalled(t *testing.T) {
	if _, err := mgmtDyn.Resource(sveltosClusterGVR).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		t.Skipf("Sveltos Addon Controller not installed (scripts/e2e-argocd.sh sveltos): %v", err)
	}
}

// registerSveltos creates a simulated cluster and registers it with Sveltos programmatically
// (kubeconfig Secret + SveltosCluster).
func registerSveltos(t *testing.T, name string, labels map[string]string) {
	t.Helper()
	_ = admin.DeleteCluster(name)
	if _, err := admin.CreateCluster(apiserver.ClusterSpec{Name: name}); err != nil {
		t.Fatal(err)
	}
	kc, err := admin.Kubeconfig(name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = mgmt.CoreV1().Namespaces().Create(ctx, nsObj(sveltosNS), metav1.CreateOptions{})
	apply(t, []argocd.Obj{{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]any{"name": name + "-sveltos-kubeconfig", "namespace": sveltosNS},
		"stringData": map[string]any{"kubeconfig": string(kc)},
	}})
	lbl := map[string]any{}
	for k, v := range labels {
		lbl[k] = v
	}
	sc := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
		"metadata": map[string]any{"name": name, "namespace": sveltosNS, "labels": lbl}}}
	_ = mgmtDyn.Resource(sveltosClusterGVR).Namespace(sveltosNS).Delete(ctx, name, metav1.DeleteOptions{})
	if _, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(sveltosNS).Create(ctx, sc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func applyFile(t *testing.T, path string) {
	t.Helper()
	kubectl(t, "apply", "-f", filepath.Join("..", "..", path))
}

func summaryStatus(name string) (string, error) {
	u, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(sveltosNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	fs, _, _ := unstructured.NestedSlice(u.Object, "status", "featureSummaries")
	var out []string
	for _, f := range fs {
		m := f.(map[string]any)
		out = append(out, fmt.Sprintf("%v=%v", m["featureID"], m["status"]))
	}
	return strings.Join(out, ","), nil
}

// TestSveltos evaluates Sveltos Addon Controller (centralized agent mode) against simulated clusters.
func TestSveltos(t *testing.T) {
	setup(t)
	sveltosInstalled(t)
	const cl = "sv-e2e"
	registerSveltos(t, cl, map[string]string{"env": "sim-e2e"})
	sim := simClient(t, cl)
	defer func() {
		for _, p := range []string{"web", "podinfo"} {
			_ = mgmtDyn.Resource(clusterProfileGVR).Delete(ctx, p, metav1.DeleteOptions{})
		}
		_ = mgmtDyn.Resource(classifierGVR).Delete(ctx, "modern-clusters", metav1.DeleteOptions{})
		_ = mgmtDyn.Resource(sveltosClusterGVR).Namespace(sveltosNS).Delete(ctx, cl, metav1.DeleteOptions{})
		_ = admin.DeleteCluster(cl)
	}()

	t.Run("registration", func(t *testing.T) {
		eventually(t, 2*time.Minute, "SveltosCluster ready", func() (bool, string) {
			u, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(sveltosNS).Get(ctx, cl, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			ready, _, _ := unstructured.NestedBool(u.Object, "status", "ready")
			conn, _, _ := unstructured.NestedString(u.Object, "status", "connectionStatus")
			ver, _, _ := unstructured.NestedString(u.Object, "status", "version")
			return ready && conn == "Healthy" && ver != "", fmt.Sprintf("ready=%v conn=%s version=%s", ready, conn, ver)
		})
	})

	profiles := func(selectorValue string) {
		for _, f := range []string{"examples/sveltos/policy-configmap.yaml", "examples/sveltos/clusterprofile-policy.yaml", "examples/sveltos/clusterprofile-helm.yaml"} {
			b, err := os.ReadFile(filepath.Join("..", "..", f))
			if err != nil {
				t.Fatal(err)
			}
			tmp := filepath.Join(t.TempDir(), filepath.Base(f))
			_ = os.WriteFile(tmp, []byte(strings.ReplaceAll(string(b), "{env: sim}", "{env: "+selectorValue+"}")), 0o600)
			kubectl(t, "apply", "-f", tmp)
		}
	}

	t.Run("resources-and-helm-chart", func(t *testing.T) {
		profiles("sim-e2e")
		for _, s := range []string{"web-sveltos-" + cl, "podinfo-sveltos-" + cl} {
			eventually(t, 3*time.Minute, s+" Provisioned", func() (bool, string) {
				st, err := summaryStatus(s)
				return err == nil && strings.HasSuffix(st, "=Provisioned"), fmt.Sprint(st, err)
			})
		}
		eventually(t, 2*time.Minute, "workloads available in simulated cluster", func() (bool, string) {
			w := deployment(t, sim, "web")
			p, err := sim.AppsV1().Deployments("podinfo").Get(ctx, "podinfo", metav1.GetOptions{})
			if err != nil || w == nil {
				return false, fmt.Sprint(err)
			}
			return available(w, 3) && p.Status.AvailableReplicas == 2, ""
		})
		if _, err := sim.CoreV1().Secrets("podinfo").Get(ctx, "sh.helm.release.v1.podinfo.v1", metav1.GetOptions{}); err != nil {
			t.Fatalf("helm release secret: %v", err)
		}
	})

	t.Run("drift-detection", func(t *testing.T) {
		if _, err := mgmtDyn.Resource(clusterProfileGVR).Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"syncMode":"ContinuousWithDriftDetection"}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Second) // drift-detection-manager starts in the management cluster
		eventually(t, 3*time.Minute, "drift corrected", func() (bool, string) {
			d := deployment(t, sim, "web")
			if d != nil && *d.Spec.Replicas == 3 {
				_, _ = sim.AppsV1().Deployments("web").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{})
				time.Sleep(10 * time.Second)
				d = deployment(t, sim, "web")
			}
			return d != nil && *d.Spec.Replicas == 3, fmt.Sprintf("%+v", d)
		})
	})

	t.Run("classifier", func(t *testing.T) {
		applyFile(t, "examples/sveltos/classifier.yaml")
		eventually(t, 3*time.Minute, "cluster labeled k8s=modern", func() (bool, string) {
			u, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(sveltosNS).Get(ctx, cl, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			return u.GetLabels()["k8s"] == "modern", fmt.Sprint(u.GetLabels())
		})
	})

	t.Run("update-propagation", func(t *testing.T) {
		cm, err := mgmt.CoreV1().ConfigMaps("default").Get(ctx, "web-policy", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cm.Data["web.yaml"] = strings.Replace(cm.Data["web.yaml"], "replicas: 3", "replicas: 4", 1)
		if _, err := mgmt.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "update propagated", func() (bool, string) {
			d := deployment(t, sim, "web")
			return available(d, 4), fmt.Sprintf("%+v", d)
		})
	})

	t.Run("stop-matching-removes-resources", func(t *testing.T) {
		if _, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(sveltosNS).Patch(ctx, cl, types.MergePatchType, []byte(`{"metadata":{"labels":{"env":null}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "add-ons removed from simulated cluster", func() (bool, string) {
			_, e1 := sim.AppsV1().Deployments("web").Get(ctx, "web", metav1.GetOptions{})
			_, e2 := sim.AppsV1().Deployments("podinfo").Get(ctx, "podinfo", metav1.GetOptions{})
			return apierrors.IsNotFound(e1) && apierrors.IsNotFound(e2), fmt.Sprint(e1, e2)
		})
	})
}
