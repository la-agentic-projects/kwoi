package e2e

// Open Cluster Management in hosted mode with simulated clusters as managed clusters
// (scripts/e2e.sh ocm, docs/integrations.md). The hub (cluster manager) and the klusterlet
// operator run unmodified in the management cluster, which is also the hosting cluster: each
// simulated cluster gets a Klusterlet in SingletonHosted mode whose agent runs in namespace
// klusterlet-<cluster> of the management cluster with the simulated cluster's kubeconfig
// (hybrid: one agent pod per managed cluster, by OCM's design). Results come from the hub's
// ManagedCluster, ManifestWork and PlacementDecision status and from the simulated clusters' APIs.

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	certv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/apiserver"
)

var (
	ocmKlusterletGVR = schema.GroupVersionResource{Group: "operator.open-cluster-management.io", Version: "v1", Resource: "klusterlets"}
	ocmMCGVR         = schema.GroupVersionResource{Group: "cluster.open-cluster-management.io", Version: "v1", Resource: "managedclusters"}
	ocmWorkGVR       = schema.GroupVersionResource{Group: "work.open-cluster-management.io", Version: "v1", Resource: "manifestworks"}
	ocmBindingGVR    = schema.GroupVersionResource{Group: "cluster.open-cluster-management.io", Version: "v1beta2", Resource: "managedclustersetbindings"}
	ocmPlacementGVR  = schema.GroupVersionResource{Group: "cluster.open-cluster-management.io", Version: "v1beta1", Resource: "placements"}
	ocmDecisionGVR   = schema.GroupVersionResource{Group: "cluster.open-cluster-management.io", Version: "v1beta1", Resource: "placementdecisions"}
	ocmNSGVR         = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	ocmSecretGVR     = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

const (
	ocmLabel       = "kwoi.dev/ocm-e2e"
	ocmPlacementNS = "ocm-e2e-placements"
)

func ocmBootstrap(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(os.Getenv("OCM_BOOTSTRAP_KUBECONFIG"))
	if err != nil {
		t.Skipf("OCM not installed (scripts/e2e.sh ocm): %v", err)
	}
	if _, err := mgmtDyn.Resource(ocmKlusterletGVR).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		t.Skipf("klusterlet operator not installed (scripts/e2e.sh ocm): %v", err)
	}
	return b
}

func ocmVersion() string {
	if v := os.Getenv("OCM_VERSION"); v != "" {
		return v
	}
	return "v1.4.0"
}

