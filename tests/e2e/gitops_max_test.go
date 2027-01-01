package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/argocd"
)

// Maximal GitOps tests for Argo CD, Flux and Sveltos (scripts/gitops-max.sh, docs/benchmarks/
// gitops-max.md) with one method: the same application (podinfo 7.1.0 via Helm, 2 replicas), the
// same cumulative stages, the same pass criteria (tool reports every app deployed, podinfo 2/2 in
// every simulated cluster checked in KWOI, drift reverted in a sample, no OOMKilled pod) and the
// same machine guard.

const gitopsMaxLabel = "kwoi.dev/gitops-max"

// GitOpsMaxResult is written to docs/benchmarks/results per stage.
type GitOpsMaxResult struct {
	Tool              string             `json:"tool"`
	Version           string             `json:"version"`
	Clusters          int                `json:"clusters"`
	NewClusters       int                `json:"newClusters"`
	Shards            int                `json:"shards"`
	Config            map[string]string  `json:"config"`
	Variant           string             `json:"variant,omitempty"`
	DriftChecked      bool               `json:"driftChecked"`
	PodinfoChart      string             `json:"podinfoChart"`
	Started           time.Time          `json:"started"`
	RegisterSeconds   float64            `json:"registerSeconds"`
	AllDeployedSecs   float64            `json:"allDeployedSeconds"`
	Deployed          int                `json:"deployed"`
	Failed            int                `json:"failed"`
	PodinfoAvailable  int                `json:"podinfoAvailableInSimulatedClusters"`
	VerifySeconds     float64            `json:"verifySeconds"`
	Drift             []driftResult      `json:"drift"`
	DriftReverted     int                `json:"driftReverted"`
	DriftP50Seconds   float64            `json:"driftRevertP50Seconds"`
	DriftMaxSeconds   float64            `json:"driftRevertMaxSeconds"`
	Pods              toolPods           `json:"toolPods"`
	ToolTotalMiB      float64            `json:"toolTotalWorkingSetMiB"`
	ToolCPUCores      float64            `json:"toolCPUCores"`
	TopContainers     []string           `json:"topContainers"`
	KWOIWorkingSetMiB float64            `json:"kwoiWorkingSetMiB"`
	KWOICPUCores      float64            `json:"kwoiCPUCores"`
	NodeMemory        nodeMemory         `json:"nodeMemory"`
	SimulatorStats    *apiserver.Stats   `json:"simulatorStats"`
	SimulatorRequests map[string]float64 `json:"simulatorRequests"`
	Load              *clusterLoad       `json:"load,omitempty"`
	Timeline          []string           `json:"timeline"`
	Success           bool               `json:"success"`
	Notes             string             `json:"notes,omitempty"`
}

type toolPods struct {
	Total       int      `json:"total"`
	NotReady    int      `json:"notReady"`
	Restarts    int      `json:"restarts"`
	OOMKilled   []string `json:"oomKilled,omitempty"`
	Controllers int      `json:"controllerPods"`
}

// maxTool adapts the stage logic to one GitOps tool.
type maxTool struct {
	name, ns, prefix string
	extraNS          []string // further namespaces whose pods belong to the tool (resources, OOM check)
	controller       string   // pod name prefix of the reconciling controller (counted per shard)
	version          func(t *testing.T) string
	config           func() map[string]string
	prepare          func(t *testing.T)
	// register makes the tool manage the new clusters; first is the index of creds[0] in the fleet.
	register func(t *testing.T, creds []apiserver.Credentials, first, shards int)
	// deployed counts apps the tool reports deployed (and failed), from its own status.
	deployed func(t *testing.T) (total, ok, failed int)
	// beforeDrift (optional) waits until the tool can detect drift in the sampled clusters.
	beforeDrift func(t *testing.T, creds []apiserver.Credentials, picks []int)
}

