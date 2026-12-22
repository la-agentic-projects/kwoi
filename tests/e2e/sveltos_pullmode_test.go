package e2e

import (
	"fmt"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Task 13: Sveltos pull mode with simulated clusters. `scripts/e2e-argocd.sh sveltos-pull`
// registers srp-00000/1 with `sveltosctl register cluster --pullmode`; the registration objects
// live in the simulated clusters and the real sveltos-applier runs in the management cluster
// with --kubeconfig pointing at its simulated cluster (hybrid). Sveltos itself does not push to
// these clusters: the applier pulls ConfigurationGroups and applies them.

const (
	pullNS      = "sveltos-pull"
	pullProfile = "pull-web"
	pullAppNS   = "pull-app"
)

var pullClusters = []string{"srp-00000", "srp-00001"}

func pullPolicy(t *testing.T, version string) {
	t.Helper()
	y := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: pull-cfg\n  namespace: %s\ndata:\n  version: %s\n", pullAppNS, pullAppNS, version)
	applyU(t, configMapGVR, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "pull-policy", "namespace": "default"}, "data": map[string]any{"app.yaml": y}})
}

// pullCfg returns the add-on version and owner annotation in a simulated cluster ("" if absent).
func pullCfg(cr apiserver.Credentials) (version, owner string) {
	cm, err := simClientFor(cr).CoreV1().ConfigMaps(pullAppNS).Get(ctx, "pull-cfg", metav1.GetOptions{})
	if err != nil {
		return "", ""
	}
	return cm.Data["version"], cm.Annotations["projectsveltos.io/owner-name"]
}

func deletePullProfile(t *testing.T) {
	_ = mgmtDyn.Resource(clusterProfileGVR).Delete(ctx, pullProfile, metav1.DeleteOptions{})
	eventually(t, 3*time.Minute, "ClusterProfile "+pullProfile+" gone", func() (bool, string) {
		_, err := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, pullProfile, metav1.GetOptions{})
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})
}

func TestSveltosPullMode(t *testing.T) {
	setup(t)
	sveltosInstalled(t)
	for _, n := range pullClusters {
		sc, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(pullNS).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			t.Skipf("pull-mode cluster %s/%s not registered: run scripts/e2e-argocd.sh sveltos-pull", pullNS, n)
		}
		if err != nil {
			t.Fatal(err)
		}
		if pm, _, _ := unstructured.NestedBool(sc.Object, "spec", "pullMode"); !pm {
			t.Fatalf("SveltosCluster %s is not in pull mode", n)
		}
	}
	all, err := admin.AllCredentials("srp-")
	if err != nil {
		t.Fatal(err)
	}
	var creds []apiserver.Credentials
	for _, cr := range all {
		for _, n := range pullClusters {
			if cr.Name == n {
				creds = append(creds, cr)
			}
		}
	}
	if len(creds) != len(pullClusters) {
		t.Fatalf("simulated pull-mode clusters missing in KWOI: %d/%d (KWOI restarted? rerun sveltos-pull)", len(creds), len(pullClusters))
	}
	deletePullProfile(t)

	eventually(t, 3*time.Minute, "pull-mode clusters ready, applier reporting", func() (bool, string) {
		detail := ""
		ok := true
		for _, n := range pullClusters {
			sc, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(pullNS).Get(ctx, n, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			r, _, _ := unstructured.NestedBool(sc.Object, "status", "ready")
			rep, _, _ := unstructured.NestedString(sc.Object, "status", "agentLastReportTime")
			ok = ok && r && rep != ""
			detail += fmt.Sprintf("%s ready=%t agentLastReportTime=%q ", n, r, rep)
		}
		return ok, detail
	})

	versionsAre := func(want string) func() (bool, string) {
		return func() (bool, string) {
			ok := true
			detail := ""
			for _, cr := range creds {
				v, owner := pullCfg(cr)
				ok = ok && v == want && owner == pullProfile
				detail += fmt.Sprintf("%s=%q(owner %q) ", cr.Name, v, owner)
			}
			return ok, detail
		}
	}

	pullPolicy(t, "v1")
	applyU(t, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": pullProfile},
		"spec": map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"kwoi.dev/pull": "srp"}},
			"syncMode":   "Continuous",
			"policyRefs": []any{map[string]any{"name": "pull-policy", "namespace": "default", "kind": "ConfigMap"}}}})
	eventually(t, 3*time.Minute, "add-on pulled into both simulated clusters", versionsAre("v1"))
	eventually(t, 2*time.Minute, "ClusterSummaries Provisioned", func() (bool, string) {
		total, prov, failed, err := summariesProvisioned(pullNS, pullProfile)
		return err == nil && total == len(creds) && prov == total, fmt.Sprintf("total=%d provisioned=%d failed=%d %v", total, prov, failed, err)
	})

	pullPolicy(t, "v2")
	eventually(t, 3*time.Minute, "update pulled into both simulated clusters", versionsAre("v2"))

	deletePullProfile(t)
	eventually(t, 3*time.Minute, "add-on withdrawn from both simulated clusters", func() (bool, string) {
		ok := true
		detail := ""
		for _, cr := range creds {
			v, _ := pullCfg(cr)
			ok = ok && v == ""
			detail += fmt.Sprintf("%s=%q ", cr.Name, v)
		}
		return ok, detail
	})
}
