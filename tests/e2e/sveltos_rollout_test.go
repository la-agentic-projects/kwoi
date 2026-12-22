package e2e

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Task 12: Sveltos rollout strategies (maxUpdate, ClusterPromotion, paused clusters) with
// simulated clusters that become unavailable (API answers 503) or reject the deployment.

const (
	rolloutNS     = "sveltos-rollout"
	rolloutLabel  = "kwoi.dev/sveltos-rollout"
	rolloutStage  = "kwoi.dev/stage"
	rolloutAppNS  = "rollout-app"
	holdFinalizer = "kwoi.dev/e2e-hold"
)

var (
	clusterPromotionGVR = schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterpromotions"}
	configMapGVR        = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	rolloutPrefixes     = []string{"sra", "srb", "src"}
)

// rolloutPolicy writes the add-on ConfigMap: a Namespace and a ConfigMap carrying version.
func rolloutPolicy(t *testing.T, name, version string) {
	t.Helper()
	y := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: rollout-cfg\n  namespace: %s\ndata:\n  version: %s\n", rolloutAppNS, rolloutAppNS, version)
	applyU(t, configMapGVR, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "data": map[string]any{"app.yaml": y}})
}

// rolloutExtraPolicy is a second add-on (ConfigMap rollout-cfg2); adding it to a ClusterProfile
// changes the profile's spec, which is what maxUpdate limits.
func rolloutExtraPolicy(t *testing.T, name string) {
	t.Helper()
	y := fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: rollout-cfg2\n  namespace: %s\ndata:\n  added: \"true\"\n", rolloutAppNS)
	applyU(t, configMapGVR, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "default"}, "data": map[string]any{"extra.yaml": y}})
}

func hasExtra(cr apiserver.Credentials) bool {
	_, err := simClientFor(cr).CoreV1().ConfigMaps(rolloutAppNS).Get(ctx, "rollout-cfg2", metav1.GetOptions{})
	return err == nil
}

func countExtra(creds []apiserver.Credentials) int {
	n := 0
	for _, cr := range creds {
		if hasExtra(cr) {
			n++
		}
	}
	return n
}

