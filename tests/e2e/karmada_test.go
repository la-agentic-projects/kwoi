package e2e

// Karmada with simulated clusters as Push-mode members (scripts/e2e.sh karmada,
// docs/integrations.md). One Karmada control plane runs unmodified in the management cluster;
// each simulated cluster is a Cluster object (syncMode Push) whose Secret carries the cluster's
// token and CA, as `karmadactl join` would create it. karmada-controller-manager checks member
// health, collects node summaries and pushes Work to the members. Results come from Karmada's
// status and from the simulated clusters' APIs.

import (
	"encoding/base64"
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
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/apiserver"
)

var (
	kmClusterGVR  = schema.GroupVersionResource{Group: "cluster.karmada.io", Version: "v1alpha1", Resource: "clusters"}
	kmPPGVR       = schema.GroupVersionResource{Group: "policy.karmada.io", Version: "v1alpha1", Resource: "propagationpolicies"}
	kmOPGVR       = schema.GroupVersionResource{Group: "policy.karmada.io", Version: "v1alpha1", Resource: "overridepolicies"}
	kmBindingGVR  = schema.GroupVersionResource{Group: "work.karmada.io", Version: "v1alpha2", Resource: "resourcebindings"}
	kmDeployGVR   = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	kmSecretGVR   = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	kmNSGVR       = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	kmClusterNS   = "karmada-cluster"
	kmLabel       = "kwoi.dev/karmada-e2e"
	kmAppNS       = "default"
	karmadaClient dynamic.Interface
)

func karmadaInstalled(t *testing.T) dynamic.Interface {
	t.Helper()
	if karmadaClient != nil {
		return karmadaClient
	}
	path := os.Getenv("KARMADA_KUBECONFIG")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("Karmada not installed (scripts/e2e.sh karmada): %v", err)
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 100, 200
	c := dynamic.NewForConfigOrDie(cfg)
	if _, err := c.Resource(kmClusterGVR).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		t.Skipf("Karmada API not reachable: %v", err)
	}
	karmadaClient = c
	return c
}

func kmApply(t *testing.T, km dynamic.Interface, gvr schema.GroupVersionResource, o map[string]any) {
	t.Helper()
	u := &unstructured.Unstructured{Object: o}
	ri := km.Resource(gvr).Namespace(u.GetNamespace())
	if u.GetNamespace() == "" {
		ri = nil
	}
	var err error
	b, _ := u.MarshalJSON()
	if ri != nil {
		_, err = ri.Patch(ctx, u.GetName(), types.ApplyPatchType, b, metav1.PatchOptions{FieldManager: "kwoi-e2e", Force: ptrTrue()})
	} else {
		_, err = km.Resource(gvr).Patch(ctx, u.GetName(), types.ApplyPatchType, b, metav1.PatchOptions{FieldManager: "kwoi-e2e", Force: ptrTrue()})
	}
	if err != nil {
		t.Fatalf("apply %s %s: %v", gvr.Resource, u.GetName(), err)
	}
}

func ptrTrue() *bool { b := true; return &b }

// joinKarmada registers a simulated cluster as a Push-mode member.
func joinKarmada(t *testing.T, km dynamic.Interface, cr apiserver.Credentials, labels map[string]any) {
	t.Helper()
	lbl := map[string]any{kmLabel: "true"}
	kmApply(t, km, kmSecretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": cr.Name, "namespace": kmClusterNS, "labels": lbl},
		"data": map[string]any{"token": base64.StdEncoding.EncodeToString([]byte(cr.Token)),
			"caBundle": base64.StdEncoding.EncodeToString(cr.CAData)}})
	cl := map[string]any{kmLabel: "true"}
	for k, v := range labels {
		cl[k] = v
	}
	kmApply(t, km, kmClusterGVR, map[string]any{"apiVersion": "cluster.karmada.io/v1alpha1", "kind": "Cluster",
		"metadata": map[string]any{"name": cr.Name, "labels": cl},
		"spec": map[string]any{"syncMode": "Push", "apiEndpoint": cr.Server,
			"secretRef": map[string]any{"namespace": kmClusterNS, "name": cr.Name}}})
}

