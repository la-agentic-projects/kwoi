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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Sveltos agent-grouping study (scripts/sveltos-max.sh stage, docs/benchmarks/sveltos-agent-grouping.md).
const (
	maxNS      = "sveltos-max"
	maxProfile = "podinfo"
	maxLabel   = "kwoi.dev/sveltos-max"
	maxPrefix  = "svm"
	maxAppNS   = "podinfo"
	maxChart   = "7.1.0"
	maxReplica = 2
)

var resourceSummaryGVR = schema.GroupVersionResource{Group: "lib.projectsveltos.io", Version: "v1beta1", Resource: "resourcesummaries"}

// SveltosMaxResult is written to docs/benchmarks/results per stage.
type SveltosMaxResult struct {
	Clusters          int                `json:"clusters"`
	NewClusters       int                `json:"newClusters"`
	Shards            int                `json:"shards"`
	GroupSize         int                `json:"groupSize"`
	SveltosAgent      bool               `json:"sveltosAgent"`
	SveltosVersion    string             `json:"sveltosVersion"`
	PodinfoChart      string             `json:"podinfoChart"`
	Started           time.Time          `json:"started"`
	RegisterSeconds   float64            `json:"registerSeconds"`
	AllReadySeconds   float64            `json:"allClustersReadySeconds"`
	AllProvisionedSec float64            `json:"allProvisionedSeconds"`
	Ready             int                `json:"ready"`
	Provisioned       int                `json:"provisioned"`
	Failed            int                `json:"failed"`
	PodinfoAvailable  int                `json:"podinfoAvailableInSimulatedClusters"`
	VerifySeconds     float64            `json:"verifySeconds"`
	Drift             []driftResult      `json:"drift"`
	DriftReverted     int                `json:"driftReverted"`
	DriftP50Seconds   float64            `json:"driftRevertP50Seconds"`
	DriftMaxSeconds   float64            `json:"driftRevertMaxSeconds"`
	Pods              sveltosPods        `json:"sveltosPods"`
	SveltosTotalMiB   float64            `json:"sveltosTotalWorkingSetMiB"`
	SveltosCPUCores   float64            `json:"sveltosCPUCores"`
	TopContainers     []string           `json:"topContainers"`
	KWOIWorkingSetMiB float64            `json:"kwoiWorkingSetMiB"`
	KWOICPUCores      float64            `json:"kwoiCPUCores"`
	NodeMemory        nodeMemory         `json:"nodeMemory"`
	SimulatorStats    *apiserver.Stats   `json:"simulatorStats"`
	SimulatorRequests map[string]float64 `json:"simulatorRequests"`
	Timeline          []string           `json:"timeline"`
	Success           bool               `json:"success"`
	Notes             string             `json:"notes,omitempty"`
}

type driftResult struct {
	Cluster  string  `json:"cluster"`
	Shard    string  `json:"shard"`
	Reverted bool    `json:"reverted"`
	Seconds  float64 `json:"seconds"`
}

type sveltosPods struct {
	Total          int      `json:"total"`
	NotReady       int      `json:"notReady"`
	Restarts       int      `json:"restarts"`
	OOMKilled      []string `json:"oomKilled,omitempty"`
	AgentGroups    int      `json:"sveltosAgentInstances"`
	DriftGroups    int      `json:"driftDetectionInstances"`
	ShardInstances int      `json:"shardControllerPods"`
}

type nodeMemory struct {
	WorkingSetMiB float64 `json:"workingSetMiB"`
	AvailableMiB  float64 `json:"availableMiB"`
}

