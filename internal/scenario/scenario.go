// Package scenario runs time-limited failure and latency scenarios on many simulated clusters
// (task 16, SPECIFICATION §25). A scenario applies a fault to the selected clusters (a fault
// profile from task 14/15, an outage, or cluster removal) and reverts it when its duration
// ends: one timer per scenario, nothing per cluster, no polling. State is in memory; a KWOI
// restart ends all scenarios.
package scenario

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kwoi.dev/kwoi/internal/cluster"
)

// Types of scenarios.
const (
	APIUnreachable  = "api-unreachable"  // cluster API answers 503, watches end (Available=false)
	HTTP429         = "http-429"         // requests fail with 429 + Retry-After at Rate
	HTTP500         = "http-500"         // requests fail with 500 at Rate
	HTTP503         = "http-503"         // requests fail with 503 + Retry-After at Rate
	Timeout         = "timeout"          // requests hang and are aborted at Rate
	WatchDisconnect = "watch-disconnect" // open and new watches are cut abruptly at Rate
	ClusterRemoval  = "cluster-removal"  // clusters are deleted; with Recover recreated at the end
	Latency         = "latency"          // every request is delayed by Latency ± Jitter
	// Workload failures (task 17): visible in resource state, not as API errors.
	NodeNotReady     = "node-not-ready"     // Nodes nodes per cluster lose their kubelet
	ImagePullFailure = "image-pull-failure" // pulls of Images (or a Rate of all pulls) fail
	PodFailure       = "pod-failure"        // Rate (default 1) of container starts fail
	// Churn changes objects continuously (UpdatesPerSecond per cluster); it changes no
	// configuration and may overlap with other scenarios.
	Churn = "churn"
)

// Types lists all scenario types.
var Types = []string{APIUnreachable, HTTP429, HTTP500, HTTP503, Timeout, WatchDisconnect, ClusterRemoval, Latency,
	NodeNotReady, ImagePullFailure, PodFailure, Churn}

// DefaultMaxActive bounds the number of concurrently active scenarios.
const DefaultMaxActive = 100

// Spec describes a scenario. Cluster selection: Names, Prefix and Selector filter all
// clusters (all of them when none is set); Clusters then takes "all" (default) or N of the
// candidates, chosen deterministically from Seed.
type Spec struct {
	Type     string   `json:"type"`
	Clusters string   `json:"clusters,omitempty"`
	Names    []string `json:"names,omitempty"`
	Prefix   string   `json:"prefix,omitempty"`
	Selector string   `json:"selector,omitempty"` // label selector, e.g. env=sim,team!=a
	// Rate (0–1] is the share of affected requests or watches for http-*, timeout and
	// watch-disconnect; 0 means 1.
	Rate float64 `json:"rate,omitempty"`
	// Duration until the scenario is reverted; 0 runs until it is stopped.
	Duration metav1.Duration `json:"duration,omitzero"`
	// Seed makes selection and fault decisions reproducible; 0 picks a random seed, which is
	// reported in the Scenario.
	Seed    int64           `json:"seed,omitempty"`
	Latency metav1.Duration `json:"latency,omitzero"`
	Jitter  metav1.Duration `json:"jitter,omitzero"`
	// Recover recreates removed clusters (same name, UID and token, fresh state) at the end.
	Recover bool `json:"recover,omitempty"`
	// Nodes is the number of unreachable nodes per cluster for node-not-ready (default 1).
	Nodes int `json:"nodes,omitempty"`
	// Images are image patterns (path.Match) whose pulls fail for image-pull-failure; without
	// Images, Rate (default 1) of all pulls fail.
	Images []string `json:"images,omitempty"`
	// UpdatesPerSecond per cluster for churn (fractions allowed).
	UpdatesPerSecond float64 `json:"updatesPerSecond,omitempty"`
	// Object that churn changes: configmap (default), lease or node-status (see ChurnObjects).
	Object string `json:"object,omitempty"`
}

// Scenario is an active scenario.
type Scenario struct {
	ID        string    `json:"id"`
	Spec      Spec      `json:"spec"` // Seed resolved
	Count     int       `json:"count"`
	Targets   []string  `json:"targets,omitempty"` // only in Get/Start answers
	StartedAt time.Time `json:"startedAt"`
	EndsAt    time.Time `json:"endsAt,omitzero"`
	// Churn counters: updates done, failed, and skipped because the server fell behind.
	Updates       int64 `json:"updates,omitempty"`
	UpdateErrors  int64 `json:"updateErrors,omitempty"`
	UpdatesBehind int64 `json:"updatesBehind,omitempty"`
}

// saved is a cluster's state before the scenario touched it.
type saved struct {
	cfg        cluster.Config
	uid, token string
}