// registerOCM creates the hosted Klusterlet for simulated cluster cr, as the klusterlet Helm
// chart does in Hosted mode: namespace klusterlet-<cluster> with the hub bootstrap kubeconfig and
// the managed cluster's kubeconfig, and the Klusterlet resource.
func registerOCM(t *testing.T, cr apiserver.Credentials, bootstrap []byte) {
	t.Helper()
	ns := "klusterlet-" + cr.Name
	lbl := map[string]any{ocmLabel: "true"}
	applyU(t, ocmNSGVR, map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns, "labels": lbl}})
	applyU(t, ocmSecretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": "bootstrap-hub-kubeconfig", "namespace": ns}, "stringData": map[string]any{"kubeconfig": string(bootstrap)}})
	applyU(t, ocmSecretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": "external-managed-kubeconfig", "namespace": ns}, "stringData": map[string]any{"kubeconfig": string(kubeconfigFor(cr))}})
	v := ocmVersion()
	applyU(t, ocmKlusterletGVR, map[string]any{"apiVersion": "operator.open-cluster-management.io/v1", "kind": "Klusterlet",
		"metadata": map[string]any{"name": ns, "labels": lbl},
		"spec": map[string]any{"deployOption": map[string]any{"mode": "SingletonHosted"},
			"clusterName": cr.Name, "namespace": "open-cluster-management-" + cr.Name,
			"registrationImagePullSpec": "quay.io/open-cluster-management/registration:" + v,
			"workImagePullSpec":         "quay.io/open-cluster-management/work:" + v,
			"imagePullSpec":             "quay.io/open-cluster-management/registration-operator:" + v}})
}

// acceptOCM does what `clusteradm accept` does: approve the cluster's registration CSRs and
// accept the ManagedCluster on the hub (with a short lease so outages show up within a minute).
func acceptOCM(t *testing.T, name string, labels map[string]string) {
	t.Helper()
	eventually(t, 5*time.Minute, "ManagedCluster "+name+" accepted", func() (bool, string) {
		csrs, err := mgmt.CertificatesV1().CertificateSigningRequests().List(ctx, metav1.ListOptions{
			LabelSelector: "open-cluster-management.io/cluster-name=" + name})
		if err != nil {
			return false, err.Error()
		}
		for i := range csrs.Items {
			c := &csrs.Items[i]
			if len(c.Status.Conditions) > 0 {
				continue
			}
			c.Status.Conditions = append(c.Status.Conditions, certv1.CertificateSigningRequestCondition{
				Type: certv1.CertificateApproved, Status: corev1.ConditionTrue, Reason: "KWOIe2e", Message: "approved by the KWOI e2e test"})
			if _, err := mgmt.CertificatesV1().CertificateSigningRequests().UpdateApproval(ctx, c.Name, c, metav1.UpdateOptions{}); err != nil {
				return false, err.Error()
			}
		}
		lbl := map[string]any{ocmLabel: "true"}
		for k, v := range labels {
			lbl[k] = v
		}
		p := map[string]any{"metadata": map[string]any{"labels": lbl}, "spec": map[string]any{"hubAcceptsClient": true, "leaseDurationSeconds": 10}}
		b, _ := (&unstructured.Unstructured{Object: p}).MarshalJSON()
		if _, err := mgmtDyn.Resource(ocmMCGVR).Patch(ctx, name, types.MergePatchType, b, metav1.PatchOptions{}); err != nil {
			return false, err.Error() // the ManagedCluster appears after the agent's first CSR
		}
		return len(csrs.Items) > 0, fmt.Sprintf("%d CSRs", len(csrs.Items))
	})
}

func mcCondition(u *unstructured.Unstructured, typ string) string {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == typ {
			s, _ := m["status"].(string)
			return s
		}
	}
	return ""
}

func mcConditionReason(u *unstructured.Unstructured, typ string) string {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == typ {
			r, _ := m["reason"].(string)
			return r
		}
	}
	return ""
}

