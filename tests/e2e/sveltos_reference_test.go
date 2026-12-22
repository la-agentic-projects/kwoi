package e2e

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Task 18: the same Sveltos policyRefs switch on the real kind reference cluster (kwoi-ref) and
// on a simulated cluster. Switching a ClusterProfile from ConfigMap A to ConfigMap B that
// deploys the same resources must have the same observable outcome on both.

const (
	refNS      = "sveltos-ref"
	refProfile = "switch-web"
	refLabel   = "kwoi.dev/policy-switch"
	refAppNS   = "switch-app"
	refSimName = "sps-00000"
	refName    = "kwoi-ref"
)

func switchPolicy(t *testing.T, name string) {
	t.Helper()
	y := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: switch-cfg\n  namespace: %s\ndata:\n  key: value\n", refAppNS, refAppNS)
	applyU(t, configMapGVR, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "data": map[string]any{"app.yaml": y}})
}

func kindKubeconfig(t *testing.T, internal bool) []byte {
	t.Helper()
	args := []string{"get", "kubeconfig", "--name", refName}
	if internal {
		args = append(args, "--internal")
	}
	out, err := exec.Command("kind", args...).Output()
	if err != nil {
		t.Skipf("reference cluster %s not available (make test-compatibility creates it): %v", refName, err)
	}
	return out
}

// switchOutcome is what the test compares between the real and the simulated cluster.
type switchOutcome struct {
	status, failure, nsRef, cmRef string
}

func (o switchOutcome) String() string {
	return fmt.Sprintf("status=%s namespace-ref=%s configmap-ref=%s failure=%q", o.status, o.nsRef, o.cmRef, o.failure)
}

func readOutcome(cluster string, c kubernetes.Interface) switchOutcome {
	o := switchOutcome{}
	cs, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(refNS).Get(ctx, refProfile+"-sveltos-"+cluster, metav1.GetOptions{})
	if err == nil {
		fs, _, _ := unstructured.NestedSlice(cs.Object, "status", "featureSummaries")
		for _, f := range fs {
			m := f.(map[string]any)
			if m["featureID"] == "Resources" {
				o.status, _ = m["status"].(string)
				o.failure, _ = m["failureMessage"].(string)
			}
		}
	}
	if ns, err := c.CoreV1().Namespaces().Get(ctx, refAppNS, metav1.GetOptions{}); err == nil {
		o.nsRef = ns.Annotations["projectsveltos.io/reference-name"]
	}
	if cm, err := c.CoreV1().ConfigMaps(refAppNS).Get(ctx, "switch-cfg", metav1.GetOptions{}); err == nil {
		o.cmRef = cm.Annotations["projectsveltos.io/reference-name"]
	}
	return o
}

func cleanupSwitch(t *testing.T, ref kubernetes.Interface) {
	_ = mgmtDyn.Resource(clusterProfileGVR).Delete(ctx, refProfile, metav1.DeleteOptions{})
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		_, err := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, refProfile, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		time.Sleep(3 * time.Second)
	}
	_ = mgmtDyn.Resource(sveltosClusterGVR).Namespace(refNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: refLabel})
	_ = mgmt.CoreV1().Secrets(refNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: refLabel})
	_ = admin.DeleteCluster(refSimName)
	_ = ref.CoreV1().Namespaces().Delete(ctx, refAppNS, metav1.DeleteOptions{})
}

