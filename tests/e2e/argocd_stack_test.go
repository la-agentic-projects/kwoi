package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/argocd"
	"kwoi.dev/kwoi/internal/lifecycle"
)

// TestArgoCDStack is a capacity test of the real Argo CD application controller against
// simulated clusters running an infrastructure stack: four ApplicationSets
// (examples/argocd/stack/applicationsets.yaml) deploy podinfo, kube-prometheus-stack,
// external-secrets and cert-manager to every cluster. Clusters are added step by step; per
// step the test waits until every Application is Synced, then keeps sampling through one
// reconciliation cycle and records peak memory of the controller, repo-server and KWOI. It
// stops at the first OOMKilled controller, a step timeout, or when the node runs low on
// memory (emergency stop).
//
//	KWOI_STACK_STEPS          cluster counts, default 10,20,30,50,75,100
//	KWOI_STACK_MEMORY_LIMIT   controller memory limit (e.g. 2Gi), "none" = unlimited (default)
//	KWOI_STACK_SHARDS         controller replicas (default 1)
//	KWOI_STACK_SHARDING       controller sharding algorithm: legacy (default), round-robin,
//	                          consistent-hashing
//	KWOI_STACK_LABEL          result file label (default derived from limit and shards)
//	KWOI_STACK_STEP_TIMEOUT   per step (default 30m); KWOI_STACK_SETTLE (default 3m)
//	KWOI_STACK_MIN_FREE       emergency stop below this node available memory (default 4Gi)
//	KWOI_STACK_APPS           ApplicationSets to deploy: podinfo,kps,eso,cert-manager (default all)
//	KWOI_STACK_LIFECYCLE_RULES  lifecycle rule file for the stack clusters (task 20), e.g.
//	                          examples/lifecycle-rules-prometheus-operator.yaml
//	KWOI_STACK_KEEP=1         keep clusters and Applications after the test
func TestArgoCDStack(t *testing.T) {
	setup(t)
	steps := intList(t, envOr("KWOI_STACK_STEPS", "10,20,30,50,75,100"))
	limit := envOr("KWOI_STACK_MEMORY_LIMIT", "none")
	shards, _ := strconv.Atoi(envOr("KWOI_STACK_SHARDS", "1"))
	stepTimeout := envDuration(t, "KWOI_STACK_STEP_TIMEOUT", 30*time.Minute)
	settle := envDuration(t, "KWOI_STACK_SETTLE", 3*time.Minute)
	minFree := parseMiB(envOr("KWOI_STACK_MIN_FREE", "4Gi"))
	label := envOr("KWOI_STACK_LABEL", fmt.Sprintf("limit-%s-shards-%d-%s", strings.ToLower(limit), shards, envOr("KWOI_STACK_SHARDING", "legacy")))

	cleanupStack(t)
	sharding := envOr("KWOI_STACK_SHARDING", "legacy")
	configureController(t, limit, shards, sharding)
	apps := strings.Split(envOr("KWOI_STACK_APPS", "podinfo,kps,eso,cert-manager"), ",")
	kubectl(t, "apply", "-f", filepath.Join("..", "..", "examples", "argocd", "stack", "applicationsets.yaml"))
	selected := map[string]bool{}
	for _, a := range apps {
		selected["stack-"+strings.TrimSpace(a)] = true
	}
	for _, n := range stackAppSets {
		if !selected[n] {
			_ = mgmtDyn.Resource(appSetGVR).Namespace(argoNS).Delete(ctx, n, metav1.DeleteOptions{})
		}
	}
	if os.Getenv("KWOI_STACK_KEEP") != "1" {
		t.Cleanup(func() { cleanupStack(t) })
	}

	run := &StackRun{Label: label, MemoryLimit: limit, Shards: shards, Sharding: sharding, ArgoCDVersion: argoVersion(t), Started: time.Now().UTC(),
		Charts: "podinfo 7.1.0, kube-prometheus-stack 96.9.1, external-secrets 3.0.0, cert-manager v1.22.0", Apps: apps}
	defer writeStackRun(t, run)
	baseRestarts := controllerRestarts(t)
	prev := 0
	for _, n := range steps {
		st := &StackStep{Clusters: n, Applications: len(apps) * n, Started: time.Now().UTC()}
		run.Steps = append(run.Steps, st)
		t.Logf("step %d clusters: registering %d new clusters", n, n-prev)
		registerStackClusters(t, prev, n)
		prev = n

		peak := newPeakSampler(t)
		stopReason := ""
		deadline := time.Now().Add(stepTimeout)
		for {
			time.Sleep(20 * time.Second)
			peak.sample()
			cnt := countStackApps(t)
			st.Synced, st.Healthy, st.Progressing, st.Generated = cnt.synced, cnt.healthy, cnt.progressing, cnt.total
			if oom, restarts := controllerOOM(t, baseRestarts); restarts > 0 {
				st.ControllerRestarts, st.OOMKilled = restarts, oom
				stopReason = fmt.Sprintf("controller restarted %d times (OOMKilled=%v)", restarts, oom)
				break
			}
			if peak.minAvailableMiB > 0 && peak.minAvailableMiB < minFree {
				stopReason = fmt.Sprintf("emergency stop: node available memory %.0f MiB < %.0f MiB", peak.minAvailableMiB, minFree)
				break
			}
			if cnt.total == st.Applications && cnt.synced == st.Applications {
				st.AllSyncedSeconds = time.Since(st.Started).Seconds()
				break
			}
			if time.Now().After(deadline) {
				stopReason = fmt.Sprintf("timeout: %d/%d synced after %s", cnt.synced, st.Applications, stepTimeout)
				break
			}
			t.Logf("  %d clusters: %d/%d generated, %d synced, %d healthy; controller peak %.0f MiB, node available %.0f MiB",
				n, cnt.total, st.Applications, cnt.synced, cnt.healthy, peak.controllerMiB(), peak.minAvailableMiB)
		}
		if stopReason == "" {
			// Keep sampling through a full reconciliation cycle (timeout.reconciliation 120s + jitter).
			end := time.Now().Add(settle)
			for time.Now().Before(end) {
				time.Sleep(15 * time.Second)
				peak.sample()
				if oom, restarts := controllerOOM(t, baseRestarts); restarts > 0 {
					st.ControllerRestarts, st.OOMKilled = restarts, oom
					stopReason = fmt.Sprintf("controller restarted %d times during settle (OOMKilled=%v)", restarts, oom)
					break
				}
			}
			cnt := countStackApps(t)
			st.Synced, st.Healthy, st.Progressing = cnt.synced, cnt.healthy, cnt.progressing
		}
		peak.fill(st)
		st.SimulatorStats, _ = admin.Stats(true)
		st.Success = stopReason == ""
		st.StopReason = stopReason
		t.Logf("step %d clusters: synced %d/%d in %.0fs, healthy %d, controller peak %.0f MiB (per shard max %.0f), repo-server %.0f MiB, KWOI %.0f MiB, node available min %.0f MiB %s",
			n, st.Synced, st.Applications, st.AllSyncedSeconds, st.Healthy, st.ControllerPeakMiB, st.ControllerShardPeakMiB, st.RepoServerPeakMiB,
			st.KWOIPeakMiB, st.NodeAvailableMinMiB, stopReason)
		if stopReason != "" {
			run.StopReason = fmt.Sprintf("at %d clusters: %s", n, stopReason)
			return
		}
	}
}

