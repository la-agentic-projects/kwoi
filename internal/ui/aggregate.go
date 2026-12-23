// Package ui serves the read-only web UI of `kwoi serve --ui` (ADR 0025): a fleet overview of
// all simulated clusters and a detail view per cluster. It reads the in-memory stores directly
// and never exposes credentials.
package ui

import (
	"encoding/json"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Status of a cluster, worst first. The fleet map shows the worst status of a cell.
const (
	StatusOutage   = "outage"   // simulated outage (API answers 503)
	StatusScenario = "scenario" // part of an active scenario
	StatusFaults   = "faults"   // manual fault profile (latency, errors, workload faults)
	StatusDegraded = "degraded" // nodes not ready, pods failing or deployments not available
	StatusHealthy  = "healthy"
)

var statusRank = map[string]int{StatusOutage: 0, StatusScenario: 1, StatusFaults: 2, StatusDegraded: 3, StatusHealthy: 4}

var (
	gvrNodes       = schema.GroupVersionResource{Version: "v1", Resource: "nodes"}
	gvrPods        = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	gvrNamespaces  = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	gvrEvents      = schema.GroupVersionResource{Version: "v1", Resource: "events"}
	gvrDeployments = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
)

// Counts are the object counts of one cluster that the UI shows.
type Counts struct {
	Nodes                int `json:"nodes"`
	NodesReady           int `json:"nodesReady"`
	Deployments          int `json:"deployments"`
	DeploymentsAvailable int `json:"deploymentsAvailable"`
	Pods                 int `json:"pods"`
	PodsRunning          int `json:"podsRunning"`
	PodsPending          int `json:"podsPending"`
	PodsSucceeded        int `json:"podsSucceeded"`
	PodsFailed           int `json:"podsFailed"`
	// PodsFailing: failed, or a container waiting in ErrImagePull, ImagePullBackOff,
	// CrashLoopBackOff and the like.
	PodsFailing int `json:"podsFailing"`
	Namespaces  int `json:"namespaces"`
	Objects     int `json:"objects"`
}

func (c *Counts) add(o Counts) {
	c.Nodes += o.Nodes
	c.NodesReady += o.NodesReady
	c.Deployments += o.Deployments
	c.DeploymentsAvailable += o.DeploymentsAvailable
	c.Pods += o.Pods
	c.PodsRunning += o.PodsRunning
	c.PodsPending += o.PodsPending
	c.PodsSucceeded += o.PodsSucceeded
	c.PodsFailed += o.PodsFailed
	c.PodsFailing += o.PodsFailing
	c.Namespaces += o.Namespaces
	c.Objects += o.Objects
}

// clusterState is the cached view of one cluster.
type clusterState struct {
	c          *cluster.Cluster
	rv         uint64 // store resourceVersion the counts were computed at
	counts     Counts
	status     string
	statusText string
}

// snapshot is one consistent view of the fleet, shared by all requests for up to maxAge.
type snapshot struct {
	at        time.Time
	clusters  []*clusterState // sorted by name
	scenarios map[string]string
}

// aggregator computes snapshots. Per-cluster counts are reused while a cluster's store does not
// change, so idle clusters cost one resourceVersion read per refresh. The cache is dropped when
// the UI has not asked for idleDrop, so a closed browser tab leaves no memory behind.
type aggregator struct {
	clusters  *cluster.Registry
	scenarios ScenarioSource
	maxAge    time.Duration
	idleDrop  time.Duration

	mu       sync.Mutex
	cache    map[*cluster.Cluster]*clusterState
	snap     *snapshot
	lastUse  time.Time
	dropTime *time.Timer
}

// ScenarioSource lists active scenarios with their target clusters.
type ScenarioSource interface {
	Active() []ScenarioInfo
}

// ScenarioInfo is an active scenario as the UI shows it.
type ScenarioInfo struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"`
	Count    int       `json:"count"`
	Selector string    `json:"selector,omitempty"`
	EndsAt   time.Time `json:"endsAt,omitzero"`
	Targets  []string  `json:"-"`
}