func toolPodState(namespaces []string, controller string) toolPods {
	var s toolPods
	var items []corev1.Pod
	for _, ns := range namespaces {
		if l, err := mgmt.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{}); err == nil {
			items = append(items, l.Items...)
		}
	}
	for _, p := range items {
		s.Total++
		if strings.HasPrefix(p.Name, controller) {
			s.Controllers++
		}
		ready := len(p.Status.ContainerStatuses) > 0
		for _, c := range p.Status.ContainerStatuses {
			ready = ready && c.Ready
			s.Restarts += int(c.RestartCount)
			if t := c.LastTerminationState.Terminated; t != nil && t.Reason == "OOMKilled" {
				s.OOMKilled = append(s.OOMKilled, p.Name)
			}
		}
		if !ready {
			s.NotReady++
		}
	}
	return s
}

// listAll pages through the labelled objects of gvr in ns.
func listAll(gvr schema.GroupVersionResource, ns, selector string, fn func(u *unstructured.Unstructured)) error {
	opts := metav1.ListOptions{LabelSelector: selector, Limit: 500}
	for {
		l, err := mgmtDyn.Resource(gvr).Namespace(ns).List(ctx, opts)
		if err != nil {
			return err
		}
		for i := range l.Items {
			fn(&l.Items[i])
		}
		if l.GetContinue() == "" {
			return nil
		}
		opts.Continue = l.GetContinue()
	}
}

func condStatus(u *unstructured.Unstructured, typ string) (status, reason string) {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] == typ {
			s, _ := m["status"].(string)
			r, _ := m["reason"].(string)
			return s, r
		}
	}
	return "", ""
}

// ---- Argo CD ----

func argoMaxTool() *maxTool {
	return &maxTool{
		name: "argocd", ns: argoNS, prefix: "acm", controller: "argocd-application-controller-",
		version: argoVersion,
		config: func() map[string]string {
			cm, _ := mgmt.CoreV1().ConfigMaps(argoNS).Get(ctx, "argocd-cm", metav1.GetOptions{})
			pm, _ := mgmt.CoreV1().ConfigMaps(argoNS).Get(ctx, "argocd-cmd-params-cm", metav1.GetOptions{})
			out := map[string]string{}
			if cm != nil {
				out["timeout.reconciliation"] = cm.Data["timeout.reconciliation"]
				out["resource.inclusions"] = strconv.FormatBool(cm.Data["resource.inclusions"] != "")
			}
			if pm != nil {
				for _, k := range []string{"controller.sharding.algorithm", "controller.status.processors", "controller.operation.processors"} {
					out[k] = pm.Data[k]
				}
			}
			return out
		},
		prepare: func(t *testing.T) {
			applyU(t, appSetGVR, map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "ApplicationSet",
				"metadata": map[string]any{"name": "podinfo-max", "namespace": argoNS},
				"spec": map[string]any{
					"goTemplate": true,
					"generators": []any{map[string]any{"clusters": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{gitopsMaxLabel: "true"}}}}},
					"template": map[string]any{
						"metadata": map[string]any{"name": "podinfo-{{.name}}", "labels": map[string]any{gitopsMaxLabel: "true"}},
						"spec": map[string]any{
							"project": "default",
							"source": map[string]any{"repoURL": "https://stefanprodan.github.io/podinfo", "chart": "podinfo", "targetRevision": maxChart,
								"helm": map[string]any{"releaseName": "podinfo", "valuesObject": map[string]any{"replicaCount": maxReplica}}},
							"destination": map[string]any{"server": "{{.server}}", "namespace": maxAppNS},
							"syncPolicy": map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true},
								"syncOptions": []any{"CreateNamespace=true", "ServerSideApply=true"}, "retry": map[string]any{"limit": 5}},
						}}}})
		},
		register: func(t *testing.T, creds []apiserver.Credentials, first, shards int) {
			objs := make([]argocd.Obj, 0, len(creds))
			for i, cr := range creds {
				o := argocd.ClusterSecret(cr, argoNS, "", map[string]string{gitopsMaxLabel: "true"})
				if shards > 1 { // explicit shard: round-robin over the fleet, so the drift sample spans shards
					o["stringData"].(argocd.Obj)["shard"] = strconv.Itoa((first + i) % shards)
				}
				objs = append(objs, o)
			}
			applyParallel(t, objs)
		},
		deployed: func(t *testing.T) (total, ok, failed int) {
			_ = listAll(appsGVR, argoNS, gitopsMaxLabel+"=true", func(u *unstructured.Unstructured) {
				total++
				sync, _, _ := unstructured.NestedString(u.Object, "status", "sync", "status")
				health, _, _ := unstructured.NestedString(u.Object, "status", "health", "status")
				phase, _, _ := unstructured.NestedString(u.Object, "status", "operationState", "phase")
				switch {
				case sync == "Synced" && health == "Healthy" && phase == "Succeeded":
					ok++
				case phase == "Failed" || phase == "Error":
					failed++
				}
			})
			return
		},
	}
}