// StackRun is the result of one TestArgoCDStack run.
type StackRun struct {
	Label         string       `json:"label"`
	MemoryLimit   string       `json:"controllerMemoryLimit"`
	Shards        int          `json:"controllerShards"`
	Sharding      string       `json:"shardingAlgorithm"`
	ArgoCDVersion string       `json:"argocdVersion"`
	Charts        string       `json:"charts"`
	Apps          []string     `json:"apps"`
	Started       time.Time    `json:"started"`
	StopReason    string       `json:"stopReason,omitempty"`
	Steps         []*StackStep `json:"steps"`
}

// StackStep is one cluster-count step.
type StackStep struct {
	Clusters               int              `json:"clusters"`
	Applications           int              `json:"applications"`
	Started                time.Time        `json:"started"`
	Generated              int              `json:"generated"`
	Synced                 int              `json:"synced"`
	Healthy                int              `json:"healthy"`
	Progressing            int              `json:"progressing"`
	AllSyncedSeconds       float64          `json:"allSyncedSeconds"`
	ControllerPeakMiB      float64          `json:"controllerPeakMiB"`      // sum over shards
	ControllerShardPeakMiB float64          `json:"controllerShardPeakMiB"` // largest single shard
	ControllerCPUPeak      float64          `json:"controllerCpuPeakCores"`
	RepoServerPeakMiB      float64          `json:"repoServerPeakMiB"`
	KWOIPeakMiB            float64          `json:"kwoiPeakMiB"`
	KWOICPUPeak            float64          `json:"kwoiCpuPeakCores"`
	NodeAvailableMinMiB    float64          `json:"nodeAvailableMinMiB"`
	ControllerRestarts     int              `json:"controllerRestarts"`
	OOMKilled              bool             `json:"oomKilled"`
	SimulatorStats         *apiserver.Stats `json:"simulatorStats"`
	Success                bool             `json:"success"`
	StopReason             string           `json:"stopReason,omitempty"`
}