func waitManagedCluster(t *testing.T, name, available string, timeout time.Duration) *unstructured.Unstructured {
	t.Helper()
	var last *unstructured.Unstructured
	eventually(t, timeout, fmt.Sprintf("ManagedCluster %s joined, available=%s", name, available), func() (bool, string) {
		u, err := mgmtDyn.Resource(ocmMCGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		last = u
		conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
		return mcCondition(u, "ManagedClusterJoined") == "True" && mcCondition(u, "ManagedClusterConditionAvailable") == available, fmt.Sprint(conds)
	})
	return last
}

func cleanupOCM(t *testing.T, prefix string) {
	sel := metav1.ListOptions{LabelSelector: ocmLabel}
	_ = mgmtDyn.Resource(ocmPlacementGVR).Namespace(ocmPlacementNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{})
	if mcs, err := mgmtDyn.Resource(ocmMCGVR).List(ctx, sel); err == nil {
		for _, mc := range mcs.Items {
			_ = mgmtDyn.Resource(ocmWorkGVR).Namespace(mc.GetName()).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{})
		}
	}
	// The hosted Klusterlet's finalizer cleans up the managed cluster, so delete it while the
	// simulated cluster exists and is reachable.
	if l, err := admin.ListClusters(); err == nil {
		on := true
		for _, c := range l {
			if strings.HasPrefix(c.Name, prefix) {
				_, _ = admin.UpdateCluster(c.Name, apiserver.ClusterSpec{Available: &on})
			}
		}
	}
	_ = mgmtDyn.Resource(ocmKlusterletGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	n := 0
	if l, err := mgmtDyn.Resource(ocmKlusterletGVR).List(ctx, sel); err == nil {
		n = len(l.Items)
	}
	eventually(t, 5*time.Minute+time.Duration(n)*2*time.Second, "Klusterlets removed", func() (bool, string) {
		l, err := mgmtDyn.Resource(ocmKlusterletGVR).List(ctx, sel)
		if err != nil {
			return false, err.Error()
		}
		return len(l.Items) == 0, fmt.Sprintf("%d left", len(l.Items))
	})
	_ = mgmtDyn.Resource(ocmMCGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, sel)
	if nss, err := mgmt.CoreV1().Namespaces().List(ctx, sel); err == nil {
		for _, ns := range nss.Items {
			_ = mgmt.CoreV1().Namespaces().Delete(ctx, ns.Name, metav1.DeleteOptions{})
		}
	}
	// The next run reuses the namespace names: wait until they are gone.
	eventually(t, 5*time.Minute, "klusterlet namespaces removed", func() (bool, string) {
		l, err := mgmt.CoreV1().Namespaces().List(ctx, sel)
		if err != nil {
			return false, err.Error()
		}
		return len(l.Items) == 0, fmt.Sprintf("%d left", len(l.Items))
	})
	_, _ = admin.DeleteClusters(false, prefix)
}

func ocmWork(name string, replicas int) map[string]any {
	return map[string]any{"apiVersion": "work.open-cluster-management.io/v1", "kind": "ManifestWork",
		"metadata": map[string]any{"name": "demo", "namespace": name, "labels": map[string]any{ocmLabel: "true"}},
		"spec": map[string]any{
			"workload": map[string]any{"manifests": []any{
				map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "ocm-demo"}},
				map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
					"metadata": map[string]any{"name": "ocm-config", "namespace": "ocm-demo"}, "data": map[string]any{"cluster": name}},
				map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
					"metadata": map[string]any{"name": "web", "namespace": "ocm-demo"},
					"spec": map[string]any{"replicas": replicas,
						"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
						"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
							"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": "nginx:1.27"}}}}}},
			}},
			"manifestConfigs": []any{map[string]any{
				"resourceIdentifier": map[string]any{"group": "apps", "resource": "deployments", "name": "web", "namespace": "ocm-demo"},
				"feedbackRules": []any{map[string]any{"type": "JSONPaths",
					"jsonPaths": []any{map[string]any{"name": "readyReplicas", "path": ".status.readyReplicas"}}}}}},
		}}
}

// workFeedback returns the readyReplicas status feedback of the ManifestWork's Deployment.
func workFeedback(u *unstructured.Unstructured) (int64, bool) {
	ms, _, _ := unstructured.NestedSlice(u.Object, "status", "resourceStatus", "manifests")
	for _, m := range ms {
		mm, _ := m.(map[string]any)
		vals, _, _ := unstructured.NestedSlice(mm, "statusFeedback", "values")
		for _, v := range vals {
			vm, _ := v.(map[string]any)
			if vm["name"] == "readyReplicas" {
				i, ok, _ := unstructured.NestedInt64(vm, "fieldValue", "integer")
				return i, ok
			}
		}
	}
	return 0, false
}