// ---- Flux ----

func fluxMaxTool() *maxTool {
	interval := envOr("FLM_INTERVAL", "5m")
	return &maxTool{
		name: "flux", ns: fluxNS, prefix: "flm", controller: "helm-controller",
		version: func(t *testing.T) string {
			return strings.TrimSpace(kubectl(t, "-n", fluxNS, "get", "deploy", "helm-controller", "-o", "jsonpath={.spec.template.spec.containers[0].image}"))
		},
		config: func() map[string]string {
			out := map[string]string{"helmReleaseInterval": interval, "driftDetection": "enabled", "installDisableWait": "true"}
			if d, err := mgmt.AppsV1().Deployments(fluxNS).Get(ctx, "helm-controller", metav1.GetOptions{}); err == nil && len(d.Spec.Template.Spec.Containers) > 0 {
				out["helmControllerArgs"] = strings.Join(d.Spec.Template.Spec.Containers[0].Args, " ")
			}
			return out
		},
		prepare: func(t *testing.T) {
			applyU(t, helmRepositoryGVR, map[string]any{"apiVersion": "source.toolkit.fluxcd.io/v1", "kind": "HelmRepository",
				"metadata": map[string]any{"name": "podinfo", "namespace": fluxNS},
				"spec":     map[string]any{"url": "https://stefanprodan.github.io/podinfo", "interval": "1h"}})
		},
		register: func(t *testing.T, creds []apiserver.Credentials, first, shards int) {
			type item struct {
				i  int
				cr apiserver.Credentials
			}
			items := make([]item, len(creds))
			for i, cr := range creds {
				items[i] = item{first + i, cr}
			}
			parallel(items, 32, func(it item) {
				labels := map[string]any{gitopsMaxLabel: "true"}
				if s := maxShard(it.i, shards-1); s != "" { // default helm-controller + shards-1 shard instances
					labels["sharding.fluxcd.io/key"] = s
				}
				secret := fluxKubeconfigSecret(t, it.cr, map[string]any{gitopsMaxLabel: "true"})
				applyU(t, helmReleaseGVR, map[string]any{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
					"metadata": map[string]any{"name": "podinfo-" + it.cr.Name, "namespace": fluxNS, "labels": labels},
					"spec": map[string]any{
						"interval": interval, "releaseName": "podinfo", "targetNamespace": maxAppNS, "storageNamespace": maxAppNS, "timeout": "10m",
						"kubeConfig": map[string]any{"secretRef": map[string]any{"name": secret}},
						"chart": map[string]any{"spec": map[string]any{"chart": "podinfo", "version": maxChart,
							"sourceRef": map[string]any{"kind": "HelmRepository", "name": "podinfo"}}},
						// disableWait as in TestGitOpsStack: Helm's wait would poll every release until ready
						// (podinfo availability is checked in KWOI in phase 2 instead).
						"install":        map[string]any{"createNamespace": true, "disableWait": true, "remediation": map[string]any{"retries": 3}},
						"upgrade":        map[string]any{"disableWait": true},
						"driftDetection": map[string]any{"mode": "enabled"},
						"values":         map[string]any{"replicaCount": maxReplica},
					}})
			})
		},
		deployed: func(t *testing.T) (total, ok, failed int) {
			_ = listAll(helmReleaseGVR, fluxNS, gitopsMaxLabel+"=true", func(u *unstructured.Unstructured) {
				total++
				s, r := condStatus(u, "Ready")
				switch {
				case s == "True":
					ok++
				case s == "False" && (r == "InstallFailed" || r == "UpgradeFailed" || r == "RetriesExceeded"):
					failed++
				}
			})
			return
		},
	}
}