type active struct {
	Scenario
	saved map[string]saved
	timer *time.Timer
	churn *churnRun // churn scenarios only
}

// Manager holds active scenarios.
type Manager struct {
	clusters  *cluster.Registry
	log       *slog.Logger
	maxActive int

	churner Churner

	mu        sync.Mutex
	active    map[string]*active
	byCluster map[string]string // cluster name -> scenario ID
	seq       int
	closed    bool
}

// NewManager creates a manager for the cluster registry.
func NewManager(clusters *cluster.Registry, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{clusters: clusters, log: log, maxActive: DefaultMaxActive,
		active: map[string]*active{}, byCluster: map[string]string{}}
}

// Errors returned to API clients as bad requests or conflicts.
var (
	ErrInvalid  = errors.New("invalid scenario")
	ErrConflict = errors.New("scenario conflict")
	ErrNotFound = errors.New("scenario not found")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// validate checks the spec and returns the per-type fault to apply.
func (s *Spec) validate() error {
	switch s.Type {
	case HTTP429, HTTP500, HTTP503, Timeout, WatchDisconnect, ImagePullFailure, PodFailure:
		if s.Rate < 0 || s.Rate > 1 {
			return invalid("rate must be between 0 and 1")
		}
	case APIUnreachable, ClusterRemoval, Latency, NodeNotReady, Churn:
		if s.Rate != 0 {
			return invalid("rate does not apply to %s", s.Type)
		}
	default:
		return invalid("unknown type %q (one of %s)", s.Type, strings.Join(Types, ", "))
	}
	if s.Type == Latency {
		if s.Latency.Duration <= 0 && s.Jitter.Duration <= 0 {
			return invalid("latency needs latency and/or jitter")
		}
	} else if s.Latency.Duration != 0 || s.Jitter.Duration != 0 {
		return invalid("latency and jitter apply only to type latency")
	}
	if s.Latency.Duration < 0 || s.Jitter.Duration < 0 || s.Duration.Duration < 0 {
		return invalid("durations must not be negative")
	}
	if s.Nodes < 0 || (s.Nodes != 0 && s.Type != NodeNotReady) {
		return invalid("nodes applies only to node-not-ready and must be > 0")
	}
	if len(s.Images) > 0 && s.Type != ImagePullFailure {
		return invalid("images applies only to image-pull-failure")
	}
	if s.Type == ImagePullFailure && len(s.Images) > 0 && s.Rate != 0 {
		return invalid("give images or rate, not both")
	}
	if err := (&cluster.WorkloadFaults{FailingImages: s.Images}).Validate(); err != nil {
		return invalid("%v", err)
	}
	if s.Type == Churn {
		if s.UpdatesPerSecond <= 0 || s.UpdatesPerSecond > MaxChurnPerCluster {
			return invalid("churn needs updatesPerSecond in (0, %d] per cluster", MaxChurnPerCluster)
		}
		if s.Object == "" {
			s.Object = ChurnConfigMap
		}
		if !slices.Contains(ChurnObjects, s.Object) {
			return invalid("object %q: one of %s", s.Object, strings.Join(ChurnObjects, ", "))
		}
	} else if s.UpdatesPerSecond != 0 || s.Object != "" {
		return invalid("updatesPerSecond and object apply only to churn")
	}
	if s.Recover && s.Type != ClusterRemoval {
		return invalid("recover applies only to cluster-removal")
	}
	if s.Type == ClusterRemoval && s.Recover && s.Duration.Duration == 0 {
		return invalid("cluster-removal with recover needs a duration")
	}
	if s.Clusters != "" && s.Clusters != "all" {
		if n, err := strconv.Atoi(s.Clusters); err != nil || n <= 0 {
			return invalid("clusters must be a positive number or \"all\", got %q", s.Clusters)
		}
	}
	return nil
}

// workload returns the workload faults for one cluster, keeping unrelated settings of prev.
func (s *Spec) workload(name string, prev *cluster.WorkloadFaults) *cluster.WorkloadFaults {
	w := &cluster.WorkloadFaults{}
	if prev != nil {
		*w = *prev
		w.FailingImages = append([]string(nil), prev.FailingImages...)
	}
	switch s.Type {
	case NodeNotReady:
		w.NotReadyNodes = max(s.Nodes, 1)
	case PodFailure:
		w.PodFailureRate = s.Rate
		if w.PodFailureRate == 0 {
			w.PodFailureRate = 1
		}
	case ImagePullFailure:
		w.Seed = clusterSeed(s.Seed, name)
		if len(s.Images) > 0 {
			w.FailingImages = append(w.FailingImages, s.Images...)
		} else if s.Rate > 0 {
			w.ImagePullFailureRate = s.Rate
		} else {
			w.ImagePullFailureRate = 1
		}
	}
	return w
}

// faults returns the fault profile for one cluster (nil for outage and removal).
func (s *Spec) faults(name string) *cluster.Faults {
	rate := s.Rate
	if rate == 0 {
		rate = 1
	}
	f := &cluster.Faults{Seed: clusterSeed(s.Seed, name)}
	switch s.Type {
	case HTTP429:
		f.ErrorRate, f.ErrorCode = rate, 429
	case HTTP500:
		f.ErrorRate, f.ErrorCode = rate, 500
	case HTTP503:
		f.ErrorRate, f.ErrorCode = rate, 503
	case Timeout:
		f.TimeoutRate = rate
	case WatchDisconnect:
		f.WatchDropRate = rate
	case Latency:
		f.Latency, f.Jitter = s.Latency, s.Jitter
	default:
		return nil
	}
	return f
}

// clusterSeed derives a non-zero per-cluster fault seed from the scenario seed.
func clusterSeed(seed int64, name string) int64 {
	h := fnv.New64a()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(seed))
	_, _ = h.Write(b[:])
	_, _ = h.Write([]byte(name))
	if v := int64(h.Sum64()); v != 0 {
		return v
	}
	return 1
}