func maxShard(i, shards int) string {
	if shards < 1 || i%(shards+1) == 0 {
		return ""
	}
	return fmt.Sprintf("shard-%d", i%(shards+1))
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func sveltosPodState() sveltosPods {
	var s sveltosPods
	l, err := mgmt.CoreV1().Pods(sveltosNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return s
	}
	for _, p := range l.Items {
		s.Total++
		switch {
		case strings.HasPrefix(p.Name, "sveltos-agent-"):
			s.AgentGroups++
		case strings.HasPrefix(p.Name, "drift-detection-"):
			s.DriftGroups++
		case strings.Contains(p.Name, "-shard-"):
			s.ShardInstances++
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

func nodeMem() nodeMemory {
	nodes, err := mgmt.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil || len(nodes.Items) == 0 {
		return nodeMemory{}
	}
	raw, err := mgmt.CoreV1().RESTClient().Get().AbsPath("/api/v1/nodes/" + nodes.Items[0].Name + "/proxy/stats/summary").DoRaw(ctx)
	if err != nil {
		return nodeMemory{}
	}
	var sum struct {
		Node struct {
			Memory struct {
				WorkingSetBytes float64 `json:"workingSetBytes"`
				AvailableBytes  float64 `json:"availableBytes"`
			} `json:"memory"`
		} `json:"node"`
	}
	_ = json.Unmarshal(raw, &sum)
	return nodeMemory{WorkingSetMiB: sum.Node.Memory.WorkingSetBytes / (1 << 20), AvailableMiB: sum.Node.Memory.AvailableBytes / (1 << 20)}
}

// swapUsedMiB returns the host's used swap (macOS; 0 elsewhere).
func swapUsedMiB() float64 {
	out, err := exec.Command("sysctl", "-n", "vm.swapusage").Output()
	if err != nil {
		return 0
	}
	f := strings.Fields(string(out)) // total = 4096.00M  used = 2611.31M  free = ...
	for i := 0; i+2 < len(f); i++ {
		if f[i] == "used" {
			v, _ := strconv.ParseFloat(strings.TrimSuffix(f[i+2], "M"), 64)
			return v
		}
	}
	return 0
}

// machineGuard stops a stage before the machine thrashes: the kind node's memory above
// SVM_MAX_NODE_MIB (40000) or host swap grown by more than SVM_MAX_SWAP_GROWTH_MIB (2048).
func machineGuard(_ sveltosPods, swap0 float64) string {
	if m := nodeMem().WorkingSetMiB; m > float64(envInt("SVM_MAX_NODE_MIB", 40000)) {
		return fmt.Sprintf("kind node memory %.0f MiB", m)
	}
	if g := swapUsedMiB() - swap0; g > float64(envInt("SVM_MAX_SWAP_GROWTH_MIB", 2048)) {
		return fmt.Sprintf("host swap grew by %.0f MiB", g)
	}
	return ""
}

// podinfoReplicas returns spec.replicas and availableReplicas of podinfo in a simulated cluster.
func podinfoReplicas(cr apiserver.Credentials) (spec, avail int32, err error) {
	d, err := simClientFor(cr).AppsV1().Deployments(maxAppNS).Get(ctx, "podinfo", metav1.GetOptions{})
	if err != nil {
		return 0, 0, err
	}
	if d.Spec.Replicas != nil {
		spec = *d.Spec.Replicas
	}
	return spec, d.Status.AvailableReplicas, nil
}

// TestSveltosMax grows the fleet to SVM_TOTAL clusters (existing svm-* clusters are kept),
// registers the new ones with Sveltos and waits until one ClusterProfile has installed the
// podinfo Helm chart (ContinuousWithDriftDetection) in every cluster. It then checks podinfo in
// every simulated cluster, causes drift in a sample of clusters (podinfo scaled to 0) and
// measures how long Sveltos takes to revert it. Clusters are spread round-robin over the default
// controllers and SVM_SHARDS shards.
func TestSveltosMax(t *testing.T) {
	setup(t)
	sveltosInstalled(t)
	total := envInt("SVM_TOTAL", 100)
	shards := envInt("SVM_SHARDS", 2)
	timeout := time.Duration(envInt("SVM_TIMEOUT_MIN", 20+total*15/1000)) * time.Minute
	res := &SveltosMaxResult{Clusters: total, Shards: shards, GroupSize: envInt("SVM_GROUP_SIZE", 0),
		SveltosVersion: sveltosVersion(), PodinfoChart: maxChart, SveltosAgent: os.Getenv("SVM_AGENT") != "0", Started: time.Now().UTC()}
	defer writeSveltosMax(t, res)
	logf := func(format string, a ...any) {
		line := fmt.Sprintf(format, a...)
		res.Timeline = append(res.Timeline, line)
		t.Log(line)
	}

	existing, err := admin.AllCredentials(maxPrefix + "-")
	if err != nil {
		t.Fatal(err)
	}
	if len(existing) > total {
		t.Fatalf("%d svm clusters exist, more than SVM_TOTAL=%d (stages only grow)", len(existing), total)
	}
	start := time.Now()
	res.NewClusters = total - len(existing)
	avail := true
	if res.NewClusters > 0 {
		if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: maxPrefix, Start: len(existing), Count: res.NewClusters,
			Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
			t.Fatal(err)
		}
	}
	creds, err := admin.AllCredentials(maxPrefix + "-")
	if err != nil || len(creds) != total {
		t.Fatalf("credentials: %v, %d of %d", err, len(creds), total)
	}
	sort.Slice(creds, func(i, j int) bool { return creds[i].Name < creds[j].Name })
	registerSveltosClusters(t, maxNS, creds[len(existing):], map[string]string{maxLabel: "true"}, func(i int) map[string]any {
		if s := maxShard(len(existing)+i, shards); s != "" {
			return map[string]any{shardKey: s}
		}
		return nil
	})
	applyU(t, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": maxProfile},
		"spec": map[string]any{
			"clusterSelector": map[string]any{"matchLabels": map[string]any{maxLabel: "true"}},
			"syncMode":        "ContinuousWithDriftDetection",
			"helmCharts": []any{map[string]any{
				"repositoryURL": "https://stefanprodan.github.io/podinfo", "repositoryName": "podinfo",
				"chartName": "podinfo/podinfo", "chartVersion": maxChart,
				"releaseName": "podinfo", "releaseNamespace": maxAppNS, "helmChartAction": "Install",
				"values": fmt.Sprintf("replicaCount: %d\n", maxReplica)}}}})
	res.RegisterSeconds = time.Since(start).Seconds()
	logf("registered %d new clusters (total %d, shards %d) in %.1fs", res.NewClusters, total, shards, res.RegisterSeconds)

	swap0 := swapUsedMiB()
	// Phase 1: every ClusterSummary Provisioned.
	var readyAt, provAt time.Duration
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		r, err1 := sveltosClustersReady(maxNS, maxLabel+"=true")
		n, p, f, err2 := summariesProvisioned(maxNS, maxProfile)
		if err1 != nil || err2 != nil {
			logf("list: %v %v", err1, err2)
			time.Sleep(10 * time.Second)
			continue
		}
		res.Ready, res.Provisioned, res.Failed = r, p, f
		el := time.Since(start)
		if readyAt == 0 && r == total {
			readyAt = el
		}
		if provAt == 0 && p == total {
			provAt = el
		}
		pods := sveltosPodState()
		logf("%s ready=%d summaries=%d provisioned=%d failed=%d/%d pods=%d notReady=%d restarts=%d oom=%d node=%.0fMiB",
			el.Round(time.Second), r, n, p, f, total, pods.Total, pods.NotReady, pods.Restarts, len(pods.OOMKilled), nodeMem().WorkingSetMiB)
		if provAt > 0 {
			break
		}
		if reason := machineGuard(pods, swap0); reason != "" {
			res.Notes = "stopped by the machine guard: " + reason
			logf("%s", res.Notes)
			break
		}
		time.Sleep(15 * time.Second)
	}
	res.AllReadySeconds, res.AllProvisionedSec = readyAt.Seconds(), provAt.Seconds()

	// Phase 2: podinfo in every simulated cluster (what Sveltos reports must be true).
	vStart := time.Now()
	var ok atomic.Int64
	var mu sync.Mutex
	var missing []string
	parallel(creds, 64, func(cr apiserver.Credentials) {
		spec, av, err := podinfoReplicas(cr)
		if err == nil && spec == maxReplica && av == maxReplica {
			ok.Add(1)
			return
		}
		mu.Lock()
		if len(missing) < 5 {
			missing = append(missing, fmt.Sprintf("%s(spec=%d avail=%d err=%v)", cr.Name, spec, av, err))
		}
		mu.Unlock()
	})
	res.PodinfoAvailable, res.VerifySeconds = int(ok.Load()), time.Since(vStart).Seconds()
	logf("podinfo available with %d replicas in %d/%d simulated clusters (checked in %.1fs) %v", maxReplica, res.PodinfoAvailable, total, res.VerifySeconds, missing)

	// Phase 3: drift in a sample spread over the fleet (and so over groups and shards).
	if provAt > 0 {
		sample := envInt("SVM_DRIFT_SAMPLE", 12)
		var picks []int
		for k := 0; k < sample && k < total; k++ {
			picks = append(picks, (k*total)/min(sample, total)+k%3)
		}
		// Drift detection records the deployed state some seconds after Provisioned; a change made
		// before that becomes its baseline and is never reverted (seen at 100 clusters). Wait until
		// every sampled cluster has a ResourceSummary with hashes, then let it settle.
		bStart := time.Now()
		for time.Since(bStart) < 10*time.Minute {
			recorded := 0
			for _, i := range picks {
				rs, err := mgmtDyn.Resource(resourceSummaryGVR).Namespace(maxNS).Get(ctx, maxProfile+"-sveltos-"+creds[min(i, total-1)].Name, metav1.GetOptions{})
				if err == nil {
					if h, _, _ := unstructured.NestedSlice(rs.Object, "status", "helmResourceHashes"); len(h) > 0 {
						recorded++
					}
				}
			}
			if recorded == len(picks) {
				break
			}
			time.Sleep(5 * time.Second)
		}
		time.Sleep(30 * time.Second)
		logf("drift baselines recorded for the sample after %.0fs (+30s settle)", time.Since(bStart).Seconds()-30)
		results := make([]driftResult, len(picks))
		var wg sync.WaitGroup
		for k, i := range picks {
			i = min(i, total-1)
			wg.Add(1)
			go func(k, i int) {
				defer wg.Done()
				cr := creds[i]
				d := driftResult{Cluster: cr.Name, Shard: maxShard(i, shards)}
				c := simClientFor(cr)
				t0 := time.Now()
				if _, err := c.AppsV1().Deployments(maxAppNS).Patch(ctx, "podinfo", types.MergePatchType, []byte(`{"spec":{"replicas":0}}`), metav1.PatchOptions{}); err != nil {
					results[k] = d
					return
				}
				for time.Since(t0) < 10*time.Minute {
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

	// Resources.
	res.Pods = sveltosPodState()
	usage, totalMiB, _ := sveltosUsage(t)
	res.SveltosTotalMiB = totalMiB
	type kv struct {
		k string
		u Usage
	}
	var all []kv
	for k, u := range usage {
		switch {
		case strings.HasPrefix(k, sveltosNamespace+"/"):
			res.SveltosCPUCores += u.CPUCores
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
	res.Success = provAt > 0 && res.PodinfoAvailable == total && res.DriftReverted == len(res.Drift) && len(res.Drift) > 0 && len(res.Pods.OOMKilled) == 0
	logf("result: success=%v provisioned=%d/%d in %.0fs, podinfo %d/%d, drift %d/%d, sveltos %d pods %.0f MiB %.2f cores, kwoi %.0f MiB %.2f cores, node %.0f MiB (available %.0f)",
		res.Success, res.Provisioned, total, res.AllProvisionedSec, res.PodinfoAvailable, total, res.DriftReverted, len(res.Drift),
		res.Pods.Total, res.SveltosTotalMiB, res.SveltosCPUCores, res.KWOIWorkingSetMiB, res.KWOICPUCores, res.NodeMemory.WorkingSetMiB, res.NodeMemory.AvailableMiB)
	if !res.Success {
		t.Fail()
	}
}

func writeSveltosMax(t *testing.T, res *SveltosMaxResult) {
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "benchmarks", "results")
	}
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.MarshalIndent(res, "", "  ")
	p := filepath.Join(dir, fmt.Sprintf("%s-sveltos-max-%d.json", res.Started.Format("20060102T150405Z"), res.Clusters))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Logf("write result: %v", err)
	}
	t.Logf("result written to %s", p)
}
