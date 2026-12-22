package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/argocd"
)

// TestGitOpsStack compares Argo CD, Flux CD and Sveltos on the same simulated clusters and
// the same Helm charts (podinfo, kube-prometheus-stack, external-secrets, cert-manager, with
// the values of examples/argocd/stack/applicationsets.yaml). Clusters are added step by step;
// a step passes when every app is deployed according to the tool (Argo CD: Synced and
// operation Succeeded; Flux: HelmRelease Ready; Sveltos: ClusterSummary Helm feature
// Provisioned). Peak memory/CPU is recorded per component of the tool and for KWOI.
//
//	KWOI_GITOPS_TOOL   argocd | flux | sveltos (required)
//	KWOI_STACK_APPS    podinfo,kps,eso,cert-manager (default all)
//	KWOI_STACK_STEPS   default 10,20,...,100
//	KWOI_STACK_SETTLE  default 2m; KWOI_STACK_STEP_TIMEOUT default 30m; KWOI_STACK_MIN_FREE 4Gi
//
// Resource limits of the main controllers are removed for the run (Argo CD application
// controller; Flux helm-controller and source-controller, CPU and memory; Sveltos addon-controller has none)
// and restored afterwards, so the measured demand is not cut off by default limits.
func TestGitOpsStack(t *testing.T) {
	setup(t)
	tool := gitopsTools[os.Getenv("KWOI_GITOPS_TOOL")]
	if tool == nil {
		t.Skip("KWOI_GITOPS_TOOL must be argocd, flux or sveltos")
	}
	var apps []stackApp
	for _, k := range strings.Split(envOr("KWOI_STACK_APPS", "podinfo,kps,eso,cert-manager"), ",") {
		a, ok := stackApps[strings.TrimSpace(k)]
		if !ok {
			t.Fatalf("unknown app %q", k)
		}
		apps = append(apps, a)
	}
	steps := intList(t, envOr("KWOI_STACK_STEPS", "10,20,30,40,50,60,70,80,90,100"))
	stepTimeout := envDuration(t, "KWOI_STACK_STEP_TIMEOUT", 30*time.Minute)
	settle := envDuration(t, "KWOI_STACK_SETTLE", 2*time.Minute)
	minFree := parseMiB(envOr("KWOI_STACK_MIN_FREE", "4Gi"))

	tool.cleanup(t, apps)
	tool.prepare(t, apps)
	if os.Getenv("KWOI_STACK_KEEP") != "1" {
		t.Cleanup(func() { tool.cleanup(t, apps); tool.restore(t) })
	}
	var keys []string
	for _, a := range apps {
		keys = append(keys, a.key)
	}
	run := &GitOpsRun{Tool: tool.name, Version: tool.version(t), Apps: keys, Started: time.Now().UTC(), Namespace: tool.ns,
		Charts: "podinfo 7.1.0, kube-prometheus-stack 96.9.1, external-secrets 3.0.0, cert-manager v1.22.0"}
	defer writeGitOpsRun(t, run)
	baseRestarts := podRestarts(t, tool.ns)
	prev := 0
	for _, n := range steps {
		st := &GitOpsStep{Clusters: n, Applications: n * len(apps), Started: time.Now().UTC()}
		run.Steps = append(run.Steps, st)
		creds := createStackClusters(t, prev, n)
		tool.register(t, creds, apps)
		prev = n
		smp := newComponentSampler(t, tool.ns)
		stop := ""
		deadline := time.Now().Add(stepTimeout)
		for {
			time.Sleep(15 * time.Second)
			smp.sample()
			st.Ready = tool.ready(t, apps)
			if oom, r := podOOM(t, tool.ns, baseRestarts); r > 0 {
				st.Restarts, st.OOMKilled, stop = r, oom, fmt.Sprintf("%s pods restarted %d times (OOMKilled=%v)", tool.name, r, oom)
				break
			}
			if smp.minAvail > 0 && smp.minAvail < minFree {
				stop = fmt.Sprintf("emergency stop: node available memory %.0f MiB", smp.minAvail)
				break
			}
			if st.Ready >= st.Applications {
				st.AllReadySeconds = time.Since(st.Started).Seconds()
				break
			}
			if time.Now().After(deadline) {
				stop = fmt.Sprintf("timeout: %d/%d ready after %s", st.Ready, st.Applications, stepTimeout)
				break
			}
			t.Logf("  %s %d clusters: %d/%d ready, %s total %.0f MiB, node available %.0f MiB", tool.name, n, st.Ready, st.Applications,
				tool.name, smp.totalPeak, smp.minAvail)
		}
		if stop == "" {
			end := time.Now().Add(settle)
			for time.Now().Before(end) && stop == "" {
				time.Sleep(15 * time.Second)
				smp.sample()
				if oom, r := podOOM(t, tool.ns, baseRestarts); r > 0 {
					st.Restarts, st.OOMKilled, stop = r, oom, fmt.Sprintf("%s pods restarted %d times during settle (OOMKilled=%v)", tool.name, r, oom)
				}
			}
			st.Ready = tool.ready(t, apps)
		}
		smp.fill(st)
		st.SimulatorStats, _ = admin.Stats(true)
		st.Success, st.StopReason = stop == "", stop
		t.Logf("%s %d clusters: %d/%d ready in %.0fs; %s total peak %.0f MiB / %.2f cores; KWOI %.0f MiB (heap %d MiB) / %.2f cores; node available min %.0f MiB %s",
			tool.name, n, st.Ready, st.Applications, st.AllReadySeconds, tool.name, st.ToolPeakMiB, st.ToolPeakCores, st.KWOIPeakMiB,
			heapMiB(st.SimulatorStats), st.KWOIPeakCores, st.NodeAvailableMinMiB, stop)
		if stop != "" {
			run.StopReason = fmt.Sprintf("at %d clusters: %s", n, stop)
			return
		}
	}
}