// ---- Sveltos ----

const (
	sgmNS      = "sveltos-gm"
	sgmProfile = "podinfo-gm"
)

func sveltosMaxTool() *maxTool {
	return &maxTool{
		name: "sveltos", ns: sveltosNamespace, extraNS: []string{"kwoi-pull"}, prefix: "sgm", controller: "drift-detection",
		version: func(t *testing.T) string { return sveltosVersion() },
		config: func() map[string]string {
			out := map[string]string{"syncMode": "ContinuousWithDriftDetection", "groupSize": os.Getenv("SVM_GROUP_SIZE"),
				"sveltosAgent": strconv.FormatBool(os.Getenv("SVM_AGENT") != "0"), "agentMode": envOr("SVM_AGENT_MODE", "central"),
				"pullMode": strconv.FormatBool(os.Getenv("SVM_PULL") == "1")}
			if _, err := mgmt.AppsV1().Deployments(sveltosNamespace).Get(ctx, "shard-controller", metav1.GetOptions{}); err == nil {
				out["shardController"] = "true"
			}
			return out
		},
		prepare: func(t *testing.T) {
			applyU(t, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
				"metadata": map[string]any{"name": sgmProfile},
				"spec": map[string]any{
					"clusterSelector": map[string]any{"matchLabels": map[string]any{gitopsMaxLabel: "true"}},
					"syncMode":        "ContinuousWithDriftDetection",
					"helmCharts": []any{map[string]any{
						"repositoryURL": "https://stefanprodan.github.io/podinfo", "repositoryName": "podinfo",
						"chartName": "podinfo/podinfo", "chartVersion": maxChart,
						"releaseName": "podinfo", "releaseNamespace": maxAppNS, "helmChartAction": "Install",
						"values": fmt.Sprintf("replicaCount: %d\n", maxReplica)}}}})
		},
		register: func(t *testing.T, creds []apiserver.Credentials, first, shards int) {
			if os.Getenv("SVM_PULL") == "1" {
				registerSveltosPull(t, creds)
				return
			}
			registerSveltosClusters(t, sgmNS, creds, map[string]string{gitopsMaxLabel: "true"}, func(i int) map[string]any {
				if s := maxShard(first+i, shards-1); s != "" { // default controllers + shards-1 shards, as for Flux
					return map[string]any{shardKey: s}
				}
				return nil
			})
		},
		deployed: func(t *testing.T) (total, ok, failed int) {
			n, p, f, err := summariesProvisioned(sgmNS, sgmProfile)
			if err != nil {
				t.Logf("list ClusterSummaries: %v", err)
			}
			return n, p, f
		},
		// Drift detection records the deployed state some seconds after Provisioned; a change made
		// before that becomes its baseline and is never reverted (sveltos-agent-grouping.md, finding 4).
		beforeDrift: func(t *testing.T, creds []apiserver.Credentials, picks []int) {
			for t0 := time.Now(); time.Since(t0) < 10*time.Minute; time.Sleep(5 * time.Second) {
				if os.Getenv("SVM_PULL") == "1" && time.Since(t0) > time.Minute {
					// Pull mode: the applier keeps drift state in the managed cluster; no records to wait for.
					t.Logf("pull mode: no central drift baselines, waited %.0fs", time.Since(t0).Seconds())
					return
				}
				recorded := 0
				for _, i := range picks {
					rs, err := mgmtDyn.Resource(resourceSummaryGVR).Namespace(sgmNS).Get(ctx, sgmProfile+"-sveltos-"+creds[i].Name, metav1.GetOptions{})
					if err == nil {
						if h, _, _ := unstructured.NestedSlice(rs.Object, "status", "helmResourceHashes"); len(h) > 0 {
							recorded++
						}
					}
				}
				if recorded == len(picks) {
					t.Logf("drift baselines recorded for the sample after %.0fs", time.Since(t0).Seconds())
					return
				}
			}
			t.Logf("drift baselines not recorded for the whole sample within 10 min")
		},
	}
}

