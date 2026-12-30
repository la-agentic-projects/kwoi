package e2e

// Crossplane with simulated clusters as targets (scripts/e2e.sh crossplane, docs/integrations.md):
// provider-kubernetes (Object) and provider-helm (Release) run unmodified in the management
// cluster, each simulated cluster is one ClusterProviderConfig with its kubeconfig in a Secret.
// Results come from Crossplane's managed-resource conditions and from the simulated clusters' APIs.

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
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
)

var (
	xpK8sPCGVR   = schema.GroupVersionResource{Group: "kubernetes.m.crossplane.io", Version: "v1alpha1", Resource: "clusterproviderconfigs"}
	xpObjectGVR  = schema.GroupVersionResource{Group: "kubernetes.m.crossplane.io", Version: "v1alpha1", Resource: "objects"}
	xpHelmPCGVR  = schema.GroupVersionResource{Group: "helm.m.crossplane.io", Version: "v1beta1", Resource: "clusterproviderconfigs"}
	xpReleaseGVR = schema.GroupVersionResource{Group: "helm.m.crossplane.io", Version: "v1beta1", Resource: "releases"}
	xpSecretGVR  = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

const (
	xpLabel = "kwoi.dev/crossplane-e2e"
	xpNS    = "crossplane-system"
	xpMRNS  = "default" // namespace of the (namespaced) managed resources in the management cluster
)

func crossplaneInstalled(t *testing.T) {
	t.Helper()
	if _, err := mgmtDyn.Resource(xpObjectGVR).Namespace(xpMRNS).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		t.Skipf("Crossplane providers not installed (scripts/e2e.sh crossplane): %v", err)
	}
}

// registerCrossplaneCluster stores cr's kubeconfig and creates a ClusterProviderConfig named
// after the cluster for both providers.
func registerCrossplaneCluster(t *testing.T, cr apiserver.Credentials) {
	t.Helper()
	lbl := map[string]any{xpLabel: "true"}
	applyU(t, xpSecretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]any{"name": cr.Name + "-kubeconfig", "namespace": xpNS, "labels": lbl},
		"stringData": map[string]any{"kubeconfig": string(kubeconfigFor(cr))}})
	creds := map[string]any{"source": "Secret",
		"secretRef": map[string]any{"namespace": xpNS, "name": cr.Name + "-kubeconfig", "key": "kubeconfig"}}
	applyU(t, xpK8sPCGVR, map[string]any{"apiVersion": "kubernetes.m.crossplane.io/v1alpha1", "kind": "ClusterProviderConfig",
		"metadata": map[string]any{"name": cr.Name, "labels": lbl}, "spec": map[string]any{"credentials": creds}})
	applyU(t, xpHelmPCGVR, map[string]any{"apiVersion": "helm.m.crossplane.io/v1beta1", "kind": "ClusterProviderConfig",
		"metadata": map[string]any{"name": cr.Name, "labels": lbl}, "spec": map[string]any{"credentials": creds}})
}

func xpObject(name, cluster string, manifest map[string]any) map[string]any {
	return map[string]any{"apiVersion": "kubernetes.m.crossplane.io/v1alpha1", "kind": "Object",
		"metadata": map[string]any{"name": name, "namespace": xpMRNS, "labels": map[string]any{xpLabel: "true"}},
		"spec": map[string]any{"forProvider": map[string]any{"manifest": manifest},
			"providerConfigRef": map[string]any{"kind": "ClusterProviderConfig", "name": cluster}}}
}

// waitMRReady waits for a managed resource's Ready and Synced conditions.
func waitMRReady(t *testing.T, gvr schema.GroupVersionResource, name string, timeout time.Duration) {
	t.Helper()
	eventually(t, timeout, gvr.Resource+" "+name+" Ready and Synced", func() (bool, string) {
		u, err := mgmtDyn.Resource(gvr).Namespace(xpMRNS).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
		return conditionTrue(u, "Ready") && conditionTrue(u, "Synced"), fmt.Sprint(conds)
	})
}