func heapMiB(s *apiserver.Stats) uint64 {
	if s == nil {
		return 0
	}
	return s.HeapAlloc >> 20
}

// stackApp is one Helm chart of the stack, with the values used by all three tools.
type stackApp struct {
	key, repoName, repoURL, chart, version, ns string
	values                                     map[string]any
}

var stackApps = map[string]stackApp{
	"podinfo": {key: "podinfo", repoName: "podinfo", repoURL: "https://stefanprodan.github.io/podinfo", chart: "podinfo", version: "7.1.0", ns: "podinfo"},
	"kps": {key: "kps", repoName: "prometheus-community", repoURL: "https://prometheus-community.github.io/helm-charts", chart: "kube-prometheus-stack",
		version: "96.9.1", ns: "monitoring", values: map[string]any{"prometheusOperator": map[string]any{
			"admissionWebhooks": map[string]any{"enabled": false, "patch": map[string]any{"enabled": false}}, "tls": map[string]any{"enabled": false}}}},
	"eso": {key: "eso", repoName: "external-secrets", repoURL: "https://charts.external-secrets.io", chart: "external-secrets", version: "3.0.0", ns: "external-secrets"},
	"cert-manager": {key: "cert-manager", repoName: "jetstack", repoURL: "https://charts.jetstack.io", chart: "cert-manager", version: "v1.22.0", ns: "cert-manager",
		values: map[string]any{"crds": map[string]any{"enabled": true}, "startupapicheck": map[string]any{"enabled": false}}},
}

type gitopsTool struct {
	name, ns string
	version  func(t *testing.T) string
	prepare  func(t *testing.T, apps []stackApp)
	register func(t *testing.T, creds []apiserver.Credentials, apps []stackApp)
	ready    func(t *testing.T, apps []stackApp) int
	cleanup  func(t *testing.T, apps []stackApp)
	restore  func(t *testing.T)
}

var stackLabels = map[string]string{"kwoi.dev/stack": "true"}