// registerSveltosPull registers clusters in Sveltos pull mode through scripts/sveltos-pull-register.sh
// (sveltosctl register --pullmode, registration objects into the simulated cluster, a real
// sveltos-applier per cluster in namespace kwoi-pull of the management cluster).
func registerSveltosPull(t *testing.T, creds []apiserver.Credentials) {
	names := make([]string, len(creds))
	for i, cr := range creds {
		names[i] = cr.Name
	}
	cmd := exec.Command("../../scripts/sveltos-pull-register.sh")
	cmd.Env = append(os.Environ(), "SGM_NS="+sgmNS, "SGM_LABELS="+gitopsMaxLabel+"=true")
	cmd.Stdin = strings.NewReader(strings.Join(names, "\n") + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pull-mode registration: %v\n%s", err, out)
	}
}

// TestArgoCDMax: Argo CD (ApplicationSet with a cluster generator, automated sync with selfHeal)
// deploys podinfo to GM_TOTAL clusters; GM_SHARDS application controller replicas.
func TestArgoCDMax(t *testing.T) { runGitOpsMax(t, argoMaxTool()) }

// TestFluxMax: Flux (one HelmRelease per cluster with kubeConfig.secretRef and drift detection)
// deploys podinfo to GM_TOTAL clusters; GM_SHARDS helm-controller instances (default + shards).
func TestFluxMax(t *testing.T) {
	setup(t)
	fluxInstalled(t)
	runGitOpsMax(t, fluxMaxTool())
}

// TestSveltosGitOpsMax: Sveltos (one ClusterProfile, ContinuousWithDriftDetection) deploys podinfo
// to GM_TOTAL clusters with the same stages and criteria as Argo CD and Flux; GM_SHARDS controller
// instances (default plus GM_SHARDS-1 shards). Agent setup comes from scripts/sveltos-max.sh setup.
func TestSveltosGitOpsMax(t *testing.T) {
	setup(t)
	sveltosInstalled(t)
	runGitOpsMax(t, sveltosMaxTool())
}