// Select returns the target cluster names for the spec, sorted. Same cluster set and seed
// give the same selection.
func Select(all []*cluster.Cluster, s Spec) ([]string, error) {
	var sel labels.Selector
	if s.Selector != "" {
		var err error
		if sel, err = labels.Parse(s.Selector); err != nil {
			return nil, invalid("selector: %v", err)
		}
	}
	names := map[string]bool{}
	for _, n := range s.Names {
		names[n] = true
	}
	var cand []string
	for _, c := range all {
		if len(names) > 0 && !names[c.Name] {
			continue
		}
		if s.Prefix != "" && !strings.HasPrefix(c.Name, s.Prefix) {
			continue
		}
		if sel != nil && !sel.Matches(labels.Set(c.Config().Labels)) {
			continue
		}
		cand = append(cand, c.Name)
	}
	sort.Strings(cand)
	for n := range names {
		if i := sort.SearchStrings(cand, n); i == len(cand) || cand[i] != n {
			if _, ok := find(all, n); !ok {
				return nil, invalid("cluster %q not found", n)
			}
		}
	}
	if len(cand) == 0 {
		return nil, invalid("no clusters match the selection")
	}
	if s.Clusters == "" || s.Clusters == "all" {
		return cand, nil
	}
	n, _ := strconv.Atoi(s.Clusters)
	if n > len(cand) {
		return nil, invalid("clusters %d: only %d clusters match", n, len(cand))
	}
	perm := rand.New(rand.NewSource(s.Seed)).Perm(len(cand))
	out := make([]string, n)
	for i := range out {
		out[i] = cand[perm[i]]
	}
	sort.Strings(out)
	return out, nil
}

func find(all []*cluster.Cluster, name string) (*cluster.Cluster, bool) {
	for _, c := range all {
		if c.Name == name {
			return c, true
		}
	}
	return nil, false
}

// Start validates, selects and applies a scenario.
func (m *Manager) Start(spec Spec) (*Scenario, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	if spec.Seed == 0 {
		spec.Seed = rand.Int63() | 1
	}
	if spec.Clusters == "" {
		spec.Clusters = "all"
	}
	all := m.clusters.List()
	targets, err := Select(all, spec)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, fmt.Errorf("%w: manager stopped", ErrConflict)
	}
	if len(m.active) >= m.maxActive {
		return nil, fmt.Errorf("%w: %d scenarios active (limit %d); stop one first", ErrConflict, len(m.active), m.maxActive)
	}
	if spec.Type == Churn {
		return m.startChurnLocked(spec, targets)
	}
	overlap, first := 0, ""
	for _, n := range targets {
		if id, ok := m.byCluster[n]; ok {
			if overlap == 0 {
				first = fmt.Sprintf("%s (in %s)", n, id)
			}
			overlap++
		}
	}
	if overlap > 0 {
		return nil, fmt.Errorf("%w: %d of %d selected clusters are already in an active scenario, e.g. %s; stop it first",
			ErrConflict, overlap, len(targets), first)
	}

	m.seq++
	a := &active{Scenario: Scenario{ID: fmt.Sprintf("sc-%04d", m.seq), Spec: spec, Count: len(targets), Targets: targets,
		StartedAt: time.Now()}, saved: make(map[string]saved, len(targets))}
	for _, n := range targets {
		if err := m.apply(a, n); err != nil {
			m.revertLocked(a) // undo the clusters already touched
			return nil, err
		}
		m.byCluster[n] = a.ID
	}
	if d := spec.Duration.Duration; d > 0 {
		a.EndsAt = a.StartedAt.Add(d)
		id := a.ID
		a.timer = time.AfterFunc(d, func() { _ = m.Stop(id) })
	}
	m.active[a.ID] = a
	m.log.Info("scenario started", "id", a.ID, "type", spec.Type, "clusters", len(targets), "seed", spec.Seed,
		"duration", spec.Duration.Duration)
	out := a.Scenario
	return &out, nil
}

