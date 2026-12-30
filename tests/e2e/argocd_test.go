// Package e2e validates KWOI with a real Argo CD installation (scripts/e2e.sh setup).
// Sync and health results are read from Argo CD's own Application status; nothing is mocked.
//
// Env: KWOI_E2E=1, KWOI_DATA_DIR (admin.json of the in-cluster KWOI via port-forward),
// KWOI_E2E_CONTEXT (management cluster kube context), KWOI_E2E_STAGE (scale stage 1..5),
// KWOI_E2E_RESULTS (directory for scale results, default docs/benchmarks/results).
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/argocd"
	"kwoi.dev/kwoi/internal/scenario"
)

var (
	ctx      = context.Background()
	appsGVR  = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	repoURL  = "git://git-server.kwoi-e2e.svc/repo"
	argoNS   = "argocd"
	kubeCtx  string
	admin    *adminclient.Client
	mgmt     *kubernetes.Clientset
	mgmtDyn  *dynamic.DynamicClient
	mgmtRest *rest.Config
)

func setup(t *testing.T) {
	t.Helper()
	if os.Getenv("KWOI_E2E") != "1" {
		t.Skip("KWOI_E2E!=1: run scripts/e2e.sh")
	}
	if admin != nil {
		return
	}
	var err error
	admin, err = adminclient.FromDataDir(os.Getenv("KWOI_DATA_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	kubeCtx = os.Getenv("KWOI_E2E_CONTEXT")
	mgmtRest, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: kubeCtx}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	mgmtRest.QPS, mgmtRest.Burst = 200, 400
	mgmt = kubernetes.NewForConfigOrDie(mgmtRest)
	mgmtDyn = dynamic.NewForConfigOrDie(mgmtRest)
}

// simClient connects to a simulated cluster through the harness's admin endpoint (the
// credentials' server URL is the in-cluster address used by Argo CD).
func simClient(t *testing.T, name string) *kubernetes.Clientset {
	cr, err := admin.Credentials(name)
	if err != nil {
		t.Fatal(err)
	}
	return kubernetes.NewForConfigOrDie(&rest.Config{Host: admin.Server + "/clusters/" + name, BearerToken: cr.Token,
		TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}, QPS: 100, Burst: 200})
}

func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", append([]string{"--context", kubeCtx}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// gitCommit runs a shell snippet in the Git server's working tree and commits the result. The
// snippet stands on its own lines, so it may end with a heredoc; any failing command fails.
func gitCommit(t *testing.T, msg, script string) {
	t.Helper()
	kubectl(t, "-n", "kwoi-e2e", "exec", "deploy/git-server", "-c", "git-daemon", "--", "sh", "-c",
		fmt.Sprintf("set -e\ncd /git/repo\n%s\ngit add -A\ngit -c user.email=e2e@kwoi.dev -c user.name=kwoi-e2e commit -q -m %q", script, msg))
}

// gitReset restores the initial repository content (makes the suite re-runnable).
func gitReset(t *testing.T) {
	kubectl(t, "-n", "kwoi-e2e", "exec", "deploy/git-server", "-c", "git-daemon", "--", "sh", "-c",
		`cd /git/repo && first=$(git rev-list --max-parents=0 HEAD) && git checkout -q "$first" -- . && git clean -qfd && (git diff --cached --quiet || git -c user.email=e2e@kwoi.dev -c user.name=kwoi-e2e commit -q -m reset)`)
}

func apply(t *testing.T, objs []argocd.Obj) {
	t.Helper()
	for _, o := range objs {
		u := &unstructured.Unstructured{Object: o}
		b, _ := json.Marshal(o)
		var res dynamic.ResourceInterface
		if u.GetKind() == "Secret" {
			res = mgmtDyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(u.GetNamespace())
		} else {
			res = mgmtDyn.Resource(appsGVR).Namespace(u.GetNamespace())
		}
		if _, err := res.Patch(ctx, u.GetName(), types.ApplyPatchType, b, metav1.PatchOptions{FieldManager: "kwoi-e2e", Force: ptr(true)}); err != nil {
			t.Fatalf("apply %s/%s: %v", u.GetKind(), u.GetName(), err)
		}
	}
}

func ptr[T any](v T) *T { return &v }

type appStatus struct{ sync, health, revision, conditions string }

func getApp(t *testing.T, name string) (appStatus, error) {
	u, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return appStatus{}, err
	}
	s := appStatus{}
	s.sync, _, _ = unstructured.NestedString(u.Object, "status", "sync", "status")
	s.health, _, _ = unstructured.NestedString(u.Object, "status", "health", "status")
	s.revision, _, _ = unstructured.NestedString(u.Object, "status", "sync", "revision")
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	var cs []string
	for _, c := range conds {
		m := c.(map[string]any)
		cs = append(cs, fmt.Sprintf("%v: %v", m["type"], m["message"]))
	}
	s.conditions = strings.Join(cs, "; ")
	return s, nil
}