var gitopsTools = map[string]*gitopsTool{
	"argocd": {
		name: "argocd", ns: argoNS,
		version: argoVersion,
		prepare: func(t *testing.T, apps []stackApp) {
			configureController(t, "none", 1, "legacy")
			kubectl(t, "apply", "-f", filepath.Join("..", "..", "examples", "argocd", "stack", "applicationsets.yaml"))
			keep := map[string]bool{}
			for _, a := range apps {
				keep["stack-"+a.key] = true
			}
			for _, n := range stackAppSets {
				if !keep[n] {
					_ = mgmtDyn.Resource(appSetGVR).Namespace(argoNS).Delete(ctx, n, metav1.DeleteOptions{})
				}
			}
		},
		register: func(t *testing.T, creds []apiserver.Credentials, _ []stackApp) {
			var objs []argocd.Obj
			for _, cr := range creds {
				objs = append(objs, argocd.ClusterSecret(cr, argoNS, "", stackLabels))
			}
			applyParallel(t, objs)
		},
		ready:   func(t *testing.T, _ []stackApp) int { return countStackApps(t).synced },
		cleanup: func(t *testing.T, _ []stackApp) { cleanupStack(t) },
		restore: func(t *testing.T) {},
	},
	"flux": {
		name: "flux", ns: fluxNS,
		version: func(t *testing.T) string {
			return strings.TrimSpace(kubectl(t, "-n", fluxNS, "get", "deploy", "helm-controller", "-o", "jsonpath={.spec.template.spec.containers[0].image}"))
		},
		prepare: func(t *testing.T, apps []stackApp) {
			setFluxLimits(t, `null`)
			for _, a := range apps {
				applyU(t, helmRepositoryGVR, map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmRepository",
					"metadata": map[string]any{"name": "stack-" + a.repoName, "namespace": fluxNS, "labels": anyMap(stackLabels)},
					"spec":     map[string]any{"url": a.repoURL, "interval": "1h"}})
			}
		},
		register: func(t *testing.T, creds []apiserver.Credentials, apps []stackApp) {
			parallel(creds, 16, func(cr apiserver.Credentials) {
				secret := fluxKubeconfigSecret(t, cr, anyMap(stackLabels))
				for _, a := range apps {
					spec := map[string]any{
						"interval": "10m", "releaseName": a.key, "targetNamespace": a.ns, "storageNamespace": a.ns, "timeout": "10m",
						"kubeConfig": map[string]any{"secretRef": map[string]any{"name": secret}},
						"chart": map[string]any{"spec": map[string]any{"chart": a.chart, "version": a.version,
							"sourceRef": map[string]any{"kind": "HelmRepository", "name": "stack-" + a.repoName}}},
						// disableWait: workload status of DaemonSets is not simulated (same criterion as the others: deployed).
						"install": map[string]any{"createNamespace": true, "crds": "CreateReplace", "disableWait": true, "remediation": map[string]any{"retries": 3}},
						"upgrade": map[string]any{"crds": "CreateReplace", "disableWait": true},
					}
					if a.values != nil {
						spec["values"] = a.values
					}
					applyU(t, helmReleaseGVR, map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
						"metadata": map[string]any{"name": a.key + "-" + cr.Name, "namespace": fluxNS, "labels": anyMap(stackLabels)}, "spec": spec})
				}
			})
		},
		ready: func(t *testing.T, _ []stackApp) int {
			return countReady(t, helmReleaseGVR, fluxNS, "Ready")
		},
		cleanup: func(t *testing.T, _ []stackApp) {
			deleteLabelled(t, helmReleaseGVR, fluxNS, true)
			deleteLabelled(t, helmRepositoryGVR, fluxNS, false)
			_ = mgmt.CoreV1().Secrets(fluxNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
			_, _ = admin.DeleteClusters(false, "stk-")
		},
		restore: func(t *testing.T) { setFluxLimits(t, `{"cpu":"1","memory":"1Gi"}`) },
	},
	"sveltos": {
		name: "sveltos", ns: sveltosNamespace,
		version: func(t *testing.T) string {
			return strings.TrimSpace(kubectl(t, "-n", sveltosNamespace, "get", "deploy", "addon-controller", "-o", "jsonpath={.spec.template.spec.containers[0].image}"))
		},
		prepare: func(t *testing.T, apps []stackApp) {
			for _, a := range apps {
				ch := map[string]any{"repositoryURL": a.repoURL, "repositoryName": a.repoName, "chartName": a.repoName + "/" + a.chart,
					"chartVersion": a.version, "releaseName": a.key, "releaseNamespace": a.ns, "helmChartAction": "Install"}
				if a.values != nil {
					b, _ := json.Marshal(a.values) // JSON is valid YAML
					ch["values"] = string(b)
				}
				applyU(t, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
					"metadata": map[string]any{"name": "stack-" + a.key, "labels": anyMap(stackLabels)},
					"spec": map[string]any{"clusterSelector": map[string]any{"matchLabels": anyMap(stackLabels)}, "syncMode": "Continuous",
						"stopMatchingBehavior": "LeavePolicies", "helmCharts": []any{ch}}})
			}
		},
		register: func(t *testing.T, creds []apiserver.Credentials, _ []stackApp) {
			registerSveltosClusters(t, sveltosStackNS, creds, stackLabels, nil)
		},
		ready: func(t *testing.T, apps []stackApp) int {
			n := 0
			for _, a := range apps {
				_, p, _, err := summariesProvisioned(sveltosStackNS, "stack-"+a.key)
				if err == nil {
					n += p
				}
			}
			return n
		},
		cleanup: func(t *testing.T, _ []stackApp) {
			deleteLabelled(t, clusterProfileGVR, "", false)
			deleteLabelled(t, sveltosClusterGVR, sveltosStackNS, false)
			if l, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(sveltosStackNS).List(ctx, metav1.ListOptions{}); err == nil {
				for _, it := range l.Items {
					_, _ = mgmtDyn.Resource(clusterSummaryGVR).Namespace(sveltosStackNS).Patch(ctx, it.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
				}
			}
			_ = mgmt.CoreV1().Secrets(sveltosStackNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
			_, _ = admin.DeleteClusters(false, "stk-")
		},
		restore: func(t *testing.T) {},
	},
}