// fastHealthChecks makes Sveltos detect unavailable clusters within ~20 s (default: checks
// every minute, several consecutive failures).
func fastHealthChecks(t *testing.T, creds []apiserver.Credentials) {
	t.Helper()
	for _, cr := range creds {
		if _, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(rolloutNS).Patch(ctx, cr.Name, types.MergePatchType,
			[]byte(`{"spec":{"connectionCheckInterval":"10s","consecutiveFailureThreshold":2}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func createRolloutClusters(t *testing.T, prefix string, n int) []apiserver.Credentials {
	t.Helper()
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: prefix, Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix + "-")
	if err != nil || len(creds) != n {
		t.Fatalf("credentials %s: %v (%d)", prefix, err, len(creds))
	}
	sort.Slice(creds, func(i, j int) bool { return creds[i].Name < creds[j].Name })
	return creds
}

// breakDeployment leaves the add-on namespace Terminating (held by a finalizer), so the
// simulated cluster rejects the add-on's ConfigMap with 403 as a real cluster would.
func breakDeployment(t *testing.T, cr apiserver.Credentials) {
	t.Helper()
	c := simClientFor(cr)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: rolloutAppNS, Finalizers: []string{holdFinalizer}}}
	if _, err := c.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.CoreV1().Namespaces().Delete(ctx, rolloutAppNS, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := c.CoreV1().Namespaces().Get(ctx, rolloutAppNS, metav1.GetOptions{})
	if err != nil || got.Status.Phase != corev1.NamespaceTerminating {
		t.Fatalf("namespace %s in %s not Terminating: %v %v", rolloutAppNS, cr.Name, err, got)
	}
}

// cfgVersion reads the add-on version from the simulated cluster: "" when absent.
func cfgVersion(cr apiserver.Credentials) string {
	cm, err := simClientFor(cr).CoreV1().ConfigMaps(rolloutAppNS).Get(ctx, "rollout-cfg", metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return ""
	case err != nil:
		return "error"
	}
	return cm.Data["version"]
}

func countVersion(creds []apiserver.Credentials, v string) int {
	n := 0
	for _, cr := range creds {
		if cfgVersion(cr) == v {
			n++
		}
	}
	return n
}

func setAvailable(t *testing.T, name string, v bool) {
	t.Helper()
	if _, err := admin.UpdateCluster(name, apiserver.ClusterSpec{Available: &v}); err != nil {
		t.Fatal(err)
	}
}

func setPaused(t *testing.T, name string, v bool) {
	t.Helper()
	if _, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(rolloutNS).Patch(ctx, name, types.MergePatchType,
		[]byte(fmt.Sprintf(`{"spec":{"paused":%t}}`, v)), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

// connectionStatus is SveltosCluster status.connectionStatus (Healthy/Down). status.ready stays
// true once a cluster was reachable, so it does not reflect later outages.
func connectionStatus(name string) string {
	u, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(rolloutNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err.Error()
	}
	c, _, _ := unstructured.NestedString(u.Object, "status", "connectionStatus")
	return c
}

func sveltosClusterReady(name string) bool {
	u, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(rolloutNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false
	}
	r, _, _ := unstructured.NestedBool(u.Object, "status", "ready")
	return r
}

func updatingClusters(profile string) (int, error) {
	cp, err := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, profile, metav1.GetOptions{})
	if err != nil {
		return 0, err
	}
	upd, _, _ := unstructured.NestedSlice(cp.Object, "status", "updatingClusters", "clusters")
	return len(upd), nil
}

// promotionStage is the part of ClusterPromotion status.stages[] the test asserts on.
type promotionStage struct {
	name                                         string
	matching, provisioned, provisioning, pending int64
	failed                                       int64
	failedClusters                               []string
	description, failure                         string
}

func promotionStatus(name string) (current string, stages map[string]promotionStage, err error) {
	u, err := mgmtDyn.Resource(clusterPromotionGVR).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", nil, err
	}
	current, _, _ = unstructured.NestedString(u.Object, "status", "currentStageName")
	stages = map[string]promotionStage{}
	l, _, _ := unstructured.NestedSlice(u.Object, "status", "stages")
	for _, it := range l {
		m := it.(map[string]any)
		s := promotionStage{}
		s.name, _, _ = unstructured.NestedString(m, "name")
		s.matching, _, _ = unstructured.NestedInt64(m, "clusterCounts", "matching")
		s.provisioned, _, _ = unstructured.NestedInt64(m, "clusterCounts", "provisioned")
		s.provisioning, _, _ = unstructured.NestedInt64(m, "clusterCounts", "provisioning")
		s.pending, _, _ = unstructured.NestedInt64(m, "clusterCounts", "pending")
		s.failed, _, _ = unstructured.NestedInt64(m, "clusterCounts", "failed")
		s.description, _, _ = unstructured.NestedString(m, "currentStatusDescription")
		s.failure, _, _ = unstructured.NestedString(m, "failureMessage")
		fc, _, _ := unstructured.NestedSlice(m, "failedClusters")
		for _, f := range fc {
			n, _, _ := unstructured.NestedString(f.(map[string]any), "clusterRef", "name")
			s.failedClusters = append(s.failedClusters, n)
		}
		stages[s.name] = s
	}
	return current, stages, nil
}

func (s promotionStage) String() string {
	return fmt.Sprintf("%s{matching=%d provisioned=%d provisioning=%d pending=%d failed=%d %v %q %q}",
		s.name, s.matching, s.provisioned, s.provisioning, s.pending, s.failed, s.failedClusters, s.description, s.failure)
}

func promotionLine(name string) string {
	cur, st, err := promotionStatus(name)
	if err != nil {
		return err.Error()
	}
	parts := []string{"current=" + cur}
	for _, n := range []string{"canary", "prod"} {
		parts = append(parts, st[n].String())
	}
	return strings.Join(parts, " ")
}

// applyPromotion creates a two-stage ClusterPromotion (canary with maxFailedClusters, then prod).
func applyPromotion(t *testing.T, name, group, policy string, maxFailed int) {
	t.Helper()
	sel := func(stage string) map[string]any {
		return map[string]any{"matchLabels": map[string]any{rolloutLabel: group, rolloutStage: stage}}
	}
	applyU(t, clusterPromotionGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterPromotion",
		"metadata": map[string]any{"name": name},
		"spec": map[string]any{
			"profileSpec": map[string]any{"syncMode": "Continuous",
				"policyRefs": []any{map[string]any{"name": policy, "namespace": "default", "kind": "ConfigMap"}}},
			"stages": []any{
				map[string]any{"name": "canary", "clusterSelector": sel("canary"), "maxFailedClusters": maxFailed,
					"waitForPausedClusters": true, "trigger": map[string]any{"auto": map[string]any{"delay": "5s"}}},
				map[string]any{"name": "prod", "clusterSelector": sel("prod")},
			}}})
}

// holdFor fails the test if cond stops holding during d.
func holdFor(t *testing.T, d time.Duration, what string, cond func() (bool, string)) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if ok, detail := cond(); !ok {
			t.Fatalf("%s no longer holds: %s", what, detail)
		}
		time.Sleep(3 * time.Second)
	}
	_, detail := cond()
	t.Logf("%s held for %s: %s", what, d, detail)
}

// cleanupRollouts removes ClusterPromotions/ClusterProfiles first (Sveltos withdraws add-ons
// while clusters still exist), then SveltosClusters, Secrets and the simulated clusters.
func cleanupRollouts(t *testing.T) {
	for _, p := range rolloutPrefixes {
		if creds, err := admin.AllCredentials(p + "-"); err == nil {
			tr := true
			for _, cr := range creds {
				_, _ = admin.UpdateCluster(cr.Name, apiserver.ClusterSpec{Available: &tr})
			}
		}
	}
	for _, n := range []string{"rollout-promo-ok", "rollout-promo-stop"} {
		_ = mgmtDyn.Resource(clusterPromotionGVR).Delete(ctx, n, metav1.DeleteOptions{})
	}
	_ = mgmtDyn.Resource(clusterProfileGVR).Delete(ctx, "rollout-max", metav1.DeleteOptions{})
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		pr, err1 := mgmtDyn.Resource(clusterPromotionGVR).List(ctx, metav1.ListOptions{})
		_, err2 := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, "rollout-max", metav1.GetOptions{})
		cs, err3 := mgmtDyn.Resource(clusterSummaryGVR).Namespace(rolloutNS).List(ctx, metav1.ListOptions{})
		promos := 0
		if err1 == nil {
			for _, it := range pr.Items {
				if strings.HasPrefix(it.GetName(), "rollout-") {
					promos++
				}
			}
		}
		if err1 == nil && apierrors.IsNotFound(err2) && err3 == nil && promos == 0 && len(cs.Items) == 0 {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if l, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(rolloutNS).List(ctx, metav1.ListOptions{}); err == nil && len(l.Items) > 0 {
		t.Logf("cleanup: removing finalizers of %d remaining ClusterSummaries", len(l.Items))
		for _, u := range l.Items {
			_, _ = mgmtDyn.Resource(clusterSummaryGVR).Namespace(rolloutNS).Patch(ctx, u.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
		}
	}
	_ = mgmtDyn.Resource(sveltosClusterGVR).Namespace(rolloutNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: rolloutLabel})
	_ = mgmt.CoreV1().Secrets(rolloutNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: rolloutLabel})
	for _, p := range rolloutPrefixes {
		_, _ = admin.DeleteClusters(false, p+"-")
	}
}

// TestSveltosRollouts validates Sveltos rollout features against simulated clusters that fail
// mid-rollout. Every assertion reads Sveltos status objects or the simulated clusters' API.
func TestSveltosRollouts(t *testing.T) {
	setup(t)
	sveltosInstalled(t)
	cleanupRollouts(t)

	// maxUpdate limits concurrent updates; unavailable clusters must not let the rollout exceed
	// the limit, and the rollout completes once they recover.
	t.Run("maxUpdate-unavailable", func(t *testing.T) {
		const n, limit = 12, 3
		creds := createRolloutClusters(t, "sra", n)
		rolloutPolicy(t, "rollout-max-policy", "v1")
		registerSveltosClusters(t, rolloutNS, creds, map[string]string{rolloutLabel: "sra"}, nil)
		fastHealthChecks(t, creds)
		applyU(t, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
			"metadata": map[string]any{"name": "rollout-max"},
			"spec": map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{rolloutLabel: "sra"}},
				"syncMode": "Continuous", "maxUpdate": fmt.Sprint(limit),
				"policyRefs": []any{map[string]any{"name": "rollout-max-policy", "namespace": "default", "kind": "ConfigMap"}}}})
		eventually(t, 5*time.Minute, "v1 in all clusters", func() (bool, string) {
			c := countVersion(creds, "v1")
			return c == n, fmt.Sprintf("%d/%d", c, n)
		})

		// Two clusters become unavailable right before the profile changes (mid-rollout failure).
		down, up := creds[:2], creds[2:]
		for _, cr := range down {
			setAvailable(t, cr.Name, false)
		}
		rolloutExtraPolicy(t, "rollout-max-extra")
		if _, err := mgmtDyn.Resource(clusterProfileGVR).Patch(ctx, "rollout-max", types.MergePatchType,
			[]byte(`{"spec":{"policyRefs":[{"name":"rollout-max-policy","namespace":"default","kind":"ConfigMap"},{"name":"rollout-max-extra","namespace":"default","kind":"ConfigMap"}]}}`),
			metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		maxSeen := 0
		observe := func() (int, int) {
			u, err := updatingClusters("rollout-max")
			if err == nil && u > maxSeen {
				maxSeen = u
			}
			return u, countExtra(up)
		}
		upStart := time.Now()
		var timeline []string
		for time.Since(upStart) < 3*time.Minute {
			u, got := observe()
			line := fmt.Sprintf("%s updating=%d extra=%d/%d available connection(down)=%s/%s", time.Since(upStart).Round(time.Second), u, got, len(up),
				connectionStatus(down[0].Name), connectionStatus(down[1].Name))
			if len(timeline) == 0 || !strings.HasSuffix(timeline[len(timeline)-1], line[strings.Index(line, " "):]) {
				t.Log(line)
			}
			timeline = append(timeline, line)
			if got == len(up) {
				break
			}
			time.Sleep(2 * time.Second)
		}
		_, prov, failed, _ := summariesProvisioned(rolloutNS, "rollout-max")
		u, got := observe()
		t.Logf("before recovery: available clusters updated %d/%d, updatingClusters=%d, ClusterSummaries provisioned=%d failed=%d",
			got, len(up), u, prov, failed)
		if maxSeen > limit {
			t.Fatalf("maxUpdate %d exceeded while clusters were unavailable: %d updating", limit, maxSeen)
		}
		if hasExtra(down[0]) || hasExtra(down[1]) {
			t.Fatal("unavailable cluster reported the new add-on")
		}

		for _, cr := range down {
			setAvailable(t, cr.Name, true)
		}
		eventually(t, 6*time.Minute, "new add-on in all clusters and rollout finished after recovery", func() (bool, string) {
			u, _ := observe()
			c := countExtra(creds)
			return c == n && u == 0, fmt.Sprintf("extra %d/%d updating=%d", c, n, u)
		})
		t.Logf("rollout: max concurrent updating clusters %d (limit %d), total %s", maxSeen, limit, time.Since(upStart).Round(time.Second))
		if maxSeen > limit {
			t.Fatalf("maxUpdate %d exceeded: %d updating", limit, maxSeen)
		}
	})

	// ClusterPromotion: the canary stage tolerates one failed deployment (maxFailedClusters=1)
	// but waits for a paused cluster (waitForPausedClusters) and for a cluster that has never
	// been reachable (SveltosCluster not ready) before promoting.
	t.Run("promotion-tolerates-failure", func(t *testing.T) {
		creds := createRolloutClusters(t, "srb", 8)
		canary, prod := creds[:4], creds[4:]
		broken, paused, unavailable, healthy := canary[0], canary[1], canary[2], canary[3]
		breakDeployment(t, broken)
		rolloutPolicy(t, "rollout-promo-ok-policy", "v1")
		setAvailable(t, unavailable.Name, false)
		registerSveltosClusters(t, rolloutNS, canary, map[string]string{rolloutLabel: "srb", rolloutStage: "canary"}, nil)
		registerSveltosClusters(t, rolloutNS, prod, map[string]string{rolloutLabel: "srb", rolloutStage: "prod"}, nil)
		fastHealthChecks(t, creds)
		setPaused(t, paused.Name, true)
		eventually(t, 2*time.Minute, "registered clusters ready, never-reachable cluster not ready", func() (bool, string) {
			return sveltosClusterReady(healthy.Name) && sveltosClusterReady(paused.Name) && !sveltosClusterReady(unavailable.Name),
				fmt.Sprintf("healthy=%t paused=%t unavailable=%t", sveltosClusterReady(healthy.Name), sveltosClusterReady(paused.Name), sveltosClusterReady(unavailable.Name))
		})
		applyPromotion(t, "rollout-promo-ok", "srb", "rollout-promo-ok-policy", 1)

		eventually(t, 4*time.Minute, "canary: healthy cluster provisioned, broken cluster failed", func() (bool, string) {
			_, st, err := promotionStatus("rollout-promo-ok")
			return err == nil && cfgVersion(healthy) == "v1" && st["canary"].failed == 1, promotionLine("rollout-promo-ok")
		})
		notPromoted := func() (bool, string) {
			cur, _, err := promotionStatus("rollout-promo-ok")
			return err == nil && cur == "canary" && countVersion(prod, "v1") == 0 && cfgVersion(paused) == "", promotionLine("rollout-promo-ok")
		}
		holdFor(t, 45*time.Second, "promotion waits for the paused and the never-ready cluster", notPromoted)

		setPaused(t, paused.Name, false)
		eventually(t, 3*time.Minute, "unpaused canary cluster provisioned", func() (bool, string) {
			return cfgVersion(paused) == "v1", promotionLine("rollout-promo-ok")
		})
		holdFor(t, 45*time.Second, "promotion still waits for the never-ready cluster", func() (bool, string) {
			cur, _, err := promotionStatus("rollout-promo-ok")
			return err == nil && cur == "canary" && countVersion(prod, "v1") == 0, promotionLine("rollout-promo-ok")
		})

		setAvailable(t, unavailable.Name, true)
		eventually(t, 5*time.Minute, "promoted to prod and prod provisioned", func() (bool, string) {
			cur, st, err := promotionStatus("rollout-promo-ok")
			return err == nil && cur == "prod" && countVersion(prod, "v1") == len(prod) && st["prod"].provisioned == int64(len(prod)),
				promotionLine("rollout-promo-ok")
		})
		_, st, _ := promotionStatus("rollout-promo-ok")
		if c := st["canary"]; c.failed != 1 || len(c.failedClusters) != 1 || c.failedClusters[0] != broken.Name {
			t.Fatalf("canary stage should list exactly the broken cluster %s as failed: %s", broken.Name, c)
		}
		if cfgVersion(broken) != "" {
			t.Fatalf("broken cluster %s unexpectedly has the add-on", broken.Name)
		}
		t.Logf("final: %s", promotionLine("rollout-promo-ok"))
	})

	// ClusterPromotion: more failed clusters than maxFailedClusters stops the pipeline. One
	// cluster rejects the deployment; another one becomes unavailable after it was registered
	// (Sveltos marks it connectionStatus Down but still ready) and counts as failed too.
	t.Run("promotion-stops-on-failures", func(t *testing.T) {
		creds := createRolloutClusters(t, "src", 6)
		canary, prod := creds[:3], creds[3:]
		broken, lost, healthy := canary[0], canary[1], canary[2]
		breakDeployment(t, broken)
		rolloutPolicy(t, "rollout-promo-stop-policy", "v1")
		registerSveltosClusters(t, rolloutNS, canary, map[string]string{rolloutLabel: "src", rolloutStage: "canary"}, nil)
		registerSveltosClusters(t, rolloutNS, prod, map[string]string{rolloutLabel: "src", rolloutStage: "prod"}, nil)
		fastHealthChecks(t, creds)
		eventually(t, 2*time.Minute, "canary clusters ready", func() (bool, string) {
			return sveltosClusterReady(lost.Name) && sveltosClusterReady(healthy.Name), ""
		})
		setAvailable(t, lost.Name, false)
		applyPromotion(t, "rollout-promo-stop", "src", "rollout-promo-stop-policy", 1)

		eventually(t, 4*time.Minute, "canary: two failed clusters, healthy cluster provisioned", func() (bool, string) {
			_, st, err := promotionStatus("rollout-promo-stop")
			return err == nil && cfgVersion(healthy) == "v1" && st["canary"].failed == 2, promotionLine("rollout-promo-stop")
		})
		holdFor(t, 60*time.Second, "pipeline stopped at canary, prod untouched", func() (bool, string) {
			cur, _, err := promotionStatus("rollout-promo-stop")
			return err == nil && cur == "canary" && countVersion(prod, "v1") == 0, promotionLine("rollout-promo-stop")
		})
		_, st, _ := promotionStatus("rollout-promo-stop")
		fc := strings.Join(st["canary"].failedClusters, ",")
		if !strings.Contains(fc, broken.Name) || !strings.Contains(fc, lost.Name) {
			t.Fatalf("failedClusters should list %s and %s: %s", broken.Name, lost.Name, st["canary"])
		}
		t.Logf("lost cluster %s: connectionStatus=%s ready=%t", lost.Name, connectionStatus(lost.Name), sveltosClusterReady(lost.Name))
	})
}