func newAggregator(clusters *cluster.Registry, sc ScenarioSource) *aggregator {
	return &aggregator{clusters: clusters, scenarios: sc, maxAge: 2 * time.Second, idleDrop: time.Minute}
}

// get returns a snapshot at most maxAge old.
func (a *aggregator) get() *snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.lastUse = now
	if a.dropTime == nil {
		a.dropTime = time.AfterFunc(a.idleDrop, a.dropIfIdle)
	}
	if a.snap != nil && now.Sub(a.snap.at) < a.maxAge {
		return a.snap
	}
	a.snap = a.compute(now)
	return a.snap
}

func (a *aggregator) dropIfIdle() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if idle := time.Since(a.lastUse); idle < a.idleDrop {
		a.dropTime = time.AfterFunc(a.idleDrop-idle, a.dropIfIdle)
		return
	}
	a.cache, a.snap, a.dropTime = nil, nil, nil
}

func (a *aggregator) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dropTime != nil {
		a.dropTime.Stop()
	}
	a.cache, a.snap, a.dropTime = nil, nil, nil
}

func (a *aggregator) compute(now time.Time) *snapshot {
	scen := map[string]string{} // cluster name -> scenario type
	if a.scenarios != nil {
		for _, s := range a.scenarios.Active() {
			for _, t := range s.Targets {
				scen[t] = s.Type
			}
		}
	}
	all := a.clusters.List()
	old := a.cache
	cache := make(map[*cluster.Cluster]*clusterState, len(all))
	states := make([]*clusterState, len(all))
	var stale []*clusterState
	for i, c := range all {
		st := old[c]
		rv := c.Store.ResourceVersion()
		if st == nil || st.rv != rv {
			st = &clusterState{c: c, rv: rv}
			stale = append(stale, st)
		} else {
			cp := *st
			st = &cp
		}
		cache[c], states[i] = st, st
	}
	recount(stale)
	for _, st := range states {
		st.status, st.statusText = classify(st.c, st.counts, scen[st.c.Name])
	}
	sort.Slice(states, func(i, j int) bool { return states[i].c.Name < states[j].c.Name })
	a.cache = cache
	return &snapshot{at: now, clusters: states, scenarios: scen}
}

// recount computes the counts of the given clusters in parallel.
func recount(states []*clusterState) {
	if len(states) == 0 {
		return
	}
	workers := max(1, min(runtime.GOMAXPROCS(0)/2, len(states)))
	ch := make(chan *clusterState)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for st := range ch {
				st.counts = countCluster(st.c)
			}
		}()
	}
	for _, st := range states {
		ch <- st
	}
	close(ch)
	wg.Wait()
}

func classify(c *cluster.Cluster, n Counts, scenario string) (string, string) {
	cfg := c.Config()
	switch {
	case !cfg.Available:
		return StatusOutage, "outage"
	case scenario != "":
		return StatusScenario, scenario
	case cfg.Faults != nil || cfg.Workload != nil:
		return StatusFaults, faultText(cfg)
	case n.Nodes > n.NodesReady:
		return StatusDegraded, "nodes not ready"
	case n.PodsFailing > 0:
		return StatusDegraded, "pods failing"
	case n.Deployments > n.DeploymentsAvailable:
		return StatusDegraded, "deployments progressing"
	}
	return StatusHealthy, "healthy"
}

func faultText(cfg cluster.Config) string {
	var parts []string
	if f := cfg.Faults; f != nil {
		if f.Latency.Duration > 0 {
			parts = append(parts, "latency "+f.Latency.Duration.String())
		}
		if f.ErrorRate > 0 {
			code := f.ErrorCode
			if code == 0 {
				code = 503
			}
			parts = append(parts, "errors "+strconv.Itoa(code))
		}
		if f.TimeoutRate > 0 {
			parts = append(parts, "timeouts")
		}
		if f.WatchDisconnectAfter.Duration > 0 || f.WatchDropRate > 0 {
			parts = append(parts, "watch faults")
		}
	}
	if w := cfg.Workload; w != nil {
		if w.NotReadyNodes > 0 {
			n := strconv.Itoa(w.NotReadyNodes) + " nodes unreachable"
			if w.NotReadyNodes == 1 {
				n = "1 node unreachable"
			}
			parts = append(parts, n)
		}
		if len(w.FailingImages) > 0 || w.ImagePullFailureRate > 0 {
			parts = append(parts, "image pull failures")
		}
		if w.PodFailureRate > 0 {
			parts = append(parts, "pod failures")
		}
	}
	if len(parts) == 0 {
		return "faults"
	}
	return strings.Join(parts, ", ")
}

