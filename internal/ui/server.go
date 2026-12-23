package ui

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
)

//go:embed static
var static embed.FS

// MapCells is the maximum number of cells of the fleet map; with more clusters, each cell
// stands for several clusters and shows the worst status among them.
const MapCells = 400

// Options configure the UI server.
type Options struct {
	Listen    string // e.g. 127.0.0.1:6480
	Version   string
	APIServer string // the simulator's API base URL, shown in the header
	Clusters  *cluster.Registry
	Scenarios ScenarioSource
	// QueueDepth reports the simulation queue (optional).
	QueueDepth func() int
}

// Server is the UI's HTTP server: a separate listener, plain HTTP, meant for loopback.
type Server struct {
	opts    Options
	agg     *aggregator
	started time.Time
	ln      net.Listener
	http    *http.Server
}

// New creates the server; Start binds the listener.
func New(o Options) *Server {
	return &Server{opts: o, agg: newAggregator(o.Clusters, o.Scenarios), started: time.Now()}
}

// Start listens and serves in the background.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.opts.Listen)
	if err != nil {
		return err
	}
	s.ln = ln
	s.http = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.http.Serve(ln) }()
	return nil
}

// URL is the address to open in a browser.
func (s *Server) URL() string {
	a := s.ln.Addr().(*net.TCPAddr)
	host := a.IP.String()
	if a.IP.IsUnspecified() {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(a.Port))
}

// Loopback reports whether the listener accepts connections from this machine only.
func (s *Server) Loopback() bool { return s.ln.Addr().(*net.TCPAddr).IP.IsLoopback() }

// Shutdown stops the server and drops cached data.
func (s *Server) Shutdown(ctx context.Context) error {
	s.agg.stop()
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

// Handler serves the page and its read-only JSON API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(static, "static")
	mux.Handle("GET /", http.FileServerFS(sub))
	mux.HandleFunc("GET /api/summary", s.summary)
	mux.HandleFunc("GET /api/clusters", s.list)
	mux.HandleFunc("GET /api/clusters/{name}", s.detail)
	return s.guard(mux)
}

// guard allows only GET/HEAD and, on a loopback listener, only loopback Host headers, so a web
// page cannot read the UI through DNS rebinding.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "read-only", http.StatusMethodNotAllowed)
			return
		}
		if s.ln != nil && s.Loopback() && !loopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = hostport
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// ---- summary ----

type statusCounts struct {
	Total    int `json:"total"`
	Healthy  int `json:"healthy"`
	Degraded int `json:"degraded"`
	Faults   int `json:"faults"`
	Scenario int `json:"scenario"`
	Outage   int `json:"outage"`
}

func (c *statusCounts) add(status string) {
	c.Total++
	switch status {
	case StatusHealthy:
		c.Healthy++
	case StatusDegraded:
		c.Degraded++
	case StatusFaults:
		c.Faults++
	case StatusScenario:
		c.Scenario++
	case StatusOutage:
		c.Outage++
	}
}

type summaryResponse struct {
	GeneratedAt   time.Time      `json:"generatedAt"`
	Version       string         `json:"version"`
	APIServer     string         `json:"apiServer"`
	UptimeSeconds int64          `json:"uptimeSeconds"`
	Clusters      statusCounts   `json:"clusters"`
	Counts        Counts         `json:"counts"`
	Scenarios     []ScenarioInfo `json:"scenarios"`
	Process       processInfo    `json:"process"`
	Map           fleetMap       `json:"map"`
}

type processInfo struct {
	HeapInuseBytes uint64 `json:"heapInuseBytes"`
	Watches        int    `json:"watches"`
	Queue          int    `json:"queue"`
	Goroutines     int    `json:"goroutines"`
}

type fleetMap struct {
	ClustersPerCell int      `json:"clustersPerCell"`
	Cells           []string `json:"cells"` // worst status per cell, clusters in name order
	// Share is the percentage (0–100) of a cell's clusters that are not healthy, so a few
	// affected clusters spread over the fleet do not paint every cell.
	Share []int `json:"share"`
}