func cleanupKarmada(t *testing.T, km dynamic.Interface, prefix string) {
	sel := metav1.ListOptions{LabelSelector: kmLabel}
	for _, gvr := range []schema.GroupVersionResource{kmPPGVR, kmOPGVR, kmDeployGVR} {
		_ = km.Resource(gvr).Namespace(kmAppNS).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	}
	// Karmada removes members one by one (execution namespace and Works first): measured about
	// 2 per second, so the timeout grows with the member count.
	timeout := 5 * time.Minute
	if l, err := km.Resource(kmClusterGVR).List(ctx, sel); err == nil {
		timeout += time.Duration(len(l.Items)) * time.Second
	}
	_ = km.Resource(kmClusterGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	start := time.Now()
	eventually(t, timeout, "Karmada Clusters removed", func() (bool, string) {
		l, err := km.Resource(kmClusterGVR).List(ctx, sel)
		if err != nil {
			return false, err.Error()
		}
		return len(l.Items) == 0, fmt.Sprintf("%d left after %.0fs", len(l.Items), time.Since(start).Seconds())
	})
	_ = km.Resource(kmSecretGVR).Namespace(kmClusterNS).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	_, _ = admin.DeleteClusters(false, prefix)
}

func kmDeployment(name string, replicas int) map[string]any {
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": name, "namespace": kmAppNS, "labels": map[string]any{kmLabel: "true"}},
		"spec": map[string]any{"replicas": replicas,
			"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
			"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": name}},
				"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "nginx:1.27"}}}}}}
}