func TestSveltosPolicySwitchReference(t *testing.T) {
	setup(t)
	sveltosInstalled(t)
	external := kindKubeconfig(t, false)
	internal := kindKubeconfig(t, true)
	refCfg, err := clientcmd.RESTConfigFromKubeConfig(external)
	if err != nil {
		t.Fatal(err)
	}
	ref := kubernetes.NewForConfigOrDie(refCfg)
	cleanupSwitch(t, ref)
	eventually(t, 2*time.Minute, "switch-app namespace gone in reference cluster", func() (bool, string) {
		_, err := ref.CoreV1().Namespaces().Get(ctx, refAppNS, metav1.GetOptions{})
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})

	avail := true
	if _, err := admin.CreateCluster(apiserver.ClusterSpec{Name: refSimName, Available: &avail}); err != nil {
		t.Fatal(err)
	}
	simCreds, err := admin.AllCredentials(refSimName)
	if err != nil || len(simCreds) != 1 {
		t.Fatalf("credentials: %v %d", err, len(simCreds))
	}
	sim := simClientFor(simCreds[0])

	_, _ = mgmt.CoreV1().Namespaces().Create(ctx, nsObj(refNS), metav1.CreateOptions{})
	lbl := map[string]any{refLabel: "true"}
	for name, kc := range map[string][]byte{refName: internal, refSimName: kubeconfigFor(simCreds[0])} {
		applyU(t, secretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
			"metadata":   map[string]any{"name": name + "-sveltos-kubeconfig", "namespace": refNS, "labels": lbl},
			"stringData": map[string]any{"kubeconfig": string(kc)}})
		applyU(t, sveltosClusterGVR, map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"name": name, "namespace": refNS, "labels": lbl}})
	}
	eventually(t, 2*time.Minute, "both SveltosClusters ready", func() (bool, string) {
		r1, r2 := false, false
		if u, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(refNS).Get(ctx, refName, metav1.GetOptions{}); err == nil {
			r1, _, _ = unstructured.NestedBool(u.Object, "status", "ready")
		}
		if u, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(refNS).Get(ctx, refSimName, metav1.GetOptions{}); err == nil {
			r2, _, _ = unstructured.NestedBool(u.Object, "status", "ready")
		}
		return r1 && r2, fmt.Sprintf("%s=%t %s=%t", refName, r1, refSimName, r2)
	})

	both := func(desc string, pred func(o switchOutcome) bool) {
		t.Helper()
		eventually(t, 3*time.Minute, desc, func() (bool, string) {
			a, b := readOutcome(refName, ref), readOutcome(refSimName, sim)
			return pred(a) && pred(b), fmt.Sprintf("real: %s | simulated: %s", a, b)
		})
	}

	switchPolicy(t, "switch-policy-a")
	switchPolicy(t, "switch-policy-b")
	applyU(t, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": refProfile},
		"spec": map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{refLabel: "true"}},
			"syncMode":   "Continuous",
			"policyRefs": []any{map[string]any{"name": "switch-policy-a", "namespace": "default", "kind": "ConfigMap"}}}})
	both("policy A provisioned on both clusters", func(o switchOutcome) bool {
		return o.status == "Provisioned" && o.nsRef == "switch-policy-a" && o.cmRef == "switch-policy-a"
	})

	if _, err := mgmtDyn.Resource(clusterProfileGVR).Patch(ctx, refProfile, types.MergePatchType,
		[]byte(`{"spec":{"policyRefs":[{"name":"switch-policy-b","namespace":"default","kind":"ConfigMap"}]}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	// Settled: either B took over, or Sveltos reports a failure.
	both("policy switch settled on both clusters", func(o switchOutcome) bool {
		return (o.status == "Provisioned" && o.nsRef == "switch-policy-b") || (o.status == "Failed" && o.failure != "")
	})
	time.Sleep(30 * time.Second)
	a, b := readOutcome(refName, ref), readOutcome(refSimName, sim)
	t.Logf("real cluster:      %s", a)
	t.Logf("simulated cluster: %s", b)
	norm := func(s string) string { return strings.TrimSpace(s) }
	if a.status != b.status || a.nsRef != b.nsRef || a.cmRef != b.cmRef || norm(a.failure) != norm(b.failure) {
		t.Fatalf("outcome differs between real and simulated cluster:\nreal:      %s\nsimulated: %s", a, b)
	}
	cleanupSwitch(t, ref)
}