func (s *Server) summary(w http.ResponseWriter, _ *http.Request) {
	snap := s.agg.get()
	out := summaryResponse{GeneratedAt: snap.at, Version: s.opts.Version, APIServer: s.opts.APIServer,
		UptimeSeconds: int64(time.Since(s.started).Seconds()), Scenarios: []ScenarioInfo{}}
	for _, st := range snap.clusters {
		out.Clusters.add(st.status)
		out.Counts.add(st.counts)
	}
	if s.opts.Scenarios != nil {
		out.Scenarios = append(out.Scenarios, s.opts.Scenarios.Active()...)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	out.Process = processInfo{HeapInuseBytes: ms.HeapInuse, Watches: int(metrics.Gauge(metrics.WatchConnections)), Goroutines: runtime.NumGoroutine()}
	if s.opts.QueueDepth != nil {
		out.Process.Queue = s.opts.QueueDepth()
	}
	out.Map = buildMap(snap.clusters)
	writeJSON(w, out)
}

func buildMap(states []*clusterState) fleetMap {
	n := len(states)
	cells := min(n, MapCells)
	m := fleetMap{ClustersPerCell: 1, Cells: make([]string, cells), Share: make([]int, cells)}
	if cells == 0 {
		return m
	}
	m.ClustersPerCell = (n + cells - 1) / cells
	for i := range cells {
		worst, bad := StatusHealthy, 0
		part := states[i*n/cells : (i+1)*n/cells]
		for _, st := range part {
			if statusRank[st.status] < statusRank[worst] {
				worst = st.status
			}
			if st.status != StatusHealthy {
				bad++
			}
		}
		m.Cells[i] = worst
		m.Share[i] = (100*bad + len(part) - 1) / len(part)
	}
	return m
}

// ---- cluster list ----

type clusterRow struct {
	Name       string            `json:"name"`
	Labels     map[string]string `json:"labels,omitempty"`
	Status     string            `json:"status"`
	StatusText string            `json:"statusText"`
	Counts     Counts            `json:"counts"`
	CreatedAt  time.Time         `json:"createdAt"`
}

type listResponse struct {
	Total  int          `json:"total"`
	Filter statusCounts `json:"filter"` // counts of the clusters matching the query, by status
	Offset int          `json:"offset"`
	Items  []clusterRow `json:"items"`
}

func row(st *clusterState) clusterRow {
	return clusterRow{Name: st.c.Name, Labels: st.c.Config().Labels, Status: st.status, StatusText: st.statusText,
		Counts: st.counts, CreatedAt: st.c.CreatedAt}
}

// matches implements the search box: words are name substrings, key=value words label matches.
func matches(st *clusterState, words []string) bool {
	for _, w := range words {
		if k, v, ok := strings.Cut(w, "="); ok {
			if st.c.Config().Labels[k] != v {
				return false
			}
		} else if !strings.Contains(st.c.Name, w) {
			return false
		}
	}
	return true
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset = max(offset, 0)
	status := q.Get("status") // "", outage, faults (manual and scenario), degraded
	words := strings.Fields(q.Get("q"))
	snap := s.agg.get()
	var hits []*clusterState
	out := listResponse{Offset: offset, Items: []clusterRow{}}
	for _, st := range snap.clusters {
		if !matches(st, words) {
			continue
		}
		out.Filter.add(st.status)
		switch status {
		case "":
		case StatusFaults:
			if st.status != StatusFaults && st.status != StatusScenario {
				continue
			}
		default:
			if st.status != status {
				continue
			}
		}
		hits = append(hits, st)
	}
	sort.SliceStable(hits, func(i, j int) bool { return statusRank[hits[i].status] < statusRank[hits[j].status] })
	out.Total = len(hits)
	for _, st := range hits[min(offset, len(hits)):min(offset+limit, len(hits))] {
		out.Items = append(out.Items, row(st))
	}
	writeJSON(w, out)
}

// ---- cluster detail ----

type detailResponse struct {
	clusterRow
	UID               string                  `json:"uid"`
	KubernetesVersion string                  `json:"kubernetesVersion"`
	Available         bool                    `json:"available"`
	Faults            *cluster.Faults         `json:"faults,omitempty"`
	Workload          *cluster.WorkloadFaults `json:"workload,omitempty"`
	Deployments       []deploymentRow         `json:"deployments"`
	Nodes             []nodeRow               `json:"nodes"`
	Events            []eventRow              `json:"events"`
	Truncated         bool                    `json:"truncated,omitempty"`
}

type deploymentRow struct {
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	Ready     int32     `json:"ready"`
	Replicas  int32     `json:"replicas"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"createdAt"`
}

type nodeRow struct {
	Name      string    `json:"name"`
	Ready     bool      `json:"ready"`
	Pods      int       `json:"pods"`
	CPU       string    `json:"cpu"`
	Memory    string    `json:"memory"`
	CreatedAt time.Time `json:"createdAt"`
}

type eventRow struct {
	Message string    `json:"message"`
	Reason  string    `json:"reason"`
	Object  string    `json:"object"`
	Time    time.Time `json:"time"`
}

// detailLimit caps each list of the detail view.
const detailLimit = 200

func (s *Server) detail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	c, ok := s.opts.Clusters.Get(name)
	if !ok {
		http.Error(w, "cluster not found", http.StatusNotFound)
		return
	}
	var st *clusterState
	for _, x := range s.agg.get().clusters {
		if x.c == c {
			st = x
			break
		}
	}
	if st == nil { // created after the snapshot
		st = &clusterState{c: c, counts: countCluster(c)}
		st.status, st.statusText = classify(c, st.counts, "")
	}
	cfg := c.Config()
	out := detailResponse{clusterRow: row(st), UID: c.UID, KubernetesVersion: cfg.KubernetesVersion, Available: cfg.Available,
		Faults: cfg.Faults, Workload: cfg.Workload, Deployments: []deploymentRow{}, Nodes: []nodeRow{}, Events: []eventRow{}}
	podsOnNode := map[string]int{}
	each(c, gvrPods, func(p *podDoc) { podsOnNode[p.Spec.NodeName]++ })
	each(c, gvrNodes, func(d *nodeDoc) {
		out.Nodes = append(out.Nodes, nodeRow{Name: d.Metadata.Name, Ready: d.ready(), Pods: podsOnNode[d.Metadata.Name],
			CPU: d.Status.Capacity["cpu"], Memory: d.Status.Capacity["memory"], CreatedAt: d.Metadata.CreationTimestamp})
	})
	each(c, gvrDeployments, func(d *deploymentDoc) {
		img := ""
		if cs := d.Spec.Template.Spec.Containers; len(cs) > 0 {
			img = cs[0].Image
		}
		out.Deployments = append(out.Deployments, deploymentRow{Name: d.Metadata.Name, Namespace: d.Metadata.Namespace,
			Ready: d.Status.AvailableReplicas, Replicas: d.replicas(), Image: img, CreatedAt: d.Metadata.CreationTimestamp})
	})
	each(c, gvrEvents, func(e *eventDoc) {
		out.Events = append(out.Events, eventRow{Message: e.Message, Reason: e.Reason,
			Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name, Time: e.time()})
	})
	sort.Slice(out.Events, func(i, j int) bool { return out.Events[i].Time.After(out.Events[j].Time) })
	out.Events = out.Events[:min(len(out.Events), 10)]
	if len(out.Nodes) > detailLimit || len(out.Deployments) > detailLimit {
		out.Truncated = true
		out.Nodes = out.Nodes[:min(len(out.Nodes), detailLimit)]
		out.Deployments = out.Deployments[:min(len(out.Deployments), detailLimit)]
	}
	writeJSON(w, out)
}

type eventDoc struct {
	Message        string `json:"message"`
	Reason         string `json:"reason"`
	InvolvedObject struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"involvedObject"`
	LastTimestamp time.Time `json:"lastTimestamp"`
	EventTime     time.Time `json:"eventTime"`
	Metadata      meta      `json:"metadata"`
}

func (e *eventDoc) time() time.Time {
	for _, t := range []time.Time{e.LastTimestamp, e.EventTime, e.Metadata.CreationTimestamp} {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}
