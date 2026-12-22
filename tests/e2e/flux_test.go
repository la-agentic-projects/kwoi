package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Task 19: real Flux CD in the management cluster manages simulated clusters remotely
// (Kustomization / HelmRelease spec.kubeConfig.secretRef). Readiness and health come from Flux
// status conditions; workload state is read from the simulated clusters.

const (
	fluxNS       = "flux-system"
	fluxRepo     = "kwoi-repo"
	fluxRepoURL  = "http://git-server.kwoi-e2e.svc:8080/cgi-bin/git/repo"
	fluxLabel    = "kwoi.dev/flux-e2e"
	fluxReqAnnot = "reconcile.fluxcd.io/requestedAt"
)

var (
	gitRepositoryGVR = schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}
	kustomizationGVR = schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	helmReleaseGVR   = schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
)

func fluxInstalled(t *testing.T) {
	if _, err := mgmtDyn.Resource(kustomizationGVR).Namespace(fluxNS).List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
		t.Skipf("Flux not installed (scripts/e2e-argocd.sh flux): %v", err)
	}
}

func applyGitRepository(t *testing.T) {
	applyU(t, gitRepositoryGVR, map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "GitRepository",
		"metadata": map[string]any{"name": fluxRepo, "namespace": fluxNS},
		"spec":     map[string]any{"interval": "1m", "url": fluxRepoURL, "ref": map[string]any{"branch": "main"}}})
}

// fluxKubeconfigSecret stores the simulated cluster's kubeconfig for Flux (key "value").
func fluxKubeconfigSecret(t *testing.T, cr apiserver.Credentials, labels map[string]any) string {
	name := cr.Name + "-kubeconfig"
	applyU(t, secretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]any{"name": name, "namespace": fluxNS, "labels": labels},
		"stringData": map[string]any{"value": string(kubeconfigFor(cr))}})
	return name
}

type fluxKsOpts struct {
	path, secret string
	dependsOn    []string
	labels       map[string]any
	timeout      string
}

func applyKustomization(t *testing.T, name string, o fluxKsOpts) {
	spec := map[string]any{"interval": "10m", "path": o.path, "prune": true, "wait": true, "timeout": o.timeout,
		"retryInterval": "15s",
		"sourceRef":     map[string]any{"kind": "GitRepository", "name": fluxRepo},
		"kubeConfig":    map[string]any{"secretRef": map[string]any{"name": o.secret}}}
	if o.timeout == "" {
		spec["timeout"] = "2m"
	}
	if len(o.dependsOn) > 0 {
		var deps []any
		for _, d := range o.dependsOn {
			deps = append(deps, map[string]any{"name": d})
		}
		spec["dependsOn"] = deps
	}
	applyU(t, kustomizationGVR, map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"name": name, "namespace": fluxNS, "labels": o.labels}, "spec": spec})
}

// fluxReady returns the Ready condition (status, reason, message) of a Flux object.
func fluxReady(gvr schema.GroupVersionResource, name string) (status, reason, msg string) {
	u, err := mgmtDyn.Resource(gvr).Namespace(fluxNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", "", err.Error()
	}
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m := c.(map[string]any)
		if m["type"] == "Ready" {
			status, _ = m["status"].(string)
			reason, _ = m["reason"].(string)
			msg, _ = m["message"].(string)
		}
	}
	return status, reason, msg
}

func requestReconcile(t *testing.T, gvr schema.GroupVersionResource, name string) {
	t.Helper()
	p := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, fluxReqAnnot, time.Now().Format(time.RFC3339Nano))
	if _, err := mgmtDyn.Resource(gvr).Namespace(fluxNS).Patch(ctx, name, types.MergePatchType, []byte(p), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

func waitFluxReady(t *testing.T, gvr schema.GroupVersionResource, name, want string, timeout time.Duration) string {
	t.Helper()
	var last string
	eventually(t, timeout, fmt.Sprintf("%s %s Ready=%s", gvr.Resource, name, want), func() (bool, string) {
		s, r, m := fluxReady(gvr, name)
		last = fmt.Sprintf("Ready=%s reason=%s message=%q", s, r, m)
		return s == want, last
	})
	return last
}

// syncSource makes Flux fetch the latest commit now instead of waiting for the interval.
func syncSource(t *testing.T) {
	t.Helper()
	requestReconcile(t, gitRepositoryGVR, fluxRepo)
	head := strings.TrimSpace(kubectl(t, "-n", "kwoi-e2e", "exec", "deploy/git-server", "-c", "git-daemon", "--", "git", "-C", "/git/repo", "rev-parse", "HEAD"))
	eventually(t, time.Minute, "GitRepository at "+head[:8], func() (bool, string) {
		u, err := mgmtDyn.Resource(gitRepositoryGVR).Namespace(fluxNS).Get(ctx, fluxRepo, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		rev, _, _ := unstructured.NestedString(u.Object, "status", "artifact", "revision")
		return strings.HasSuffix(rev, head), rev
	})
}

func deleteFluxObjects(t *testing.T, selector string) {
	for _, gvr := range []schema.GroupVersionResource{helmReleaseGVR, kustomizationGVR} {
		_ = mgmtDyn.Resource(gvr).Namespace(fluxNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: selector})
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		n := 0
		for _, gvr := range []schema.GroupVersionResource{helmReleaseGVR, kustomizationGVR} {
			if l, err := mgmtDyn.Resource(gvr).Namespace(fluxNS).List(ctx, metav1.ListOptions{LabelSelector: selector}); err == nil {
				n += len(l.Items)
			}
		}
		if n == 0 {
			break
		}
		time.Sleep(3 * time.Second)
	}
	_ = mgmt.CoreV1().Secrets(fluxNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: selector})
}