const sveltosStackNS = "sveltos-stack"

var helmRepositoryGVR = schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmrepositories"}

func anyMap(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// setFluxLimits sets (or with "null" removes) the resource limits of helm-controller and
// source-controller and waits for the rollout.
func setFluxLimits(t *testing.T, limits string) {
	for _, d := range []string{"helm-controller", "source-controller"} {
		kubectl(t, "-n", fluxNS, "patch", "deploy", d, "--type", "strategic", "-p",
			fmt.Sprintf(`{"spec":{"template":{"spec":{"containers":[{"name":"manager","resources":{"limits":%s}}]}}}}`, limits))
		kubectl(t, "-n", fluxNS, "rollout", "status", "deploy", d, "--timeout=300s")
	}
}

func createStackClusters(t *testing.T, from, to int) []apiserver.Credentials {
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "stk", Start: from, Count: to - from, Spec: apiserver.ClusterSpec{Labels: stackLabels}}); err != nil {
		t.Fatal(err)
	}
	all, err := admin.AllCredentials("stk-")
	if err != nil {
		t.Fatal(err)
	}
	var out []apiserver.Credentials
	for _, cr := range all {
		var i int
		if _, err := fmt.Sscanf(cr.Name, "stk-%d", &i); err == nil && i >= from && i < to {
			out = append(out, cr)
		}
	}
	return out
}

// countReady counts labelled objects whose condition cond is True.
func countReady(t *testing.T, gvr schema.GroupVersionResource, ns, cond string) int {
	n := 0
	opts := metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true", Limit: 500}
	for {
		l, err := mgmtDyn.Resource(gvr).Namespace(ns).List(ctx, opts)
		if err != nil {
			return n
		}
		for _, it := range l.Items {
			cs, _, _ := unstructured.NestedSlice(it.Object, "status", "conditions")
			for _, c := range cs {
				m, _ := c.(map[string]any)
				if m["type"] == cond && m["status"] == "True" {
					n++
				}
			}
		}
		if l.GetContinue() == "" {
			return n
		}
		opts.Continue = l.GetContinue()
	}
}