func refresh(t *testing.T, name string) {
	_, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Patch(ctx, name, types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"argocd.argoproj.io/refresh":"normal"}}}`), metav1.PatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, timeout time.Duration, what string, cond func() (bool, string)) time.Duration {
	t.Helper()
	start := time.Now()
	last := ""
	for time.Since(start) < timeout {
		ok, detail := cond()
		if ok {
			t.Logf("%s after %s", what, time.Since(start).Round(time.Millisecond))
			return time.Since(start)
		}
		last = detail
		time.Sleep(time.Second)
	}
	t.Fatalf("timeout (%s) waiting for %s: %s", timeout, what, last)
	return 0
}

func synced(s appStatus) bool { return s.sync == "Synced" && s.health == "Healthy" }

func waitApp(t *testing.T, name string, timeout time.Duration, pred func(appStatus) bool, what string) {
	t.Helper()
	eventually(t, timeout, name+" "+what, func() (bool, string) {
		s, err := getApp(t, name)
		if err != nil {
			return false, err.Error()
		}
		return pred(s), fmt.Sprintf("%+v", s)
	})
}

func deployment(t *testing.T, c *kubernetes.Clientset, ns string) *appsv1.Deployment {
	d, err := c.AppsV1().Deployments(ns).Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return d
}

func available(d *appsv1.Deployment, n int32) bool {
	return d != nil && *d.Spec.Replicas == n && d.Status.AvailableReplicas == n && d.Status.UpdatedReplicas == n && d.Status.Replicas == n && d.Status.ObservedGeneration == d.Generation
}

func registerCluster(t *testing.T, name string, apps int, labels map[string]string, retry int) apiserver.Credentials {
	// Applications left by an earlier, partial run still show the old cluster's Synced+Healthy
	// status until Argo CD reconciles them against the re-created, empty cluster.
	deleteAppsNoCascade(t, "kwoi.dev/cluster="+name)
	_ = admin.DeleteCluster(name)
	if _, err := admin.CreateCluster(apiserver.ClusterSpec{Name: name, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	cr, err := admin.Credentials(name)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, []argocd.Obj{argocd.ClusterSecret(*cr, argoNS, "", labels)})
	apply(t, argocd.Applications(*cr, argocd.AppOptions{Namespace: argoNS, Repo: repoURL, Revision: "HEAD", PathTemplate: "apps/app-%d",
		Project: "default", PerCluster: apps, Automated: true, Prune: true, SelfHeal: true, RetryLimit: retry}))
	return *cr
}

// deleteAppsNoCascade removes Applications without the resources finalizer (used when the
// target cluster no longer exists).
func deleteAppsNoCascade(t *testing.T, selector string) {
	l, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range l.Items {
		_, _ = mgmtDyn.Resource(appsGVR).Namespace(argoNS).Patch(ctx, it.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
		_ = mgmtDyn.Resource(appsGVR).Namespace(argoNS).Delete(ctx, it.GetName(), metav1.DeleteOptions{})
	}
}

// TestArgoCDScenarios covers the GitOps scenarios of SPECIFICATION §17 on one cluster.
// syncedRevision returns the revision of the application's last sync operation.
func syncedRevision(t *testing.T, app string) string {
	t.Helper()
	u, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, app, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rev, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "operation", "sync", "revision")
	return rev
}

// waitNewRevision waits until a sync operation for a revision other than before succeeded and
// the Application is Synced+Healthy (the state before the new commit does not count).
func waitNewRevision(t *testing.T, app, before, what string) {
	t.Helper()
	eventually(t, 3*time.Minute, what, func() (bool, string) {
		u, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, app, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		rev, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "operation", "sync", "revision")
		phase, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "phase")
		s, _ := getApp(t, app)
		return rev != before && phase == "Succeeded" && synced(s), fmt.Sprintf("revision=%.8s phase=%s %+v", rev, phase, s)
	})
}

// waitSyncFailure waits until Argo CD runs a sync operation for a revision newer than
// before and that operation reports the simulated API failure (not yet succeeded, retried or
// failed with a 503/unavailable message). State left over from earlier operations does not
// count.
func waitSyncFailure(t *testing.T, app, before, what string) {
	t.Helper()
	var seen string
	eventually(t, 3*time.Minute, "sync failure observed by Argo CD during "+what, func() (bool, string) {
		u, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, app, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		rev, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "operation", "sync", "revision")
		phase, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "phase")
		msg, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "message")
		retries, _, _ := unstructured.NestedInt64(u.Object, "status", "operationState", "retryCount")
		seen = fmt.Sprintf("revision=%.8s (before %.8s) phase=%s retries=%d msg=%q", rev, before, phase, retries, msg)
		lower := strings.ToLower(msg)
		apiFailure := strings.Contains(lower, "unavailable") || strings.Contains(msg, "503")
		return rev != "" && rev != before && phase != "Succeeded" && (retries > 0 || apiFailure), seen
	})
	t.Logf("observed: %s", seen)
}

func TestArgoCDScenarios(t *testing.T) {
	setup(t)
	gitReset(t)
	const cl = "e2e-scn"
	registerCluster(t, cl, 5, map[string]string{"kwoi.dev/e2e": "scenarios"}, 10)
	sim := simClient(t, cl)
	apps := func(i int) string { return argocd.AppName(cl, i) }

	t.Run("registration-and-initial-sync", func(t *testing.T) {
		for i := 0; i < 5; i++ {
			waitApp(t, apps(i), 5*time.Minute, synced, "Synced+Healthy")
		}
		for i := 0; i < 5; i++ {
			if d := deployment(t, sim, fmt.Sprintf("app-%d", i)); !available(d, 3) {
				t.Fatalf("app-%d deployment not available in simulated cluster: %+v", i, d)
			}
		}
	})

	t.Run("drift-detection-and-self-heal", func(t *testing.T) {
		_, err := sim.AppsV1().Deployments("app-0").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "self-heal restores replicas", func() (bool, string) {
			d := deployment(t, sim, "app-0")
			return available(d, 3), fmt.Sprintf("%+v", d.Status)
		})
		waitApp(t, apps(0), 2*time.Minute, synced, "Synced+Healthy after self-heal")
	})

	t.Run("drift-detection-out-of-sync", func(t *testing.T) {
		_, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Patch(ctx, apps(1), types.MergePatchType,
			[]byte(`{"spec":{"syncPolicy":{"automated":{"selfHeal":false}}}}`), metav1.PatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		_, err = sim.CoreV1().ConfigMaps("app-1").Patch(ctx, "web-config", types.MergePatchType, []byte(`{"data":{"GREETING":"drifted"}}`), metav1.PatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		waitApp(t, apps(1), 3*time.Minute, func(s appStatus) bool { return s.sync == "OutOfSync" }, "OutOfSync (drift detected)")
		_, err = mgmtDyn.Resource(appsGVR).Namespace(argoNS).Patch(ctx, apps(1), types.MergePatchType,
			[]byte(`{"spec":{"syncPolicy":{"automated":{"selfHeal":true}}}}`), metav1.PatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		waitApp(t, apps(1), 3*time.Minute, synced, "Synced after re-enabling self-heal")
		cm, err := sim.CoreV1().ConfigMaps("app-1").Get(ctx, "web-config", metav1.GetOptions{})
		if err != nil || cm.Data["GREETING"] != "hello from a simulated cluster" {
			t.Fatalf("configmap not restored: %v %v", err, cm.Data)
		}
	})

	t.Run("scaling-via-git", func(t *testing.T) {
		gitCommit(t, "scale app-2 to 5", `sed -i 's/replicas: 3/replicas: 5/' apps/app-2/deployment.yaml`)
		refresh(t, apps(2))
		eventually(t, 3*time.Minute, "app-2 scaled to 5 available replicas", func() (bool, string) {
			d := deployment(t, sim, "app-2")
			return available(d, 5), fmt.Sprintf("%+v", d)
		})
		waitApp(t, apps(2), 2*time.Minute, synced, "Synced+Healthy after scaling")
	})

	t.Run("manifest-update-rollout", func(t *testing.T) {
		gitCommit(t, "update app-2 image", `sed -i 's/nginx:1.27/nginx:1.28/' apps/app-2/deployment.yaml`)
		refresh(t, apps(2))
		eventually(t, 3*time.Minute, "app-2 rolled out nginx:1.28", func() (bool, string) {
			d := deployment(t, sim, "app-2")
			if !available(d, 5) || d.Spec.Template.Spec.Containers[0].Image != "nginx:1.28" {
				return false, fmt.Sprintf("%+v", d)
			}
			pods, err := sim.CoreV1().Pods("app-2").List(ctx, metav1.ListOptions{})
			if err != nil || len(pods.Items) != 5 {
				return false, fmt.Sprint(err)
			}
			for _, p := range pods.Items {
				if p.Spec.Containers[0].Image != "nginx:1.28" {
					return false, "old pod " + p.Name
				}
			}
			return true, ""
		})
		waitApp(t, apps(2), 2*time.Minute, synced, "Synced+Healthy after rollout")
	})

	t.Run("pruning", func(t *testing.T) {
		gitCommit(t, "remove app-3 configmap", `git rm -q apps/app-3/configmap.yaml`)
		refresh(t, apps(3))
		eventually(t, 3*time.Minute, "app-3 configmap pruned", func() (bool, string) {
			_, err := sim.CoreV1().ConfigMaps("app-3").Get(ctx, "web-config", metav1.GetOptions{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
		waitApp(t, apps(3), 2*time.Minute, func(s appStatus) bool { return s.sync == "Synced" }, "Synced after prune")
	})

	t.Run("application-deletion", func(t *testing.T) {
		if err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Delete(ctx, apps(4), metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "app-4 resources deleted from simulated cluster", func() (bool, string) {
			_, e1 := sim.AppsV1().Deployments("app-4").Get(ctx, "web", metav1.GetOptions{})
			_, e2 := sim.CoreV1().Services("app-4").Get(ctx, "web", metav1.GetOptions{})
			_, e3 := sim.CoreV1().ConfigMaps("app-4").Get(ctx, "web-config", metav1.GetOptions{})
			return apierrors.IsNotFound(e1) && apierrors.IsNotFound(e2) && apierrors.IsNotFound(e3), fmt.Sprint(e1, e2, e3)
		})
		eventually(t, 2*time.Minute, "Application removed", func() (bool, string) {
			_, err := getApp(t, apps(4))
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})

	t.Run("custom-resources", func(t *testing.T) {
		// An Application shipping a CRD and an instance of it; Argo CD must create the CRD,
		// discover the new API in the simulated cluster and sync the custom resource.
		cr, err := admin.Credentials(cl)
		if err != nil {
			t.Fatal(err)
		}
		app := argocd.Applications(*cr, argocd.AppOptions{Namespace: argoNS, Repo: repoURL, Revision: "HEAD", PathTemplate: "apps/crd-app",
			Project: "default", PerCluster: 1, Automated: true, Prune: true, SelfHeal: true, RetryLimit: 5})[0]
		app["metadata"].(argocd.Obj)["name"] = cl + "-crd-app"
		app["spec"].(argocd.Obj)["destination"].(argocd.Obj)["namespace"] = "crd-app"
		apply(t, []argocd.Obj{app})
		waitApp(t, cl+"-crd-app", 3*time.Minute, synced, "Synced+Healthy (CRD + custom resource)")
		dyn := dynamic.NewForConfigOrDie(&rest.Config{Host: admin.Server + "/clusters/" + cl, BearerToken: cr.Token, TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}})
		w, err := dyn.Resource(schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}).Namespace("crd-app").Get(ctx, "demo", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("custom resource not in simulated cluster: %v", err)
		}
		// Drift on the custom resource is self-healed.
		_, err = dyn.Resource(schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}).Namespace("crd-app").Patch(ctx, "demo",
			types.MergePatchType, []byte(`{"spec":{"size":1}}`), metav1.PatchOptions{})
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "custom resource drift self-healed", func() (bool, string) {
			u, err := dyn.Resource(schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}).Namespace("crd-app").Get(ctx, "demo", metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			size, _, _ := unstructured.NestedInt64(u.Object, "spec", "size")
			return size == 3, fmt.Sprint(size)
		})
		_ = w
	})

	t.Run("api-failure-and-recovery", func(t *testing.T) {
		// Simulated outage: the cluster API answers 503 and open watches are dropped. A change
		// pushed meanwhile cannot be applied; after recovery Argo CD's retry must apply it.
		f := false
		if _, err := admin.UpdateCluster(cl, apiserver.ClusterSpec{Available: &f}); err != nil {
			t.Fatal(err)
		}
		before := syncedRevision(t, apps(0))
		gitCommit(t, "scale app-0 to 4 during outage", `sed -i 's/replicas: 3/replicas: 4/' apps/app-0/deployment.yaml`)
		refresh(t, apps(0))
		waitSyncFailure(t, apps(0), before, "outage")
		tr := true
		if _, err := admin.UpdateCluster(cl, apiserver.ClusterSpec{Available: &tr}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Minute, "change applied after recovery", func() (bool, string) {
			d := deployment(t, sim, "app-0")
			return available(d, 4), fmt.Sprintf("%+v", d)
		})
		waitApp(t, apps(0), 3*time.Minute, func(s appStatus) bool { return synced(s) && s.conditions == "" }, "Synced+Healthy after recovery")
	})

	t.Run("http-503-scenario-and-recovery", func(t *testing.T) {
		// Task 16: a scenario (as "kwoi simulate failure --type http-503") makes every request
		// fail with 503; Argo CD cannot apply a change, and applies it after the scenario ends.
		sc, err := admin.StartScenario(scenario.Spec{Type: scenario.HTTP503, Names: []string{cl}, Seed: 1})
		if err != nil {
			t.Fatal(err)
		}
		before := syncedRevision(t, apps(0))
		gitCommit(t, "scale app-0 to 5 during 503 scenario", `sed -i 's/replicas: 4/replicas: 5/' apps/app-0/deployment.yaml`)
		refresh(t, apps(0))
		waitSyncFailure(t, apps(0), before, "503 scenario")
		if err := admin.StopScenario(sc.ID); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Minute, "change applied after the scenario", func() (bool, string) {
			d := deployment(t, sim, "app-0")
			return available(d, 5), fmt.Sprintf("%+v", d)
		})
		waitApp(t, apps(0), 3*time.Minute, func(s appStatus) bool { return synced(s) && s.conditions == "" }, "Synced+Healthy after the scenario")
	})

	t.Run("workload-failures", func(t *testing.T) {
		// Task 17. (1) A rollout to an image whose pull fails: Argo CD reports the Application
		// Progressing, then Degraded once the Deployment exceeds its progress deadline.
		sc, err := admin.StartScenario(scenario.Spec{Type: scenario.ImagePullFailure, Names: []string{cl}, Images: []string{"nginx:1.99"}})
		if err != nil {
			t.Fatal(err)
		}
		gitCommit(t, "app-1: unpullable image, 10s progress deadline",
			`sed -i -e 's/nginx:1.27/nginx:1.99/' -e 's/^  replicas: 3$/  replicas: 3\n  progressDeadlineSeconds: 10/' apps/app-1/deployment.yaml`)
		refresh(t, apps(1))
		waitApp(t, apps(1), 3*time.Minute, func(s appStatus) bool { return s.sync == "Synced" && s.health == "Degraded" }, "Synced+Degraded (ProgressDeadlineExceeded)")
		if err := admin.StopScenario(sc.ID); err != nil {
			t.Fatal(err)
		}
		gitCommit(t, "app-1: pullable image", `sed -i 's/nginx:1.99/nginx:1.27/' apps/app-1/deployment.yaml`)
		refresh(t, apps(1))
		waitApp(t, apps(1), 3*time.Minute, synced, "Synced+Healthy after fixing the image")

		// (2) All nodes lose their kubelet (full disruption: pods NotReady, no evictions): the
		// Deployments lose availability and Argo CD reports Progressing; recovery -> Healthy.
		sc, err = admin.StartScenario(scenario.Spec{Type: scenario.NodeNotReady, Names: []string{cl}, Nodes: 100})
		if err != nil {
			t.Fatal(err)
		}
		waitApp(t, apps(2), 3*time.Minute, func(s appStatus) bool { return s.health == "Progressing" || s.health == "Degraded" },
			"Progressing/Degraded while all nodes are NotReady")
		if d := deployment(t, sim, "app-2"); d.Status.AvailableReplicas != 0 {
			t.Fatalf("pods on unreachable nodes must not be available: %+v", d.Status)
		}
		if err := admin.StopScenario(sc.ID); err != nil {
			t.Fatal(err)
		}
		waitApp(t, apps(2), 3*time.Minute, synced, "Synced+Healthy after node recovery")
	})

	t.Run("jobs", func(t *testing.T) {
		// Task 25. (1) A PreSync hook Job and a plain Job: Argo CD waits for the hook to
		// complete, syncs, and reports the completed Job Healthy.
		gitCommit(t, "app-3: PreSync hook and a Job", `cat > apps/app-3/jobs.yaml <<'EOF'