// Minimal shapes decoded from stored objects (unknown fields are skipped).
type (
	nodeDoc struct {
		Metadata meta `json:"metadata"`
		Status   struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			Capacity map[string]string `json:"capacity"`
		} `json:"status"`
	}
	podDoc struct {
		Metadata meta `json:"metadata"`
		Spec     struct {
			NodeName string `json:"nodeName"`
		} `json:"spec"`
		Status struct {
			Phase             string `json:"phase"`
			ContainerStatuses []struct {
				State struct {
					Waiting *struct {
						Reason string `json:"reason"`
					} `json:"waiting"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
	}
	deploymentDoc struct {
		Metadata meta `json:"metadata"`
		Spec     struct {
			Replicas *int32 `json:"replicas"`
			Template struct {
				Spec struct {
					Containers []struct {
						Image string `json:"image"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			AvailableReplicas int32 `json:"availableReplicas"`
		} `json:"status"`
	}
	meta struct {
		Name              string    `json:"name"`
		Namespace         string    `json:"namespace"`
		CreationTimestamp time.Time `json:"creationTimestamp"`
	}
)

func (n *nodeDoc) ready() bool {
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

func (p *podDoc) failing() bool {
	if p.Status.Phase == "Failed" {
		return true
	}
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && (strings.HasSuffix(w.Reason, "BackOff") || strings.HasPrefix(w.Reason, "Err") || strings.HasSuffix(w.Reason, "Error")) {
			return true
		}
	}
	return false
}

func (d *deploymentDoc) replicas() int32 {
	if d.Spec.Replicas == nil {
		return 1
	}
	return *d.Spec.Replicas
}

// each decodes every object of a resource in a cluster into a fresh T.
func each[T any](c *cluster.Cluster, gvr schema.GroupVersionResource, f func(*T)) {
	res, ok := c.Resources().ByGVR(gvr)
	if !ok {
		return
	}
	l, err := c.Store.List(res.ID, memory.ListOptions{})
	if err != nil {
		return
	}
	for _, o := range l.Items {
		decode(o, f)
	}
}

func decode[T any](o *storage.Object, f func(*T)) {
	var v T
	if o.ReadTemp(func(b []byte) error { return json.Unmarshal(b, &v) }) == nil {
		f(&v)
	}
}

func count(c *cluster.Cluster, gvr schema.GroupVersionResource) int {
	res, ok := c.Resources().ByGVR(gvr)
	if !ok {
		return 0
	}
	l, err := c.Store.List(res.ID, memory.ListOptions{Limit: 1})
	if err != nil {
		return 0
	}
	return len(l.Items) + int(l.Remaining)
}

func countCluster(c *cluster.Cluster) Counts {
	n := Counts{Objects: c.Store.ObjectCount(), Namespaces: count(c, gvrNamespaces)}
	each(c, gvrNodes, func(d *nodeDoc) {
		n.Nodes++
		if d.ready() {
			n.NodesReady++
		}
	})
	each(c, gvrDeployments, func(d *deploymentDoc) {
		n.Deployments++
		if d.Status.AvailableReplicas >= d.replicas() {
			n.DeploymentsAvailable++
		}
	})
	each(c, gvrPods, func(p *podDoc) {
		n.Pods++
		switch p.Status.Phase {
		case "Running":
			n.PodsRunning++
		case "Succeeded":
			n.PodsSucceeded++
		case "Failed":
			n.PodsFailed++
		default:
			n.PodsPending++
		}
		if p.failing() {
			n.PodsFailing++
		}
	})
	return n
}