func writeStackRun(t *testing.T, run *StackRun) {
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "benchmarks", "results")
	}
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.MarshalIndent(run, "", "  ")
	p := filepath.Join(dir, fmt.Sprintf("%s-argocd-stack-%s.json", run.Started.Format("20060102T150405Z"), run.Label))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Logf("write result: %v", err)
	}
	t.Logf("result written to %s", p)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envDuration(t *testing.T, k string, def time.Duration) time.Duration {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		t.Fatalf("%s: %v", k, err)
	}
	return d
}

func intList(t *testing.T, s string) []int {
	var out []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil {
			t.Fatalf("invalid step %q", f)
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// parseMiB parses Kubernetes-style sizes (Mi, Gi) into MiB.
func parseMiB(s string) float64 {
	switch {
	case strings.HasSuffix(s, "Gi"):
		f, _ := strconv.ParseFloat(strings.TrimSuffix(s, "Gi"), 64)
		return f * 1024
	case strings.HasSuffix(s, "Mi"):
		f, _ := strconv.ParseFloat(strings.TrimSuffix(s, "Mi"), 64)
		return f
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func argoVersion(t *testing.T) string {
	out := kubectl(t, "-n", argoNS, "get", "sts", "argocd-application-controller", "-o", "jsonpath={.spec.template.spec.containers[0].image}")
	return strings.TrimSpace(out)
}

// configureController sets the controller's memory limit and shard count and waits for the
// rollout. The request equals the limit so the scheduler reserves it.
func configureController(t *testing.T, limit string, shards int, sharding string) {
	res := `{"limits":null,"requests":null}`
	if limit != "none" {
		res = fmt.Sprintf(`{"limits":{"memory":%q},"requests":{"memory":%q}}`, limit, limit)
	}
	// The algorithm goes into argocd-cmd-params-cm (read by the upstream env valueFrom), so a
	// re-applied upstream install stays valid.
	kubectl(t, "-n", argoNS, "patch", "cm", "argocd-cmd-params-cm", "--type", "merge", "-p",
		fmt.Sprintf(`{"data":{"controller.sharding.algorithm":%q}}`, sharding))
	patch := fmt.Sprintf(`{"spec":{"replicas":%d,"template":{"spec":{"containers":[{"name":"argocd-application-controller","resources":%s,"env":[{"name":"ARGOCD_CONTROLLER_REPLICAS","value":"%d"}]}]}}}}`, shards, res, shards)
	kubectl(t, "-n", argoNS, "patch", "sts", "argocd-application-controller", "--type", "strategic", "-p", patch)
	kubectl(t, "-n", argoNS, "rollout", "restart", "sts", "argocd-application-controller")
	kubectl(t, "-n", argoNS, "rollout", "status", "sts", "argocd-application-controller", "--timeout=300s")
}

var stackAppSets = []string{"stack-podinfo", "stack-kps", "stack-eso", "stack-cert-manager"}

var appSetGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applicationsets"}

// cleanupStack removes ApplicationSets, Applications, cluster Secrets and clusters of the test.
func cleanupStack(t *testing.T) {
	for _, n := range stackAppSets {
		_ = mgmtDyn.Resource(appSetGVR).Namespace(argoNS).Delete(ctx, n, metav1.DeleteOptions{})
	}
	l, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).List(ctx, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
	if err == nil {
		for _, it := range l.Items {
			if len(it.GetFinalizers()) > 0 {
				_, _ = mgmtDyn.Resource(appsGVR).Namespace(argoNS).Patch(ctx, it.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
			}
		}
		_ = mgmtDyn.Resource(appsGVR).Namespace(argoNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
	}
	_ = mgmt.CoreV1().Secrets(argoNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true"})
	_, _ = admin.DeleteClusters(false, "stk-")
}

func registerStackClusters(t *testing.T, from, to int) {
	labels := map[string]string{"kwoi.dev/stack": "true"}
	spec := apiserver.ClusterSpec{Labels: labels}
	if f := os.Getenv("KWOI_STACK_LIFECYCLE_RULES"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		rules, err := lifecycle.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		spec.LifecycleRules = &rules
	}
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "stk", Start: from, Count: to - from, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials("stk-")
	if err != nil {
		t.Fatal(err)
	}
	var objs []argocd.Obj
	for _, cr := range creds {
		var i int
		if _, err := fmt.Sscanf(cr.Name, "stk-%d", &i); err == nil && i >= from && i < to {
			objs = append(objs, argocd.ClusterSecret(cr, argoNS, "", labels))
		}
	}
	applyParallel(t, objs)
}

type appCounts struct{ total, synced, healthy, progressing int }

func countStackApps(t *testing.T) appCounts {
	var c appCounts
	opts := metav1.ListOptions{LabelSelector: "kwoi.dev/stack=true", Limit: 500}
	for {
		l, err := mgmtDyn.Resource(appsGVR).Namespace(argoNS).List(ctx, opts)
		if err != nil {
			t.Logf("list applications: %v", err)
			return c
		}
		for _, it := range l.Items {
			c.total++
			st, _ := it.Object["status"].(map[string]any)
			sync, _ := st["sync"].(map[string]any)
			health, _ := st["health"].(map[string]any)
			op, _ := st["operationState"].(map[string]any)
			if sync["status"] == "Synced" && (op == nil || op["phase"] == "Succeeded") {
				c.synced++
			}
			switch health["status"] {
			case "Healthy":
				c.healthy++
			case "Progressing":
				c.progressing++
			}
		}
		if l.GetContinue() == "" {
			return c
		}
		opts.Continue = l.GetContinue()
	}
}

func controllerRestarts(t *testing.T) int {
	_, n := controllerOOM(t, 0)
	return n
}

// controllerOOM returns whether a controller container was OOMKilled and the number of
// restarts beyond base.
func controllerOOM(t *testing.T, base int) (bool, int) {
	pods, err := mgmt.CoreV1().Pods(argoNS).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=argocd-application-controller"})
	if err != nil {
		return false, 0
	}
	oom, restarts := false, 0
	for _, p := range pods.Items {
		for _, cs := range p.Status.ContainerStatuses {
			restarts += int(cs.RestartCount)
			if term := cs.LastTerminationState.Terminated; term != nil && term.Reason == "OOMKilled" {
				oom = true
			}
			if term := cs.State.Terminated; term != nil && term.Reason == "OOMKilled" {
				oom = true
			}
		}
	}
	return oom, restarts - base
}

// peakSampler tracks peak container usage and the minimum node available memory.
type peakSampler struct {
	t               *testing.T
	mu              sync.Mutex
	shard           map[string]float64 // controller pod -> peak MiB
	shardSum        float64
	ctrlCPU         float64
	repo, kwoi      float64
	kwoiCPU         float64
	minAvailableMiB float64
}

func newPeakSampler(t *testing.T) *peakSampler {
	p := &peakSampler{t: t, shard: map[string]float64{}}
	p.sample()
	return p
}

func (p *peakSampler) sample() {
	u := containerUsage(p.t)
	sum, cpu := 0.0, 0.0
	for k, v := range u {
		switch {
		case strings.HasPrefix(k, "argocd/argocd-application-controller-") && strings.HasSuffix(k, "/argocd-application-controller"):
			sum += v.WorkingSetMiB
			cpu += v.CPUCores
			p.shard[k] = max(p.shard[k], v.WorkingSetMiB)
		case strings.HasPrefix(k, "argocd/argocd-repo-server-") && strings.HasSuffix(k, "/argocd-repo-server"):
			p.repo = max(p.repo, v.WorkingSetMiB)
		case strings.HasPrefix(k, "kwoi-system/") && strings.HasSuffix(k, "/kwoi"):
			p.kwoi = max(p.kwoi, v.WorkingSetMiB)
			p.kwoiCPU = max(p.kwoiCPU, v.CPUCores)
		}
	}
	p.shardSum = max(p.shardSum, sum)
	p.ctrlCPU = max(p.ctrlCPU, cpu)
	if avail := nodeAvailableMiB(p.t); avail > 0 && (p.minAvailableMiB == 0 || avail < p.minAvailableMiB) {
		p.minAvailableMiB = avail
	}
}

func (p *peakSampler) controllerMiB() float64 { return p.shardSum }

func (p *peakSampler) fill(st *StackStep) {
	st.ControllerPeakMiB, st.ControllerCPUPeak = p.shardSum, p.ctrlCPU
	for _, v := range p.shard {
		st.ControllerShardPeakMiB = max(st.ControllerShardPeakMiB, v)
	}
	st.RepoServerPeakMiB, st.KWOIPeakMiB, st.KWOICPUPeak, st.NodeAvailableMinMiB = p.repo, p.kwoi, p.kwoiCPU, p.minAvailableMiB
}

// nodeAvailableMiB reads the management node's available memory from the kubelet summary.
func nodeAvailableMiB(t *testing.T) float64 {
	nodes, err := mgmt.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil || len(nodes.Items) == 0 {
		return 0
	}
	raw, err := mgmt.CoreV1().RESTClient().Get().AbsPath("/api/v1/nodes/" + nodes.Items[0].Name + "/proxy/stats/summary").DoRaw(ctx)
	if err != nil {
		return 0
	}
	var sum struct {
		Node struct {
			Memory struct {
				AvailableBytes float64 `json:"availableBytes"`
			} `json:"memory"`
		} `json:"node"`
	}
	_ = json.Unmarshal(raw, &sum)
	return sum.Node.Memory.AvailableBytes / (1 << 20)
}