apiVersion: batch/v1
kind: Job
metadata:
  name: migrate
  annotations:
    argocd.argoproj.io/hook: PreSync
    argocd.argoproj.io/hook-delete-policy: BeforeHookCreation
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      containers:
      - name: migrate
        image: busybox:1.36
---
apiVersion: batch/v1
kind: Job
metadata:
  name: report
spec:
  completions: 2
  template:
    spec:
      restartPolicy: Never
      containers:
      - name: report
        image: busybox:1.36
EOF`)
		before := syncedRevision(t, apps(3))
		refresh(t, apps(3))
		waitNewRevision(t, apps(3), before, "Synced+Healthy with a completed hook and Job")
		j, err := sim.BatchV1().Jobs("app-3").Get(ctx, "report", metav1.GetOptions{})
		if err != nil || j.Status.Succeeded != 2 {
			t.Fatalf("report job: %v %+v", err, j)
		}
		if h, err := sim.BatchV1().Jobs("app-3").Get(ctx, "migrate", metav1.GetOptions{}); err != nil || h.Status.Succeeded != 1 {
			t.Fatalf("hook job: %v %+v", err, h)
		}

		// (2) Container starts fail (pod-failure scenario): the hook exceeds its backoff limit
		// and Argo CD reports the sync operation as failed.
		sc, err := admin.StartScenario(scenario.Spec{Type: scenario.PodFailure, Names: []string{cl}})
		if err != nil {
			t.Fatal(err)
		}
		before = syncedRevision(t, apps(3))
		gitCommit(t, "app-3: report v2", `sed -i 's/name: report$/name: report-v2/' apps/app-3/jobs.yaml`)
		refresh(t, apps(3))
		var seen string
		eventually(t, 3*time.Minute, "sync failed because the PreSync hook failed", func() (bool, string) {
			u, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, apps(3), metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			rev, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "operation", "sync", "revision")
			phase, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "phase")
			msg, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "message")
			retries, _, _ := unstructured.NestedInt64(u.Object, "status", "operationState", "retryCount")
			seen = fmt.Sprintf("revision=%.8s (before %.8s) phase=%s retries=%d msg=%q", rev, before, phase, retries, msg)
			// The app retries (limit 10): the first failed attempt is enough evidence.
			return rev != before && phase != "Succeeded" && (retries > 0 || phase == "Failed") &&
				strings.Contains(msg, "completed unsuccessfully"), seen
		})
		t.Logf("observed: %s", seen)
		if _, err := sim.BatchV1().Jobs("app-3").Get(ctx, "report-v2", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("report-v2 must not be applied while the PreSync hook fails: %v", err)
		}
		if err := admin.StopScenario(sc.ID); err != nil {
			t.Fatal(err)
		}

		// (3) A Job that never starts (unpullable image) exceeds activeDeadlineSeconds: the
		// Job fails with DeadlineExceeded and Argo CD reports the Application Degraded.
		gitCommit(t, "app-3: job with deadline and unpullable image", `cat >> apps/app-3/jobs.yaml <<'EOF'