func runGitOpsMax(t *testing.T, tool *maxTool) {
	setup(t)
	total := envInt("GM_TOTAL", 100)
	shards := envInt("GM_SHARDS", 1)
	timeout := time.Duration(envInt("GM_TIMEOUT_MIN", 20+total*15/1000)) * time.Minute
	// GM_DRIFT=0 skips criterion 3 for setups where drift correction cannot work in KWOI
	// (Sveltos' local agent mode: the drift-detection pods run inside simulated clusters).
	checkDrift := os.Getenv("GM_DRIFT") != "0"
	res := &GitOpsMaxResult{Tool: tool.name, Version: tool.version(t), Clusters: total, Shards: shards, Config: tool.config(),
		Variant: os.Getenv("GM_VARIANT"), DriftChecked: checkDrift, PodinfoChart: maxChart, Started: time.Now().UTC(), Load: loadFromEnv()}
	defer writeGitOpsMax(t, res)
	logf := func(format string, a ...any) {
		line := fmt.Sprintf(format, a...)
		res.Timeline = append(res.Timeline, line)
		t.Log(line)
	}

	existing, err := admin.AllCredentials(tool.prefix + "-")
	if err != nil {
		t.Fatal(err)
	}
	if len(existing) > total {
		t.Fatalf("%d %s clusters exist, more than GM_TOTAL=%d (stages only grow)", len(existing), tool.prefix, total)
	}
	start := time.Now()
	res.NewClusters = total - len(existing)
	avail := true
	if res.NewClusters > 0 {
		if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: tool.prefix, Start: len(existing), Count: res.NewClusters,
			Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
			t.Fatal(err)
		}
	}
	creds, err := admin.AllCredentials(tool.prefix + "-")
	if err != nil || len(creds) != total {
		t.Fatalf("credentials: %v, %d of %d", err, len(creds), total)
	}
	sort.Slice(creds, func(i, j int) bool { return creds[i].Name < creds[j].Name })
	churnStop := func() {}
	if res.Load != nil { // before registration, so the tool finds the clusters already loaded
		res.Load.seed(t, creds[len(existing):])
		var once sync.Once
		stop := res.Load.startChurn(creds)
		churnStop = func() { once.Do(stop) }
		defer churnStop()
	}
	tool.prepare(t)
	tool.register(t, creds[len(existing):], len(existing), shards)
	res.RegisterSeconds = time.Since(start).Seconds()
	logf("registered %d new clusters (total %d, shards %d) in %.1fs", res.NewClusters, total, shards, res.RegisterSeconds)

	// Phase 1: every app deployed according to the tool.
	swap0 := swapUsedMiB()
	var depAt time.Duration
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		n, ok, failed := tool.deployed(t)
		res.Deployed, res.Failed = ok, failed
		el := time.Since(start)
		pods := toolPodState(append([]string{tool.ns}, tool.extraNS...), tool.controller)
		logf("%s apps=%d deployed=%d failed=%d/%d pods=%d notReady=%d restarts=%d oom=%d node=%.0fMiB",
			el.Round(time.Second), n, ok, failed, total, pods.Total, pods.NotReady, pods.Restarts, len(pods.OOMKilled), nodeMem().WorkingSetMiB)
		if ok == total {
			depAt = el
			break
		}
		if reason := machineGuard(sveltosPods{}, swap0); reason != "" {
			res.Notes = "stopped by the machine guard: " + reason
			logf("%s", res.Notes)
			break
		}
		time.Sleep(15 * time.Second)
	}
	res.AllDeployedSecs = depAt.Seconds()

	// Phase 2: podinfo in every simulated cluster (what the tool reports must be true).
	vStart := time.Now()
	var okN atomic.Int64
	var mu sync.Mutex
	var missing []string
	parallel(creds, 64, func(cr apiserver.Credentials) {
		spec, av, err := podinfoReplicas(cr)
		if err == nil && spec == maxReplica && av == maxReplica {
			okN.Add(1)
			return
		}
		mu.Lock()
		if len(missing) < 5 {
			missing = append(missing, fmt.Sprintf("%s(spec=%d avail=%d err=%v)", cr.Name, spec, av, err))
		}
		mu.Unlock()
	})
	res.PodinfoAvailable, res.VerifySeconds = int(okN.Load()), time.Since(vStart).Seconds()
	logf("podinfo available with %d replicas in %d/%d simulated clusters (checked in %.1fs) %v", maxReplica, res.PodinfoAvailable, total, res.VerifySeconds, missing)

	// Phase 3: drift (podinfo scaled to 0) in a sample spread over the fleet and the shards.
	if depAt > 0 && checkDrift {
		sample := envInt("GM_DRIFT_SAMPLE", 12)
		driftTimeout := time.Duration(envInt("GM_DRIFT_TIMEOUT_MIN", 10)) * time.Minute
		var picks []int
		for k := 0; k < sample && k < total; k++ {
			picks = append(picks, min((k*total)/min(sample, total)+k%3, total-1))
		}
		if tool.beforeDrift != nil {
			tool.beforeDrift(t, creds, picks)
		}
		time.Sleep(30 * time.Second) // same settle time as TestSveltosMax after its baseline wait
		results := make([]driftResult, len(picks))
		var wg sync.WaitGroup
		for k, i := range picks {
			wg.Add(1)
			go func(k, i int) {
				defer wg.Done()
				cr := creds[i]
				d := driftResult{Cluster: cr.Name, Shard: strconv.Itoa(i % max(shards, 1))}
				c := simClientFor(cr)
				t0 := time.Now()
				if _, err := c.AppsV1().Deployments(maxAppNS).Patch(ctx, "podinfo", types.MergePatchType, []byte(`{"spec":{"replicas":0}}`), metav1.PatchOptions{}); err != nil {
					results[k] = d
					return
				}
				for time.Since(t0) < driftTimeout {
					if spec, _, err := podinfoReplicas(cr); err == nil && spec == maxReplica {
						d.Reverted, d.Seconds = true, time.Since(t0).Seconds()
						break
					}
					time.Sleep(time.Second)
				}
				results[k] = d
			}(k, i)
		}
		wg.Wait()
		res.Drift = results
		var secs []float64
		for _, d := range results {
			if d.Reverted {
				res.DriftReverted++
				secs = append(secs, d.Seconds)
			}
		}
		sort.Float64s(secs)
		if len(secs) > 0 {
			res.DriftP50Seconds, res.DriftMaxSeconds = secs[len(secs)/2], secs[len(secs)-1]
		}
		logf("drift reverted in %d/%d clusters, p50 %.1fs, max %.1fs", res.DriftReverted, len(results), res.DriftP50Seconds, res.DriftMaxSeconds)
	}

	// Steady state with the load (churn keeps running while sampling).
	if res.Load != nil && depAt > 0 {
		res.Load.soak(t, envInt("GM_LOAD_SOAK_MIN", 3), append([]string{tool.ns}, tool.extraNS...), logf)
	}
	churnStop()

	// Resources.
	res.Pods = toolPodState(append([]string{tool.ns}, tool.extraNS...), tool.controller)
	type kv struct {
		k string
		u Usage
	}
	var all []kv
	for k, u := range containerUsage(t) {
		switch {
		case strings.HasPrefix(k, tool.ns+"/") || hasNSPrefix(k, tool.extraNS):
			res.ToolTotalMiB += u.WorkingSetMiB
			res.ToolCPUCores += u.CPUCores
			all = append(all, kv{k, u})
		case strings.HasPrefix(k, "kwoi-system/"):
			res.KWOIWorkingSetMiB += u.WorkingSetMiB
			res.KWOICPUCores += u.CPUCores
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].u.WorkingSetMiB > all[j].u.WorkingSetMiB })
	for _, e := range all[:min(8, len(all))] {
		res.TopContainers = append(res.TopContainers, fmt.Sprintf("%s %.0f MiB %.2f cores", e.k, e.u.WorkingSetMiB, e.u.CPUCores))
	}
	res.NodeMemory = nodeMem()
	res.SimulatorStats, _ = admin.Stats(true)
	res.SimulatorRequests = simulatorRequests()
	driftOK := !checkDrift || (len(res.Drift) > 0 && res.DriftReverted == len(res.Drift))
	res.Success = depAt > 0 && res.PodinfoAvailable == total && driftOK && len(res.Pods.OOMKilled) == 0
	logf("result: success=%v deployed=%d/%d in %.0fs, podinfo %d/%d, drift %d/%d, %s %d pods %.0f MiB %.2f cores, kwoi %.0f MiB %.2f cores, node %.0f MiB (available %.0f)",
		res.Success, res.Deployed, total, res.AllDeployedSecs, res.PodinfoAvailable, total, res.DriftReverted, len(res.Drift), tool.name,
		res.Pods.Total, res.ToolTotalMiB, res.ToolCPUCores, res.KWOIWorkingSetMiB, res.KWOICPUCores, res.NodeMemory.WorkingSetMiB, res.NodeMemory.AvailableMiB)
	if !res.Success {
		t.Fail()
	}
}

func hasNSPrefix(key string, namespaces []string) bool {
	for _, ns := range namespaces {
		if strings.HasPrefix(key, ns+"/") {
			return true
		}
	}
	return false
}

func writeGitOpsMax(t *testing.T, res *GitOpsMaxResult) {
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "benchmarks", "results")
	}
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.MarshalIndent(res, "", "  ")
	kind := "max"
	if res.Load != nil {
		kind = "load"
	}
	p := filepath.Join(dir, fmt.Sprintf("%s-%s-%s-%d.json", res.Started.Format("20060102T150405Z"), res.Tool, kind, res.Clusters))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Logf("write result: %v", err)
	}
	t.Logf("result written to %s", p)
}