func webDeployment(c kubernetes.Interface, ns, name string) (replicas, ready int32, err error) {
	d, err := c.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return 0, 0, err
	}
	return *d.Spec.Replicas, d.Status.ReadyReplicas, nil
}

func TestFlux(t *testing.T) {
	setup(t)
	fluxInstalled(t)
	lbl := map[string]any{fluxLabel: "true"}
	deleteFluxObjects(t, fluxLabel)
	_, _ = admin.DeleteClusters(false, "flx-e2e-")
	gitReset(t)
	applyGitRepository(t)
	syncSource(t)

	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "flx-e2e", Count: 2, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials("flx-e2e-")
	if err != nil || len(creds) != 2 {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	main, doomed := creds[0], creds[1]
	if main.Name > doomed.Name {
		main, doomed = doomed, main
	}
	sim := simClientFor(main)
	secret := fluxKubeconfigSecret(t, main, lbl)
	ks := main.Name + "-app-0"

	t.Run("initial-sync-and-health", func(t *testing.T) {
		applyKustomization(t, ks, fluxKsOpts{path: "./flux/app-0", secret: secret, labels: lbl})
		waitFluxReady(t, kustomizationGVR, ks, "True", 3*time.Minute)
		r, ready, err := webDeployment(sim, "app-0", "web")
		if err != nil || r != 3 || ready != 3 {
			t.Fatalf("web in simulated cluster: replicas=%d ready=%d err=%v", r, ready, err)
		}
	})

	t.Run("manifest-update", func(t *testing.T) {
		gitCommit(t, "scale app-0 to 5", `sed -i 's/replicas: 3/replicas: 5/' apps/app-0/deployment.yaml`)
		syncSource(t)
		requestReconcile(t, kustomizationGVR, ks)
		eventually(t, 3*time.Minute, "web scaled to 5 and Ready", func() (bool, string) {
			r, ready, err := webDeployment(sim, "app-0", "web")
			s, _, _ := fluxReady(kustomizationGVR, ks)
			return err == nil && r == 5 && ready == 5 && s == "True", fmt.Sprintf("replicas=%d ready=%d ks=%s %v", r, ready, s, err)
		})
	})

	t.Run("drift-correction", func(t *testing.T) {
		if _, err := sim.AppsV1().Deployments("app-0").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		requestReconcile(t, kustomizationGVR, ks)
		eventually(t, 2*time.Minute, "manual change reverted by Flux", func() (bool, string) {
			r, _, err := webDeployment(sim, "app-0", "web")
			return err == nil && r == 5, fmt.Sprintf("replicas=%d %v", r, err)
		})
	})

	t.Run("pruning", func(t *testing.T) {
		gitCommit(t, "remove app-0 service", `git rm -q apps/app-0/service.yaml && sed -i '/service.yaml/d' flux/app-0/kustomization.yaml`)
		syncSource(t)
		requestReconcile(t, kustomizationGVR, ks)
		eventually(t, 2*time.Minute, "Service pruned from simulated cluster", func() (bool, string) {
			_, err := sim.CoreV1().Services("app-0").Get(ctx, "web", metav1.GetOptions{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
		waitFluxReady(t, kustomizationGVR, ks, "True", time.Minute)
	})

	t.Run("depends-on", func(t *testing.T) {
		dep := main.Name + "-app-1"
		applyKustomization(t, dep, fluxKsOpts{path: "./flux/app-1", secret: secret, labels: lbl, dependsOn: []string{main.Name + "-gate"}})
		eventually(t, time.Minute, "dependent Kustomization waits for its dependency", func() (bool, string) {
			s, r, m := fluxReady(kustomizationGVR, dep)
			return s == "False" && r == "DependencyNotReady", fmt.Sprintf("%s %s %q", s, r, m)
		})
		if _, err := sim.CoreV1().Namespaces().Get(ctx, "app-1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("app-1 applied before its dependency was ready: %v", err)
		}
		applyKustomization(t, main.Name+"-gate", fluxKsOpts{path: "./flux/app-0", secret: secret, labels: lbl})
		waitFluxReady(t, kustomizationGVR, dep, "True", 3*time.Minute)
		if r, ready, err := webDeployment(sim, "app-1", "web"); err != nil || ready != r {
			t.Fatalf("app-1 web: replicas=%d ready=%d %v", r, ready, err)
		}
	})

	t.Run("helmrelease", func(t *testing.T) {
		hr := main.Name + "-web"
		apply := func(replicas int) {
			applyU(t, helmReleaseGVR, map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
				"metadata": map[string]any{"name": hr, "namespace": fluxNS, "labels": lbl},
				"spec": map[string]any{"interval": "10m", "releaseName": "web", "targetNamespace": "helm-web",
					"storageNamespace": "helm-web", "install": map[string]any{"createNamespace": true},
					"kubeConfig": map[string]any{"secretRef": map[string]any{"name": secret}},
					"chart": map[string]any{"spec": map[string]any{"chart": "./charts/web",
						"sourceRef": map[string]any{"kind": "GitRepository", "name": fluxRepo}}},
					"values": map[string]any{"replicaCount": replicas}}})
		}
		apply(1)
		waitFluxReady(t, helmReleaseGVR, hr, "True", 3*time.Minute)
		if r, ready, err := webDeployment(sim, "helm-web", "web"); err != nil || r != 1 || ready != 1 {
			t.Fatalf("helm web: replicas=%d ready=%d %v", r, ready, err)
		}
		apply(2)
		eventually(t, 3*time.Minute, "helm upgrade to 2 replicas (release v2)", func() (bool, string) {
			r, ready, err := webDeployment(sim, "helm-web", "web")
			_, errV2 := sim.CoreV1().Secrets("helm-web").Get(ctx, "sh.helm.release.v1.web.v2", metav1.GetOptions{})
			s, _, _ := fluxReady(helmReleaseGVR, hr)
			return err == nil && errV2 == nil && r == 2 && ready == 2 && s == "True", fmt.Sprintf("replicas=%d ready=%d v2=%v ready=%s", r, ready, errV2, s)
		})
		if err := mgmtDyn.Resource(helmReleaseGVR).Namespace(fluxNS).Delete(ctx, hr, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "helm uninstall removed the release", func() (bool, string) {
			_, err := sim.AppsV1().Deployments("helm-web").Get(ctx, "web", metav1.GetOptions{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})

	t.Run("cluster-unavailable-and-recovery", func(t *testing.T) {
		setAvailable(t, main.Name, false)
		requestReconcile(t, kustomizationGVR, ks)
		msg := waitFluxReady(t, kustomizationGVR, ks, "False", 2*time.Minute)
		t.Logf("while unavailable: %s", msg)
		setAvailable(t, main.Name, true)
		requestReconcile(t, kustomizationGVR, ks)
		waitFluxReady(t, kustomizationGVR, ks, "True", 3*time.Minute)
	})

	t.Run("cluster-deletion", func(t *testing.T) {
		dsecret := fluxKubeconfigSecret(t, doomed, lbl)
		dks := doomed.Name + "-app-0"
		applyKustomization(t, dks, fluxKsOpts{path: "./flux/app-0", secret: dsecret, labels: lbl})
		waitFluxReady(t, kustomizationGVR, dks, "True", 3*time.Minute)
		if err := admin.DeleteCluster(doomed.Name); err != nil {
			t.Fatal(err)
		}
		requestReconcile(t, kustomizationGVR, dks)
		msg := waitFluxReady(t, kustomizationGVR, dks, "False", 2*time.Minute)
		t.Logf("after cluster deletion: %s", msg)
		if err := mgmtDyn.Resource(kustomizationGVR).Namespace(fluxNS).Delete(ctx, dks, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 3*time.Minute, "Kustomization of the deleted cluster removed", func() (bool, string) {
			_, err := mgmtDyn.Resource(kustomizationGVR).Namespace(fluxNS).Get(ctx, dks, metav1.GetOptions{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})

	deleteFluxObjects(t, fluxLabel)
	gitReset(t)
}