func TestOCMHosted(t *testing.T) {
	setup(t)
	bootstrap := ocmBootstrap(t)
	const prefix = "ocm-e2e-"
	cleanupOCM(t, prefix)
	t.Cleanup(func() { cleanupOCM(t, prefix) })

	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "ocm-e2e", Count: 3, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != 3 {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	sims := map[string]kubernetes.Interface{}
	var names []string
	for _, cr := range creds {
		registerOCM(t, cr, bootstrap)
		sims[cr.Name] = simClientFor(cr)
		names = append(names, cr.Name)
	}

	t.Run("register-accept-available", func(t *testing.T) {
		for i, n := range names {
			acceptOCM(t, n, map[string]string{"env": []string{"dev", "prod", "prod"}[i]})
		}
		for _, n := range names {
			u := waitManagedCluster(t, n, "True", 5*time.Minute)
			ver, _, _ := unstructured.NestedString(u.Object, "status", "version", "kubernetes")
			cpu, _, _ := unstructured.NestedString(u.Object, "status", "capacity", "cpu")
			if ver == "" || cpu == "" {
				t.Fatalf("%s: no version/capacity in status: %v", n, u.Object["status"])
			}
			t.Logf("%s: kubernetes %s, cpu capacity %s", n, ver, cpu)
		}
		// The agent created its namespace in the simulated cluster, not in the management cluster.
		if _, err := sims[names[0]].CoreV1().Namespaces().Get(ctx, "open-cluster-management-"+names[0], metav1.GetOptions{}); err != nil {
			t.Fatalf("agent namespace in the simulated cluster: %v", err)
		}
	})

	t.Run("manifestwork-applied-with-status-feedback", func(t *testing.T) {
		for _, n := range names {
			applyU(t, ocmWorkGVR, ocmWork(n, 2))
		}
		for _, n := range names {
			eventually(t, 3*time.Minute, "ManifestWork in "+n+" Applied, Available, feedback readyReplicas=2", func() (bool, string) {
				u, err := mgmtDyn.Resource(ocmWorkGVR).Namespace(n).Get(ctx, "demo", metav1.GetOptions{})
				if err != nil {
					return false, err.Error()
				}
				r, ok := workFeedback(u)
				return mcCondition(u, "Applied") == "True" && mcCondition(u, "Available") == "True" && ok && r == 2,
					fmt.Sprint(u.Object["status"])
			})
			d, err := configMapIn(sims[n], "ocm-demo", "ocm-config")
			if err != nil || d["cluster"] != n {
				t.Fatalf("ConfigMap in %s: %v %v", n, d, err)
			}
		}
	})

	t.Run("placement-by-label", func(t *testing.T) {
		applyU(t, ocmNSGVR, map[string]any{"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": ocmPlacementNS, "labels": map[string]any{ocmLabel: "true"}}})
		applyU(t, ocmBindingGVR, map[string]any{"apiVersion": "cluster.open-cluster-management.io/v1beta2", "kind": "ManagedClusterSetBinding",
			"metadata": map[string]any{"name": "default", "namespace": ocmPlacementNS}, "spec": map[string]any{"clusterSet": "default"}})
		applyU(t, ocmPlacementGVR, map[string]any{"apiVersion": "cluster.open-cluster-management.io/v1beta1", "kind": "Placement",
			"metadata": map[string]any{"name": "prod", "namespace": ocmPlacementNS},
			"spec": map[string]any{"clusterSets": []any{"default"}, "predicates": []any{map[string]any{
				"requiredClusterSelector": map[string]any{"labelSelector": map[string]any{
					"matchLabels": map[string]any{"env": "prod", ocmLabel: "true"}}}}}}})
		want := names[1] + "," + names[2]
		eventually(t, 2*time.Minute, "PlacementDecision selects the prod clusters", func() (bool, string) {
			l, err := mgmtDyn.Resource(ocmDecisionGVR).Namespace(ocmPlacementNS).List(ctx, metav1.ListOptions{
				LabelSelector: "cluster.open-cluster-management.io/placement=prod"})
			if err != nil {
				return false, err.Error()
			}
			var got []string
			for _, d := range l.Items {
				ds, _, _ := unstructured.NestedSlice(d.Object, "status", "decisions")
				for _, x := range ds {
					m, _ := x.(map[string]any)
					got = append(got, fmt.Sprint(m["clusterName"]))
				}
			}
			sort.Strings(got)
			return strings.Join(got, ",") == want, strings.Join(got, ",")
		})
	})

	t.Run("outage-and-recovery", func(t *testing.T) {
		n := names[1]
		off, on := false, true
		if _, err := admin.UpdateCluster(n, apiserver.ClusterSpec{Available: &off}); err != nil {
			t.Fatal(err)
		}
		restored := false
		defer func() { // never leave the cluster down: the Klusterlet's cleanup needs it
			if !restored {
				_, _ = admin.UpdateCluster(n, apiserver.ClusterSpec{Available: &on})
			}
		}()
		// The agent probes the managed API server and reports False (it keeps renewing its lease,
		// so the hub does not fall back to Unknown).
		u := waitManagedCluster(t, n, "False", 5*time.Minute)
		if r := mcConditionReason(u, "ManagedClusterConditionAvailable"); r != "ManagedClusterKubeAPIServerUnavailable" {
			t.Fatalf("unavailable for another reason: %s", r)
		}
		if _, err := admin.UpdateCluster(n, apiserver.ClusterSpec{Available: &on}); err != nil {
			t.Fatal(err)
		}
		restored = true
		waitManagedCluster(t, n, "True", 5*time.Minute)
	})

	t.Run("delete-manifestwork-removes-resources", func(t *testing.T) {
		n := names[0]
		if err := mgmtDyn.Resource(ocmWorkGVR).Namespace(n).Delete(ctx, "demo", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "ManifestWork resources removed from "+n, func() (bool, string) {
			_, err := sims[n].CoreV1().Namespaces().Get(ctx, "ocm-demo", metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return true, ""
			}
			_, err2 := configMapIn(sims[n], "ocm-demo", "ocm-config")
			return false, fmt.Sprint(err, err2)
		})
	})
}