func cleanupCrossplane(t *testing.T, prefix string) {
	sel := metav1.ListOptions{LabelSelector: xpLabel}
	for _, gvr := range []schema.GroupVersionResource{xpObjectGVR, xpReleaseGVR} {
		_ = mgmtDyn.Resource(gvr).Namespace(xpMRNS).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	}
	eventually(t, 3*time.Minute, "managed resources deleted", func() (bool, string) {
		n := 0
		for _, gvr := range []schema.GroupVersionResource{xpObjectGVR, xpReleaseGVR} {
			l, err := mgmtDyn.Resource(gvr).Namespace(xpMRNS).List(ctx, sel)
			if err == nil {
				n += len(l.Items)
			}
		}
		return n == 0, fmt.Sprintf("%d left", n)
	})
	_ = mgmtDyn.Resource(xpK8sPCGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	_ = mgmtDyn.Resource(xpHelmPCGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	_ = mgmtDyn.Resource(xpSecretGVR).Namespace(xpNS).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	_, _ = admin.DeleteClusters(false, prefix)
}

// pokeMR changes an annotation, which makes Crossplane reconcile the managed resource now
// instead of at the next poll interval.
func pokeMR(t *testing.T, gvr schema.GroupVersionResource, name string) {
	t.Helper()
	p := fmt.Sprintf(`{"metadata":{"annotations":{"kwoi.dev/poke":%q}}}`, time.Now().Format(time.RFC3339Nano))
	if _, err := mgmtDyn.Resource(gvr).Namespace(xpMRNS).Patch(ctx, name, types.MergePatchType, []byte(p), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestCrossplane(t *testing.T) {
	setup(t)
	crossplaneInstalled(t)
	const prefix = "xpl-e2e-"
	cleanupCrossplane(t, prefix)
	t.Cleanup(func() { cleanupCrossplane(t, prefix) })

	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "xpl-e2e", Count: 2, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != 2 {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	for _, cr := range creds {
		registerCrossplaneCluster(t, cr)
	}
	a := creds[0]
	simA := simClientFor(a)

	t.Run("provider-kubernetes-object-per-cluster", func(t *testing.T) {
		for _, cr := range creds {
			applyU(t, xpObjectGVR, xpObject(cr.Name+"-ns", cr.Name, map[string]any{
				"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "xp-demo"}}))
			applyU(t, xpObjectGVR, xpObject(cr.Name+"-cm", cr.Name, map[string]any{
				"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "xp-config", "namespace": "xp-demo"},
				"data": map[string]any{"cluster": cr.Name}}))
		}
		for _, cr := range creds {
			waitMRReady(t, xpObjectGVR, cr.Name+"-ns", 3*time.Minute)
			waitMRReady(t, xpObjectGVR, cr.Name+"-cm", 3*time.Minute)
			// Each cluster holds its own content: the ProviderConfigs keep the targets apart.
			d, err := configMapIn(simClientFor(cr), "xp-demo", "xp-config")
			if err != nil || d["cluster"] != cr.Name {
				t.Fatalf("ConfigMap in %s: %v %v", cr.Name, d, err)
			}
		}
	})

	t.Run("provider-kubernetes-drift-corrected", func(t *testing.T) {
		cm, err := simA.CoreV1().ConfigMaps("xp-demo").Get(ctx, "xp-config", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		cm.Data["cluster"] = "changed-by-hand"
		if _, err := simA.CoreV1().ConfigMaps("xp-demo").Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		pokeMR(t, xpObjectGVR, a.Name+"-cm")
		eventually(t, 3*time.Minute, "manual change reverted by provider-kubernetes", func() (bool, string) {
			d, err := configMapIn(simA, "xp-demo", "xp-config")
			return err == nil && d["cluster"] == a.Name, fmt.Sprint(d, err)
		})
	})

	t.Run("provider-kubernetes-delete", func(t *testing.T) {
		if err := mgmtDyn.Resource(xpObjectGVR).Namespace(xpMRNS).Delete(ctx, a.Name+"-cm", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "ConfigMap deleted from the simulated cluster", func() (bool, string) {
			_, err := configMapIn(simA, "xp-demo", "xp-config")
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})

	t.Run("provider-helm-podinfo-release", func(t *testing.T) {
		for _, cr := range creds {
			applyU(t, xpReleaseGVR, map[string]any{"apiVersion": "helm.m.crossplane.io/v1beta1", "kind": "Release",
				"metadata": map[string]any{"name": cr.Name + "-podinfo", "namespace": xpMRNS, "labels": map[string]any{xpLabel: "true"}},
				"spec": map[string]any{
					"forProvider": map[string]any{
						"chart":     map[string]any{"name": "podinfo", "repository": "https://stefanprodan.github.io/podinfo", "version": "7.1.0"},
						"namespace": "podinfo",
						"values":    map[string]any{"replicaCount": 2},
					},
					"providerConfigRef": map[string]any{"kind": "ClusterProviderConfig", "name": cr.Name}}})
		}
		for _, cr := range creds {
			waitMRReady(t, xpReleaseGVR, cr.Name+"-podinfo", 5*time.Minute)
			sim := simClientFor(cr)
			// provider-helm names the Helm release after the managed resource.
			eventually(t, 3*time.Minute, "podinfo 2/2 available in "+cr.Name, func() (bool, string) {
				d, err := sim.AppsV1().Deployments("podinfo").Get(ctx, cr.Name+"-podinfo", metav1.GetOptions{})
				if err != nil {
					return false, err.Error()
				}
				return d.Status.AvailableReplicas == 2, fmt.Sprintf("available %d", d.Status.AvailableReplicas)
			})
		}
	})

	t.Run("provider-helm-uninstall", func(t *testing.T) {
		if err := mgmtDyn.Resource(xpReleaseGVR).Namespace(xpMRNS).Delete(ctx, a.Name+"-podinfo", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "podinfo uninstalled from the simulated cluster", func() (bool, string) {
			_, err := simA.AppsV1().Deployments("podinfo").Get(ctx, a.Name+"-podinfo", metav1.GetOptions{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})
}

// TestCrossplaneScale: one provider-kubernetes Object (a ConfigMap) per simulated cluster, each
// cluster its own ClusterProviderConfig (KWOI_CROSSPLANE_CLUSTERS, default 100); measures the time
// until every Object is Ready and the ConfigMap exists in every simulated cluster.
func TestCrossplaneScale(t *testing.T) {
	setup(t)
	crossplaneInstalled(t)
	n := 100
	if v, err := strconv.Atoi(os.Getenv("KWOI_CROSSPLANE_CLUSTERS")); err == nil && v > 0 {
		n = v
	}
	const prefix = "xps-e2e-"
	cleanupCrossplane(t, prefix)
	t.Cleanup(func() { cleanupCrossplane(t, prefix) })
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "xps-e2e", Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != n {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	t0 := time.Now()
	for _, cr := range creds {
		registerCrossplaneCluster(t, cr)
		applyU(t, xpObjectGVR, xpObject(cr.Name+"-cm", cr.Name, map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "xp-config", "namespace": "default"},
			"data": map[string]any{"cluster": cr.Name}}))
	}
	t.Logf("created %d ProviderConfigs and Objects in %.0fs", n, time.Since(t0).Seconds())
	eventually(t, time.Duration(10+n/20)*time.Minute, fmt.Sprintf("all %d Objects Ready and every ConfigMap present", n), func() (bool, string) {
		ok := 0
		for _, cr := range creds {
			if d, err := configMapIn(simClientFor(cr), "default", "xp-config"); err == nil && d["cluster"] == cr.Name {
				ok++
			}
		}
		ready := 0
		if l, err := mgmtDyn.Resource(xpObjectGVR).Namespace(xpMRNS).List(ctx, metav1.ListOptions{LabelSelector: xpLabel}); err == nil {
			for i := range l.Items {
				if conditionTrue(&l.Items[i], "Ready") {
					ready++
				}
			}
		}
		return ok == n && ready == n, fmt.Sprintf("ConfigMaps %d/%d, Objects Ready %d/%d", ok, n, ready, n)
	})
	t.Logf("%d Objects Ready and ConfigMaps present %.0fs after the first Object", n, time.Since(t0).Seconds())
	for k, u := range containerUsage(t) {
		if strings.HasPrefix(k, "crossplane-system/") {
			t.Logf("  %s %.0f MiB %.2f cores", k, u.WorkingSetMiB, u.CPUCores)
		}
	}
}