---
apiVersion: batch/v1
kind: Job
metadata:
  name: stuck
spec:
  activeDeadlineSeconds: 5
  template:
    spec:
      restartPolicy: Never
      containers:
      - name: stuck
        image: registry.kwoi.invalid/missing:1
EOF`)
		refresh(t, apps(3))
		waitApp(t, apps(3), 3*time.Minute, func(s appStatus) bool { return s.health == "Degraded" }, "Degraded (Job DeadlineExceeded)")
		before = syncedRevision(t, apps(3))
		gitCommit(t, "app-3: remove jobs", `rm apps/app-3/jobs.yaml`)
		refresh(t, apps(3))
		waitNewRevision(t, apps(3), before, "Synced+Healthy after removing the Jobs")
	})

	t.Run("daemonsets", func(t *testing.T) {
		// Task 26. A DaemonSet runs one pod per node; Argo CD reports it Healthy after the
		// rollout and again after a template update (RollingUpdate).
		ds := func(image string) string {
			return fmt.Sprintf(`cat > apps/app-2/daemonset.yaml <<'EOF'
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: node-agent
spec:
  selector:
    matchLabels: {app: node-agent}
  template:
    metadata:
      labels: {app: node-agent}
    spec:
      containers:
      - name: agent
        image: %s
EOF`, image)
		}
		before := syncedRevision(t, apps(2))
		gitCommit(t, "app-2: node agent DaemonSet", ds("busybox:1.36"))
		refresh(t, apps(2))
		waitNewRevision(t, apps(2), before, "Synced+Healthy with a DaemonSet")
		nodes, err := sim.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		d, err := sim.AppsV1().DaemonSets("app-2").Get(ctx, "node-agent", metav1.GetOptions{})
		if err != nil || int(d.Status.NumberAvailable) != len(nodes.Items) || d.Status.DesiredNumberScheduled != d.Status.NumberAvailable {
			t.Fatalf("daemonset: %v %+v (%d nodes)", err, d.Status, len(nodes.Items))
		}
		before = syncedRevision(t, apps(2))
		gitCommit(t, "app-2: node agent v2", ds("busybox:1.37"))
		refresh(t, apps(2))
		waitNewRevision(t, apps(2), before, "Synced+Healthy after the DaemonSet rollout")
		eventually(t, time.Minute, "all daemon pods updated", func() (bool, string) {
			d, err := sim.AppsV1().DaemonSets("app-2").Get(ctx, "node-agent", metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			s := d.Status
			return s.ObservedGeneration == d.Generation && s.UpdatedNumberScheduled == s.DesiredNumberScheduled && s.NumberAvailable == s.DesiredNumberScheduled, fmt.Sprintf("%+v", s)
		})
		before = syncedRevision(t, apps(2))
		gitCommit(t, "app-2: remove DaemonSet", `rm apps/app-2/daemonset.yaml`)
		refresh(t, apps(2))
		waitNewRevision(t, apps(2), before, "Synced+Healthy after removing the DaemonSet")
	})

	t.Run("statefulsets", func(t *testing.T) {
		// Task 27. A StatefulSet with a volumeClaimTemplate: Argo CD reports it Healthy after
		// the ordered rollout and again after a template update (RollingUpdate, reverse order).
		sts := func(image string) string {
			return fmt.Sprintf(`cat > apps/app-2/statefulset.yaml <<'EOF'
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: db
spec:
  serviceName: db
  replicas: 3
  selector:
    matchLabels: {app: db}
  template:
    metadata:
      labels: {app: db}
    spec:
      containers:
      - name: db
        image: %s
  volumeClaimTemplates:
  - metadata: {name: data}
    spec:
      accessModes: [ReadWriteOnce]
      resources: {requests: {storage: 1Gi}}