// TestOCMHostedScale: N hosted managed clusters (KWOI_OCM_CLUSTERS, default 10) with one
// ManifestWork each; measures registration and apply times and the per-cluster agent memory in
// the management cluster.
func TestOCMHostedScale(t *testing.T) {
	setup(t)
	bootstrap := ocmBootstrap(t)
	n := 10
	if v, err := strconv.Atoi(os.Getenv("KWOI_OCM_CLUSTERS")); err == nil && v > 0 {
		n = v
	}
	const prefix = "ocs-e2e-"
	cleanupOCM(t, prefix)
	t.Cleanup(func() { cleanupOCM(t, prefix) })
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "ocs-e2e", Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != n {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	t0 := time.Now()
	for _, cr := range creds {
		registerOCM(t, cr, bootstrap)
	}
	for _, cr := range creds {
		acceptOCM(t, cr.Name, nil)
	}
	eventually(t, time.Duration(10+n/5)*time.Minute, fmt.Sprintf("all %d ManagedClusters available", n), func() (bool, string) {
		ok := 0
		for _, cr := range creds {
			if u, err := mgmtDyn.Resource(ocmMCGVR).Get(ctx, cr.Name, metav1.GetOptions{}); err == nil &&
				mcCondition(u, "ManagedClusterJoined") == "True" && mcCondition(u, "ManagedClusterConditionAvailable") == "True" {
				ok++
			}
		}
		return ok == n, fmt.Sprintf("%d/%d", ok, n)
	})
	t.Logf("%d clusters registered and available %.0fs after the first Klusterlet", n, time.Since(t0).Seconds())
	t1 := time.Now()
	for _, cr := range creds {
		applyU(t, ocmWorkGVR, ocmWork(cr.Name, 1))
	}
	eventually(t, time.Duration(10+n/5)*time.Minute, fmt.Sprintf("all %d ManifestWorks Available with feedback", n), func() (bool, string) {
		ok := 0
		for _, cr := range creds {
			if u, err := mgmtDyn.Resource(ocmWorkGVR).Namespace(cr.Name).Get(ctx, "demo", metav1.GetOptions{}); err == nil {
				if r, has := workFeedback(u); has && r == 1 && mcCondition(u, "Available") == "True" {
					ok++
				}
			}
		}
		return ok == n, fmt.Sprintf("%d/%d", ok, n)
	})
	t.Logf("%d ManifestWorks Available with feedback %.0fs after creation", n, time.Since(t1).Seconds())
	var agentMiB, agentCPU, hubMiB float64
	agents := 0
	for k, u := range containerUsage(t) {
		switch {
		case strings.HasPrefix(k, "klusterlet-"):
			agentMiB += u.WorkingSetMiB
			agentCPU += u.CPUCores
			agents++
		case strings.HasPrefix(k, "open-cluster-management"):
			hubMiB += u.WorkingSetMiB
			t.Logf("  %s %.0f MiB %.2f cores", k, u.WorkingSetMiB, u.CPUCores)
		}
	}
	t.Logf("agents: %d containers, %.0f MiB total (%.1f MiB per cluster), %.2f cores; hub and operators %.0f MiB",
		agents, agentMiB, agentMiB/float64(n), agentCPU, hubMiB)
}