// apply puts one cluster into the scenario state and remembers how to revert it.
func (m *Manager) apply(a *active, name string) error {
	c, ok := m.clusters.Get(name)
	if !ok {
		return nil // deleted since selection
	}
	sv := saved{cfg: c.Config(), uid: c.UID, token: c.Token()}
	switch a.Spec.Type {
	case ClusterRemoval:
		if err := m.clusters.Delete(name); err != nil && !errors.Is(err, cluster.ErrNotFound) {
			return err
		}
	case APIUnreachable:
		if _, err := m.clusters.Update(name, func(cfg *cluster.Config) error { cfg.Available = false; return nil }); err != nil {
			return err
		}
	case NodeNotReady, ImagePullFailure, PodFailure:
		if _, err := m.clusters.Update(name, func(cfg *cluster.Config) error { cfg.Workload = a.Spec.workload(name, cfg.Workload); return nil }); err != nil {
			return err
		}
	default:
		f := a.Spec.faults(name)
		if _, err := m.clusters.Update(name, func(cfg *cluster.Config) error { cfg.Faults = f; return nil }); err != nil {
			return err
		}
	}
	a.saved[name] = sv
	return nil
}

// Stop reverts and removes a scenario.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.active[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	if a.churn != nil {
		a.churn.stop()
	}
	m.revertLocked(a)
	delete(m.active, id)
	m.log.Info("scenario ended", "id", id, "type", a.Spec.Type, "clusters", a.Count)
	return nil
}

// revertLocked restores every cluster the scenario changed. Clusters deleted or recreated by
// someone else in the meantime are left alone.
func (m *Manager) revertLocked(a *active) {
	for name, sv := range a.saved {
		delete(m.byCluster, name)
		switch a.Spec.Type {
		case ClusterRemoval:
			if a.Spec.Recover {
				if _, err := m.clusters.Recreate(name, sv.cfg, sv.uid, sv.token); err != nil && !errors.Is(err, cluster.ErrExists) {
					m.log.Warn("scenario: recover cluster failed", "id", a.ID, "cluster", name, "err", err)
				}
			}
		case APIUnreachable:
			_, _ = m.clusters.Update(name, func(cfg *cluster.Config) error { cfg.Available = sv.cfg.Available; return nil })
		case NodeNotReady, ImagePullFailure, PodFailure:
			_, _ = m.clusters.Update(name, func(cfg *cluster.Config) error { cfg.Workload = sv.cfg.Workload; return nil })
		default:
			_, _ = m.clusters.Update(name, func(cfg *cluster.Config) error { cfg.Faults = sv.cfg.Faults; return nil })
		}
	}
}

// Get returns a scenario with its target list.
func (m *Manager) Get(id string) (*Scenario, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.active[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	out := a.Scenario
	out.Targets = append([]string(nil), a.Targets...)
	a.churn.counters(&out)
	return &out, nil
}

// List returns active scenarios without target lists, oldest first.
func (m *Manager) List() []Scenario {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Scenario, 0, len(m.active))
	for _, a := range m.active {
		s := a.Scenario
		s.Targets = nil
		a.churn.counters(&s)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Close stops all timers without reverting (the process is shutting down).
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	for _, a := range m.active {
		if a.timer != nil {
			a.timer.Stop()
		}
		if a.churn != nil {
			a.churn.stop()
		}
	}
}

// SavedIdentity is a cluster's identity and configuration before an active scenario changed
// it. Removed marks a cluster the scenario deleted and will recreate (cluster-removal with
// recover); clusters removed for good are not listed.
type SavedIdentity struct {
	Config     cluster.Config
	UID, Token string
	Removed    bool
}

// Saved returns the pre-scenario state of every cluster an active scenario changed, so that
// persisted identities never capture a temporary scenario state.
func (m *Manager) Saved() map[string]SavedIdentity {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]SavedIdentity{}
	for _, a := range m.active {
		for name, sv := range a.saved {
			removed := a.Spec.Type == ClusterRemoval
			if removed && !a.Spec.Recover {
				continue
			}
			out[name] = SavedIdentity{Config: sv.cfg, UID: sv.uid, Token: sv.token, Removed: removed}
		}
	}
	return out
}