func kmPolicy(name string, placement map[string]any) map[string]any {
	return map[string]any{"apiVersion": "policy.karmada.io/v1alpha1", "kind": "PropagationPolicy",
		"metadata": map[string]any{"name": name, "namespace": kmAppNS, "labels": map[string]any{kmLabel: "true"}},
		"spec": map[string]any{
			"resourceSelectors": []any{map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": name}},
			"placement":         placement}}
}

func memberReplicas(c kubernetes.Interface, name string) (spec, ready int32, image string, err error) {
	d, err := c.AppsV1().Deployments(kmAppNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return 0, 0, "", err
	}
	if d.Spec.Replicas != nil {
		spec = *d.Spec.Replicas
	}
	return spec, d.Status.ReadyReplicas, d.Spec.Template.Spec.Containers[0].Image, nil
}

func TestKarmada(t *testing.T) {
	setup(t)
	km := karmadaInstalled(t)
	const prefix = "kmd-e2e-"
	_, _ = km.Resource(kmNSGVR).Create(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": kmClusterNS}}}, metav1.CreateOptions{})
	cleanupKarmada(t, km, prefix)
	t.Cleanup(func() { cleanupKarmada(t, km, prefix) })

	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "kmd-e2e", Count: 3, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != 3 {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	sims := map[string]kubernetes.Interface{}
	var names []string
	for i, cr := range creds {
		joinKarmada(t, km, cr, map[string]any{"env": []string{"dev", "prod", "prod"}[i]})
		sims[cr.Name] = simClientFor(cr)
		names = append(names, cr.Name)
	}

	t.Run("members-ready-with-node-summary", func(t *testing.T) {
		for _, n := range names {
			eventually(t, 3*time.Minute, "Cluster "+n+" Ready with 3 ready nodes", func() (bool, string) {
				u, err := km.Resource(kmClusterGVR).Get(ctx, n, metav1.GetOptions{})
				if err != nil {
					return false, err.Error()
				}
				total, _, _ := unstructured.NestedInt64(u.Object, "status", "nodeSummary", "totalNum")
				ready, _, _ := unstructured.NestedInt64(u.Object, "status", "nodeSummary", "readyNum")
				ver, _, _ := unstructured.NestedString(u.Object, "status", "kubernetesVersion")
				return conditionTrue(u, "Ready") && total == 3 && ready == 3 && ver != "", fmt.Sprint(u.Object["status"])
			})
		}
	})

	t.Run("propagate-to-label-selected-members", func(t *testing.T) {
		kmApply(t, km, kmDeployGVR, kmDeployment("web", 2))
		kmApply(t, km, kmPPGVR, kmPolicy("web", map[string]any{"clusterAffinity": map[string]any{
			"labelSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}}}))
		for _, n := range names[1:] {
			eventually(t, 3*time.Minute, "web 2/2 ready in "+n, func() (bool, string) {
				s, r, _, err := memberReplicas(sims[n], "web")
				return err == nil && s == 2 && r == 2, fmt.Sprint(s, r, err)
			})
		}
		if _, _, _, err := memberReplicas(sims[names[0]], "web"); !apierrors.IsNotFound(err) {
			t.Fatalf("web propagated to the dev cluster %s: %v", names[0], err)
		}
		eventually(t, 2*time.Minute, "aggregated status 4/4 ready in Karmada", func() (bool, string) {
			u, err := km.Resource(kmDeployGVR).Namespace(kmAppNS).Get(ctx, "web", metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			r, _, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas")
			return r == 4, fmt.Sprint(u.Object["status"])
		})
	})

	t.Run("divided-replicas-weighted", func(t *testing.T) {
		kmApply(t, km, kmDeployGVR, kmDeployment("split", 6))
		kmApply(t, km, kmPPGVR, kmPolicy("split", map[string]any{
			"clusterAffinity": map[string]any{"clusterNames": []any{names[0], names[1]}},
			"replicaScheduling": map[string]any{"replicaSchedulingType": "Divided", "replicaDivisionPreference": "Weighted",
				"weightPreference": map[string]any{"staticWeightList": []any{
					map[string]any{"targetCluster": map[string]any{"clusterNames": []any{names[0]}}, "weight": 1},
					map[string]any{"targetCluster": map[string]any{"clusterNames": []any{names[1]}}, "weight": 2}}}}}))
		for n, want := range map[string]int32{names[0]: 2, names[1]: 4} {
			eventually(t, 3*time.Minute, fmt.Sprintf("split %d/%d ready in %s", want, want, n), func() (bool, string) {
				s, r, _, err := memberReplicas(sims[n], "split")
				return err == nil && s == want && r == want, fmt.Sprint(s, r, err)
			})
		}
	})

	t.Run("override-policy-per-member", func(t *testing.T) {
		kmApply(t, km, kmOPGVR, map[string]any{"apiVersion": "policy.karmada.io/v1alpha1", "kind": "OverridePolicy",
			"metadata": map[string]any{"name": "web-image", "namespace": kmAppNS, "labels": map[string]any{kmLabel: "true"}},
			"spec": map[string]any{
				"resourceSelectors": []any{map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"}},
				"overrideRules": []any{map[string]any{
					"targetCluster": map[string]any{"clusterNames": []any{names[2]}},
					"overriders": map[string]any{"imageOverrider": []any{
						map[string]any{"component": "Tag", "operator": "replace", "value": "1.28"}}}}}}})
		eventually(t, 3*time.Minute, "image overridden in "+names[2]+" only", func() (bool, string) {
			_, _, img2, err2 := memberReplicas(sims[names[2]], "web")
			_, _, img1, err1 := memberReplicas(sims[names[1]], "web")
			return err1 == nil && err2 == nil && img2 == "nginx:1.28" && img1 == "nginx:1.27", fmt.Sprint(img1, img2, err1, err2)
		})
	})

	t.Run("member-outage-and-recovery", func(t *testing.T) {
		n := names[1]
		off, on := false, true
		if _, err := admin.UpdateCluster(n, apiserver.ClusterSpec{Available: &off}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Minute, "Cluster "+n+" Ready=False during the outage", func() (bool, string) {
			u, err := km.Resource(kmClusterGVR).Get(ctx, n, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
			for _, c := range conds {
				m, _ := c.(map[string]any)
				if m["type"] == "Ready" && m["status"] == "False" {
					return true, ""
				}
			}
			return false, fmt.Sprint(conds)
		})
		if _, err := admin.UpdateCluster(n, apiserver.ClusterSpec{Available: &on}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Minute, "Cluster "+n+" Ready again", func() (bool, string) {
			u, err := km.Resource(kmClusterGVR).Get(ctx, n, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			return conditionTrue(u, "Ready"), fmt.Sprint(u.Object["status"])
		})
	})

	t.Run("delete-removes-from-members", func(t *testing.T) {
		if err := km.Resource(kmDeployGVR).Namespace(kmAppNS).Delete(ctx, "web", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, n := range names[1:] {
			eventually(t, 3*time.Minute, "web deleted from "+n, func() (bool, string) {
				_, _, _, err := memberReplicas(sims[n], "web")
				return apierrors.IsNotFound(err), fmt.Sprint(err)
			})
		}
	})
}

// TestKarmadaScale: N Push-mode members (KWOI_KARMADA_CLUSTERS, default 100), one Deployment
// propagated to all of them; measures the time until every member is Ready and every member runs
// the Deployment, and the Karmada components' usage.
func TestKarmadaScale(t *testing.T) {
	setup(t)
	km := karmadaInstalled(t)
	n := 100
	if v, err := strconv.Atoi(os.Getenv("KWOI_KARMADA_CLUSTERS")); err == nil && v > 0 {
		n = v
	}
	const prefix = "kms-e2e-"
	_, _ = km.Resource(kmNSGVR).Create(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": kmClusterNS}}}, metav1.CreateOptions{})
	cleanupKarmada(t, km, prefix)
	t.Cleanup(func() { cleanupKarmada(t, km, prefix) })
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "kms-e2e", Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != n {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	t0 := time.Now()
	for _, cr := range creds {
		joinKarmada(t, km, cr, map[string]any{"fleet": "kms"})
	}
	t.Logf("joined %d members in %.0fs", n, time.Since(t0).Seconds())
	eventually(t, time.Duration(10+n/50)*time.Minute, fmt.Sprintf("all %d members Ready", n), func() (bool, string) {
		l, err := km.Resource(kmClusterGVR).List(ctx, metav1.ListOptions{LabelSelector: kmLabel})
		if err != nil {
			return false, err.Error()
		}
		ready := 0
		for i := range l.Items {
			if conditionTrue(&l.Items[i], "Ready") {
				ready++
			}
		}
		return ready == n, fmt.Sprintf("%d/%d", ready, n)
	})
	t.Logf("all %d members Ready %.0fs after the first join", n, time.Since(t0).Seconds())
	t1 := time.Now()
	kmApply(t, km, kmDeployGVR, kmDeployment("fleet", 1))
	kmApply(t, km, kmPPGVR, kmPolicy("fleet", map[string]any{"clusterAffinity": map[string]any{
		"labelSelector": map[string]any{"matchLabels": map[string]any{"fleet": "kms"}}}}))
	sims := make([]kubernetes.Interface, n)
	for i, cr := range creds {
		sims[i] = simClientFor(cr)
	}
	eventually(t, time.Duration(10+n/50)*time.Minute, fmt.Sprintf("Deployment ready in all %d members", n), func() (bool, string) {
		ok := 0
		var missing []string
		for i, c := range sims {
			if _, r, _, err := memberReplicas(c, "fleet"); err == nil && r == 1 {
				ok++
			} else if len(missing) < 3 {
				missing = append(missing, creds[i].Name)
			}
		}
		return ok == n, fmt.Sprintf("%d/%d (missing e.g. %s)", ok, n, strings.Join(missing, ","))
	})
	t.Logf("Deployment ready in all %d members %.0fs after the policy", n, time.Since(t1).Seconds())
	eventually(t, 5*time.Minute, "aggregated status in Karmada", func() (bool, string) {
		u, err := km.Resource(kmDeployGVR).Namespace(kmAppNS).Get(ctx, "fleet", metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		r, _, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas")
		return r == int64(n), fmt.Sprintf("readyReplicas %d", r)
	})
	for k, u := range containerUsage(t) {
		if strings.HasPrefix(k, "karmada-system/") {
			t.Logf("  %s %.0f MiB %.2f cores", k, u.WorkingSetMiB, u.CPUCores)
		}
	}
}