EOF`, image)
		}
		before := syncedRevision(t, apps(2))
		gitCommit(t, "app-2: db StatefulSet", sts("postgres:16"))
		refresh(t, apps(2))
		waitNewRevision(t, apps(2), before, "Synced+Healthy with a StatefulSet")
		s, err := sim.AppsV1().StatefulSets("app-2").Get(ctx, "db", metav1.GetOptions{})
		if err != nil || s.Status.ReadyReplicas != 3 || s.Status.CurrentRevision != s.Status.UpdateRevision {
			t.Fatalf("statefulset: %v %+v", err, s.Status)
		}
		pvc, err := sim.CoreV1().PersistentVolumeClaims("app-2").Get(ctx, "data-db-2", metav1.GetOptions{})
		if err != nil || pvc.Status.Phase != "Bound" {
			t.Fatalf("claim: %v %+v", err, pvc.Status)
		}
		before = syncedRevision(t, apps(2))
		gitCommit(t, "app-2: db v17", sts("postgres:17"))
		refresh(t, apps(2))
		waitNewRevision(t, apps(2), before, "Synced+Healthy after the StatefulSet rollout")
		s, err = sim.AppsV1().StatefulSets("app-2").Get(ctx, "db", metav1.GetOptions{})
		if err != nil || s.Status.UpdatedReplicas != 3 || s.Status.CurrentRevision != s.Status.UpdateRevision {
			t.Fatalf("statefulset after update: %v %+v", err, s.Status)
		}
		before = syncedRevision(t, apps(2))
		gitCommit(t, "app-2: remove StatefulSet", `rm apps/app-2/statefulset.yaml`)
		refresh(t, apps(2))
		waitNewRevision(t, apps(2), before, "Synced+Healthy after removing the StatefulSet")
	})

	t.Run("hostname-routing", func(t *testing.T) {
		// Task 21. A cluster registered with its hostname-routed endpoint
		// (https://<cluster>.kwoi.test:6443, CoreDNS rewrite in the management cluster) syncs
		// like one registered with the path endpoint.
		const name = "e2e-host"
		deleteAppsNoCascade(t, "kwoi.dev/cluster="+name) // leftovers of an aborted run
		_ = admin.DeleteCluster(name)
		if _, err := admin.CreateCluster(apiserver.ClusterSpec{Name: name}); err != nil {
			t.Fatal(err)
		}
		cr, err := admin.Credentials(name)
		if err != nil {
			t.Fatal(err)
		}
		hostCr, err := cr.ForRouting(apiserver.RoutingHost)
		if err != nil {
			t.Fatal(err)
		}
		if hostCr.Server != "https://"+name+".kwoi.test:6443" {
			t.Fatalf("host server %s", hostCr.Server)
		}
		labels := map[string]string{"kwoi.dev/e2e": "host-routing"}
		app := argocd.AppName(name, 0)
		t.Cleanup(func() {
			_ = mgmtDyn.Resource(appsGVR).Namespace(argoNS).Delete(ctx, app, metav1.DeleteOptions{})
			eventually(t, 3*time.Minute, "application deleted", func() (bool, string) {
				_, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, app, metav1.GetOptions{})
				return apierrors.IsNotFound(err), fmt.Sprint(err)
			})
			_ = mgmt.CoreV1().Secrets(argoNS).Delete(ctx, "kwoi-"+name, metav1.DeleteOptions{})
			_ = admin.DeleteCluster(name)
		})
		apply(t, []argocd.Obj{argocd.ClusterSecret(hostCr, argoNS, "", labels)})
		apply(t, argocd.Applications(hostCr, argocd.AppOptions{Namespace: argoNS, Repo: repoURL, Revision: "HEAD", PathTemplate: "apps/app-%d",
			Project: "default", PerCluster: 1, Automated: true, Prune: true, SelfHeal: true, RetryLimit: 5}))
		waitApp(t, app, 5*time.Minute, synced, "Synced+Healthy through hostname routing")
		sc := simClient(t, name)
		eventually(t, 2*time.Minute, "deployment available in the host-routed cluster", func() (bool, string) {
			d, err := sc.AppsV1().Deployments("app-0").Get(ctx, "web", metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			return d.Spec.Replicas != nil && *d.Spec.Replicas > 0 && available(d, *d.Spec.Replicas), fmt.Sprintf("%+v", d.Status)
		})
		u, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).Get(ctx, app, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if dest, _, _ := unstructured.NestedString(u.Object, "spec", "destination", "server"); dest != hostCr.Server {
			t.Fatalf("destination %s", dest)
		}
	})

	t.Run("mixed-fleet", func(t *testing.T) {
		// ADR 0022: one Argo CD manages a real cluster (the kind management cluster itself,
		// in-cluster destination) and a simulated cluster from the same git path; both converge
		// to the same state, down to the ReplicaSet's pod-template-hash.
		const name, realNS = "e2e-mixed", "e2e-mixed-real"
		realApp := "e2e-mixed-real-app-0"
		deleteAppsNoCascade(t, "kwoi.dev/e2e=mixed-fleet") // leftovers of an aborted run
		_ = admin.DeleteCluster(name)
		if _, err := admin.CreateCluster(apiserver.ClusterSpec{Name: name}); err != nil {
			t.Fatal(err)
		}
		cr, err := admin.Credentials(name)
		if err != nil {
			t.Fatal(err)
		}
		labels := map[string]string{"kwoi.dev/e2e": "mixed-fleet"}
		opts := argocd.AppOptions{Namespace: argoNS, Repo: repoURL, Revision: "HEAD", PathTemplate: "apps/app-0",
			Project: "default", PerCluster: 1, Automated: true, Prune: true, SelfHeal: true, RetryLimit: 5}
		simApps := argocd.Applications(*cr, opts)
		realApps := argocd.Applications(apiserver.Credentials{Name: "e2e-mixed-real", Server: "https://kubernetes.default.svc"}, opts)
		for _, o := range append(simApps, realApps...) {
			o["metadata"].(argocd.Obj)["labels"].(argocd.Obj)["kwoi.dev/e2e"] = "mixed-fleet"
		}
		realApps[0]["spec"].(argocd.Obj)["destination"].(argocd.Obj)["namespace"] = realNS
		simApp := argocd.AppName(name, 0)
		t.Cleanup(func() {
			for _, app := range []string{simApp, realApp} { // the resources finalizer prunes both
				_ = mgmtDyn.Resource(appsGVR).Namespace(argoNS).Delete(ctx, app, metav1.DeleteOptions{})
			}
			eventually(t, 3*time.Minute, "applications deleted", func() (bool, string) {
				l, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).List(ctx, metav1.ListOptions{LabelSelector: "kwoi.dev/e2e=mixed-fleet"})
				return err == nil && len(l.Items) == 0, fmt.Sprint(err)
			})
			_ = mgmt.CoreV1().Namespaces().Delete(ctx, realNS, metav1.DeleteOptions{})
			_ = mgmt.CoreV1().Secrets(argoNS).Delete(ctx, "kwoi-"+name, metav1.DeleteOptions{})
			_ = admin.DeleteCluster(name)
		})
		apply(t, []argocd.Obj{argocd.ClusterSecret(*cr, argoNS, "", labels)})
		apply(t, append(simApps, realApps...))
		waitApp(t, simApp, 5*time.Minute, synced, "simulated cluster Synced+Healthy")
		waitApp(t, realApp, 5*time.Minute, synced, "real cluster Synced+Healthy")
		if a, b := syncedRevision(t, simApp), syncedRevision(t, realApp); a != b {
			t.Fatalf("synced revisions differ: simulated %s, real %s", a, b)
		}
		sc := simClient(t, name)
		var simD, realD *appsv1.Deployment
		eventually(t, 3*time.Minute, "deployments available in both clusters", func() (bool, string) {
			simD, realD = deployment(t, sc, "app-0"), deployment(t, mgmt, realNS)
			ok := simD != nil && realD != nil && *simD.Spec.Replicas == *realD.Spec.Replicas &&
				available(simD, *simD.Spec.Replicas) && available(realD, *realD.Spec.Replicas)
			return ok, fmt.Sprintf("simulated %+v, real %+v", simD, realD)
		})
		hashes := func(c *kubernetes.Clientset, ns string) string {
			l, err := c.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=web"})
			if err != nil {
				t.Fatal(err)
			}
			var hs []string
			for _, rs := range l.Items {
				if rs.Spec.Replicas != nil && *rs.Spec.Replicas > 0 {
					hs = append(hs, rs.Labels["pod-template-hash"])
				}
			}
			return strings.Join(hs, ",")
		}
		if a, b := hashes(sc, "app-0"), hashes(mgmt, realNS); a == "" || a != b {
			t.Fatalf("pod-template-hash differs: simulated %q, real %q", a, b)
		}
	})

	t.Run("cluster-deletion", func(t *testing.T) {
		// A deleted cluster answers 404 for every path; Argo CD must stop reporting the
		// Application as Synced+Healthy (observed: OutOfSync/Missing).
		if err := admin.DeleteCluster(cl); err != nil {
			t.Fatal(err)
		}
		refresh(t, apps(0))
		waitApp(t, apps(0), 3*time.Minute, func(s appStatus) bool { return !synced(s) }, "no longer Synced+Healthy after cluster deletion")
		s, _ := getApp(t, apps(0))
		t.Logf("after cluster deletion: %+v", s)
		deleteAppsNoCascade(t, "kwoi.dev/cluster="+cl)
		_ = mgmt.CoreV1().Secrets(argoNS).Delete(ctx, "kwoi-"+cl, metav1.DeleteOptions{})
	})
	gitReset(t)
}

// StageResult is written to docs/benchmarks/results for each scale stage.
type StageResult struct {
	Stage              int                `json:"stage"`
	Clusters           int                `json:"clusters"`
	Applications       int                `json:"applications"`
	ArgoCDVersion      string             `json:"argocdVersion"`
	Started            time.Time          `json:"started"`
	RegisterSeconds    float64            `json:"registerSeconds"`
	AllSyncedSeconds   float64            `json:"allSyncedSeconds"`
	AllHealthySeconds  float64            `json:"allHealthySeconds"`
	Synced             int                `json:"synced"`
	Healthy            int                `json:"healthy"`
	Failed             int                `json:"failed"`
	SimulatorStats     *apiserver.Stats   `json:"simulatorStats"`
	ContainerUsage     map[string]Usage   `json:"containerUsage"`
	SimulatorRequests  map[string]float64 `json:"simulatorRequests"`
	Success            bool               `json:"success"`
	Notes              string             `json:"notes,omitempty"`
	ReconcileSamplesMs []float64          `json:"-"`
}

// Usage is a container's CPU (cores) and memory working set from the kubelet summary API.
type Usage struct {
	CPUCores      float64 `json:"cpuCores"`
	WorkingSetMiB float64 `json:"workingSetMiB"`
}

func containerUsage(t *testing.T) map[string]Usage {
	nodes, err := mgmt.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil || len(nodes.Items) == 0 {
		return nil
	}
	raw, err := mgmt.CoreV1().RESTClient().Get().AbsPath("/api/v1/nodes/" + nodes.Items[0].Name + "/proxy/stats/summary").DoRaw(ctx)
	if err != nil {
		t.Logf("kubelet summary: %v", err)
		return nil
	}
	var sum struct {
		Pods []struct {
			PodRef     struct{ Name, Namespace string } `json:"podRef"`
			Containers []struct {
				Name string `json:"name"`
				CPU  struct {
					UsageNanoCores float64 `json:"usageNanoCores"`
				} `json:"cpu"`
				Memory struct {
					WorkingSetBytes float64 `json:"workingSetBytes"`
				} `json:"memory"`
			} `json:"containers"`
		} `json:"pods"`
	}
	_ = json.Unmarshal(raw, &sum)
	out := map[string]Usage{}
	for _, p := range sum.Pods {
		switch ns := p.PodRef.Namespace; {
		case ns == "argocd", ns == "kwoi-system", ns == "projectsveltos", ns == "flux-system",
			ns == "kwoi-pull", // Sveltos pull-mode appliers
			ns == "kratix-platform-system", ns == "crossplane-system", ns == "karmada-system",
			ns == "open-cluster-management", ns == "open-cluster-management-hub",
			ns == "headlamp-e2e", strings.HasPrefix(ns, "klusterlet-"): // OCM hosted-mode agents, one namespace per cluster
		default:
			continue
		}
		for _, c := range p.Containers {
			out[p.PodRef.Namespace+"/"+p.PodRef.Name+"/"+c.Name] = Usage{CPUCores: c.CPU.UsageNanoCores / 1e9, WorkingSetMiB: c.Memory.WorkingSetBytes / (1 << 20)}
		}
	}
	return out
}

func simulatorRequests() map[string]float64 {
	out := map[string]float64{}
	resp, err := admin.RawMetrics()
	if err != nil {
		return out
	}
	for _, l := range strings.Split(resp, "\n") {
		if strings.HasPrefix(l, "kwoi_api_requests_total{") || strings.HasPrefix(l, "kwoi_watch_connections ") || strings.HasPrefix(l, "kwoi_watch_events_total ") {
			k, v, _ := strings.Cut(l, " ")
			out[k], _ = strconv.ParseFloat(v, 64)
		}
	}
	return out
}

var stages = map[int][2]int{1: {1, 1}, 2: {10, 50}, 3: {100, 500}, 4: {1000, 5000}, 5: {15000, 75000}}

// TestArgoCDScale runs integration stage KWOI_E2E_STAGE (default 1): N clusters registered in
// Argo CD with 5 Applications each (stage 1: one Application), waits until Argo CD reports all
// Applications Synced and Healthy, and records timings and resource usage.
func TestArgoCDScale(tt *testing.T) {
	setup(tt)
	stage := 1
	if s := os.Getenv("KWOI_E2E_STAGE"); s != "" {
		stage, _ = strconv.Atoi(s)
	}
	sc, ok := stages[stage]
	if !ok {
		tt.Fatalf("unknown stage %d", stage)
	}
	gitReset(tt)
	clusters, apps := sc[0], sc[1]
	perCluster := apps / clusters
	prefix := fmt.Sprintf("stage%d", stage)
	res := &StageResult{Stage: stage, Clusters: clusters, Applications: apps, Started: time.Now().UTC(), ArgoCDVersion: os.Getenv("ARGOCD_VERSION")}
	timeout := time.Duration(10+apps/50) * time.Minute

	// Clean previous runs of this stage.
	deleteAppsNoCascade(tt, "kwoi.dev/stage="+prefix)
	_ = mgmt.CoreV1().Secrets(argoNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "kwoi.dev/stage=" + prefix})
	_, _ = admin.DeleteClusters(false, prefix+"-")

	start := time.Now()
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: prefix, Count: clusters, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		tt.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix + "-")
	if err != nil || len(creds) != clusters {
		tt.Fatalf("credentials: %v %d", err, len(creds))
	}
	labels := map[string]string{"kwoi.dev/stage": prefix}
	var objs []argocd.Obj
	for _, cr := range creds {
		objs = append(objs, argocd.ClusterSecret(cr, argoNS, "", labels))
	}
	applyParallel(tt, objs)
	objs = objs[:0]
	for _, cr := range creds {
		for _, a := range argocd.Applications(cr, argocd.AppOptions{Namespace: argoNS, Repo: repoURL, Revision: "HEAD", PathTemplate: "apps/app-%d",
			Project: "default", PerCluster: perCluster, Automated: true, Prune: true, SelfHeal: true}) {
			a["metadata"].(argocd.Obj)["labels"].(argocd.Obj)["kwoi.dev/stage"] = prefix
			objs = append(objs, a)
		}
	}
	applyParallel(tt, objs)
	res.RegisterSeconds = time.Since(start).Seconds()
	tt.Logf("registered %d clusters and %d applications in %.1fs", clusters, len(objs), res.RegisterSeconds)

	var syncedAt, healthyAt time.Duration
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		l, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).List(ctx, metav1.ListOptions{LabelSelector: "kwoi.dev/stage=" + prefix})
		if err != nil {
			tt.Logf("list applications: %v", err)
			time.Sleep(5 * time.Second)
			continue
		}
		res.Synced, res.Healthy, res.Failed = 0, 0, 0
		for _, it := range l.Items {
			s, _, _ := unstructured.NestedString(it.Object, "status", "sync", "status")
			h, _, _ := unstructured.NestedString(it.Object, "status", "health", "status")
			p, _, _ := unstructured.NestedString(it.Object, "status", "operationState", "phase")
			if s == "Synced" {
				res.Synced++
			}
			if h == "Healthy" {
				res.Healthy++
			}
			if p == "Failed" || p == "Error" || h == "Degraded" {
				res.Failed++
			}
		}
		el := time.Since(start)
		if syncedAt == 0 && res.Synced == apps {
			syncedAt = el
		}
		if healthyAt == 0 && res.Healthy == apps {
			healthyAt = el
		}
		tt.Logf("%s: synced=%d healthy=%d failed=%d / %d", el.Round(time.Second), res.Synced, res.Healthy, res.Failed, apps)
		if syncedAt > 0 && healthyAt > 0 {
			break
		}
		time.Sleep(10 * time.Second)
	}
	res.AllSyncedSeconds, res.AllHealthySeconds = syncedAt.Seconds(), healthyAt.Seconds()
	res.SimulatorStats, _ = admin.Stats(true)
	res.ContainerUsage = containerUsage(tt)
	res.SimulatorRequests = simulatorRequests()
	res.Success = syncedAt > 0 && healthyAt > 0
	writeStage(tt, res)
	if !res.Success {
		tt.Fatalf("stage %d: only %d/%d Synced, %d/%d Healthy within %s", stage, res.Synced, apps, res.Healthy, apps, timeout)
	}
}

func applyParallel(t *testing.T, objs []argocd.Obj) {
	var wg sync.WaitGroup
	ch := make(chan argocd.Obj)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range ch {
				apply(t, []argocd.Obj{o})
			}
		}()
	}
	for _, o := range objs {
		ch <- o
	}
	close(ch)
	wg.Wait()
}

func writeStage(t *testing.T, res *StageResult) {
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "benchmarks", "results")
	}
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.MarshalIndent(res, "", "  ")
	p := filepath.Join(dir, fmt.Sprintf("%s-argocd-stage%d.json", res.Started.Format("20060102T150405Z"), res.Stage))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Logf("write result: %v", err)
	}
	t.Logf("result written to %s:\n%s", p, b)
}

func nsObj(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
}
