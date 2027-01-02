package scenario

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"kwoi.dev/kwoi/internal/cluster"
)

// Churn: continuous changes in running clusters, like the status updates, heartbeats and
// operator writes of real clusters, so the watch and reconcile load of a management plane
// can be measured. One goroutine per scenario drives all its clusters; nothing runs per
// cluster, and idle clusters outside a churn scenario stay idle.

// Objects that churn can change.
const (
	ChurnConfigMap  = "configmap"   // ConfigMap kube-system/kwoi-churn (a type management planes watch)
	ChurnLease      = "lease"       // node Leases in kube-node-lease, renewed like kubelet heartbeats
	ChurnNodeStatus = "node-status" // Ready condition heartbeat of the nodes, like kubelet status reports
)

// ChurnObjects lists the churn objects.
var ChurnObjects = []string{ChurnConfigMap, ChurnLease, ChurnNodeStatus}

// MaxChurnPerCluster bounds updates per second per cluster; MaxChurnTotal bounds one scenario.
const (
	MaxChurnPerCluster = 100
	MaxChurnTotal      = 50000
)

// Churner performs one update of object in cluster c; seq numbers the update (it picks the
// node for lease and node-status).
type Churner interface {
	Churn(c *cluster.Cluster, object string, seq int64) error
}

// SetChurner connects the simulation engine (before scenarios start).
func (m *Manager) SetChurner(c Churner) { m.churner = c }

type churnRun struct {
	done, exited       chan struct{}
	once               sync.Once
	ok, failed, behind atomic.Int64
}

func (r *churnRun) stop() {
	r.once.Do(func() { close(r.done) })
	<-r.exited
}

// counters copies the counters into s (nil-safe for other scenario types).
func (r *churnRun) counters(s *Scenario) {
	if r == nil {
		return
	}
	s.Updates, s.UpdateErrors, s.UpdatesBehind = r.ok.Load(), r.failed.Load(), r.behind.Load()
}

// startChurnLocked starts a churn scenario; m.mu is held. Churn changes no cluster
// configuration, so it neither blocks nor is blocked by other scenarios on the same clusters.
func (m *Manager) startChurnLocked(spec Spec, targets []string) (*Scenario, error) {
	if m.churner == nil {
		return nil, fmt.Errorf("%w: churn is not available", ErrConflict)
	}
	total := spec.UpdatesPerSecond * float64(len(targets))
	if total > MaxChurnTotal {
		return nil, invalid("%.0f updates per second in total (%d clusters × %g): the limit is %d", total, len(targets), spec.UpdatesPerSecond, MaxChurnTotal)
	}
	m.seq++
	a := &active{Scenario: Scenario{ID: fmt.Sprintf("sc-%04d", m.seq), Spec: spec, Count: len(targets), Targets: targets,
		StartedAt: time.Now()}, saved: map[string]saved{}}
	a.churn = &churnRun{done: make(chan struct{}), exited: make(chan struct{})}
	go m.runChurn(a.churn, spec.Object, targets, total)
	if d := spec.Duration.Duration; d > 0 {
		a.EndsAt = a.StartedAt.Add(d)
		id := a.ID
		a.timer = time.AfterFunc(d, func() { _ = m.Stop(id) })
	}
	m.active[a.ID] = a
	m.log.Info("scenario started", "id", a.ID, "type", spec.Type, "clusters", len(targets), "updatesPerSecond", total,
		"object", spec.Object, "duration", spec.Duration.Duration)
	out := a.Scenario
	return &out, nil
}

// runChurn spreads total updates per second evenly over the targets (round-robin) in ticks of
// 10 ms. Updates the server cannot keep up with are counted as behind and dropped, so the load
// never piles up.
func (m *Manager) runChurn(r *churnRun, object string, targets []string, total float64) {
	defer close(r.exited)
	const tick = 10 * time.Millisecond
	t := time.NewTicker(tick)
	defer t.Stop()
	perTick := total * tick.Seconds()
	var due float64
	var seq int64
	next := 0
	for {
		select {
		case <-r.done:
			return
		case <-t.C:
		}
		due += perTick
		deadline := time.Now().Add(tick)
		for due >= 1 {
			if time.Now().After(deadline) {
				r.behind.Add(int64(due))
				due = 0
				break
			}
			due--
			name := targets[next]
			next = (next + 1) % len(targets)
			c, ok := m.clusters.Get(name)
			if !ok || !c.Available() {
				r.failed.Add(1)
				continue
			}
			seq++
			if err := m.churner.Churn(c, object, seq/int64(len(targets))); err != nil {
				r.failed.Add(1)
				continue
			}
			r.ok.Add(1)
		}
	}
}