// deleteLabelled deletes labelled objects; dropFinalizers first removes finalizers (the target
// clusters may already be gone).
func deleteLabelled(t *testing.T, gvr schema.GroupVersionResource, ns string, dropFinalizers bool) {
	r := mgmtDyn.Resource(gvr)
	list := func() ([]unstructured.Unstructured, error) {
		if ns == "" {
			l, err := r.List(ctx, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
			if err != nil {
				return nil, err
			}
			return l.Items, nil
		}
		l, err := r.Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
		if err != nil {
			return nil, err
		}
		return l.Items, nil
	}
	items, err := list()
	if err != nil {
		return
	}
	parallel(items, 16, func(it unstructured.Unstructured) {
		if ns == "" {
			if dropFinalizers {
				_, _ = r.Patch(ctx, it.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
			}
			_ = r.Delete(ctx, it.GetName(), metav1.DeleteOptions{})
			return
		}
		if dropFinalizers {
			_, _ = r.Namespace(ns).Patch(ctx, it.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
		}
		_ = r.Namespace(ns).Delete(ctx, it.GetName(), metav1.DeleteOptions{})
	})
}

func podRestarts(t *testing.T, ns string) int {
	_, n := podOOM(t, ns, 0)
	return n
}

func podOOM(t *testing.T, ns string, base int) (bool, int) {
	pods, err := mgmt.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, 0
	}
	oom, restarts := false, 0
	for _, p := range pods.Items {
		for _, cs := range p.Status.ContainerStatuses {
			restarts += int(cs.RestartCount)
			if lt := cs.LastTerminationState.Terminated; lt != nil && lt.Reason == "OOMKilled" {
				oom = true
			}
		}
	}
	return oom, restarts - base
}

// GitOpsRun is the result of one TestGitOpsStack run.
type GitOpsRun struct {
	Tool       string        `json:"tool"`
	Version    string        `json:"version"`
	Namespace  string        `json:"namespace"`
	Apps       []string      `json:"apps"`
	Charts     string        `json:"charts"`
	Started    time.Time     `json:"started"`
	StopReason string        `json:"stopReason,omitempty"`
	Steps      []*GitOpsStep `json:"steps"`
}

// GitOpsStep is one cluster-count step.
type GitOpsStep struct {
	Clusters            int              `json:"clusters"`
	Applications        int              `json:"applications"`
	Ready               int              `json:"ready"`
	Started             time.Time        `json:"started"`
	AllReadySeconds     float64          `json:"allReadySeconds"`
	Components          map[string]Usage `json:"componentPeaks"` // per component: peak working set and CPU
	ToolPeakMiB         float64          `json:"toolPeakMiB"`    // sum over the tool's namespace at one sample
	ToolPeakCores       float64          `json:"toolPeakCores"`
	KWOIPeakMiB         float64          `json:"kwoiPeakMiB"`
	KWOIPeakCores       float64          `json:"kwoiPeakCores"`
	NodeAvailableMinMiB float64          `json:"nodeAvailableMinMiB"`
	Restarts            int              `json:"restarts"`
	OOMKilled           bool             `json:"oomKilled"`
	SimulatorStats      *apiserver.Stats `json:"simulatorStats"`
	Success             bool             `json:"success"`
	StopReason          string           `json:"stopReason,omitempty"`
}

func writeGitOpsRun(t *testing.T, run *GitOpsRun) {
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "benchmarks", "results")
	}
	_ = os.MkdirAll(dir, 0o755)
	label := envOr("KWOI_STACK_LABEL", strings.Join(run.Apps, "-"))
	b, _ := json.MarshalIndent(run, "", "  ")
	p := filepath.Join(dir, fmt.Sprintf("%s-gitops-%s-%s.json", run.Started.Format("20060102T150405Z"), run.Tool, label))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Logf("write result: %v", err)
	}
	t.Logf("result written to %s", p)
}

// podSuffix strips ReplicaSet/StatefulSet suffixes from pod names (component name).
var podSuffix = regexp.MustCompile(`(-[a-z0-9]{8,10}-[a-z0-9]{5}|-[0-9]+)$`)

// componentSampler tracks peak usage per component of a namespace, the namespace total, KWOI
// and the node's minimum available memory.
type componentSampler struct {
	t                       *testing.T
	ns                      string
	comp                    map[string]Usage
	totalPeak, totalCPU     float64
	kwoi, kwoiCPU, minAvail float64
}

func newComponentSampler(t *testing.T, ns string) *componentSampler {
	s := &componentSampler{t: t, ns: ns, comp: map[string]Usage{}}
	s.sample()
	return s
}

func (s *componentSampler) sample() {
	sum, cpu := 0.0, 0.0
	for k, v := range containerUsage(s.t) {
		parts := strings.SplitN(k, "/", 3) // ns/pod/container
		if len(parts) != 3 {
			continue
		}
		switch parts[0] {
		case s.ns:
			name := podSuffix.ReplaceAllString(parts[1], "")
			u := s.comp[name]
			u.WorkingSetMiB = max(u.WorkingSetMiB, v.WorkingSetMiB)
			u.CPUCores = max(u.CPUCores, v.CPUCores)
			s.comp[name] = u
			sum += v.WorkingSetMiB
			cpu += v.CPUCores
		case "kwoi-system":
			if parts[2] == "kwoi" {
				s.kwoi = max(s.kwoi, v.WorkingSetMiB)
				s.kwoiCPU = max(s.kwoiCPU, v.CPUCores)
			}
		}
	}
	s.totalPeak, s.totalCPU = max(s.totalPeak, sum), max(s.totalCPU, cpu)
	if a := nodeAvailableMiB(s.t); a > 0 && (s.minAvail == 0 || a < s.minAvail) {
		s.minAvail = a
	}
}

func (s *componentSampler) fill(st *GitOpsStep) {
	st.Components = s.comp
	st.ToolPeakMiB, st.ToolPeakCores = s.totalPeak, s.totalCPU
	st.KWOIPeakMiB, st.KWOIPeakCores, st.NodeAvailableMinMiB = s.kwoi, s.kwoiCPU, s.minAvail
}
