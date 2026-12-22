package scenario

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

func newRegistry(t testing.TB, n int) *cluster.Registry {
	t.Helper()
	r := cluster.NewRegistry(resources.DefaultCatalog(), memory.DefaultOptions(), cluster.Config{Nodes: 1, Available: true}, cluster.Hooks{})
	for i := range n {
		cfg := r.Defaults()
		cfg.Labels = map[string]string{"team": []string{"a", "b"}[i%2]}
		if _, err := r.Create(fmt.Sprintf("c-%04d", i), cfg); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func newManager(r *cluster.Registry) *Manager {
	return NewManager(r, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func dur(d time.Duration) metav1.Duration { return metav1.Duration{Duration: d} }

func TestSelect(t *testing.T) {
	all := newRegistry(t, 20).List()
	got, err := Select(all, Spec{Clusters: "5", Seed: 42})
	if err != nil || len(got) != 5 {
		t.Fatalf("got %v, %v", got, err)
	}
	again, _ := Select(all, Spec{Clusters: "5", Seed: 42})
	if !reflect.DeepEqual(got, again) {
		t.Fatalf("same seed, different selection: %v vs %v", got, again)
	}
	other, _ := Select(all, Spec{Clusters: "5", Seed: 43})
	if reflect.DeepEqual(got, other) {
		t.Fatalf("different seeds gave the same selection %v", got)
	}

	if got, _ := Select(all, Spec{Selector: "team=a"}); len(got) != 10 {
		t.Fatalf("selector: %d", len(got))
	}
	if got, _ := Select(all, Spec{Prefix: "c-001"}); len(got) != 10 || got[0] != "c-0010" {
		t.Fatalf("prefix: %v", got)
	}
	if got, _ := Select(all, Spec{Names: []string{"c-0003", "c-0001"}}); !reflect.DeepEqual(got, []string{"c-0001", "c-0003"}) {
		t.Fatalf("names: %v", got)
	}
	for name, s := range map[string]Spec{
		"too many":     {Clusters: "21"},
		"no match":     {Prefix: "zzz"},
		"bad label":    {Selector: "=="},
		"unknown name": {Names: []string{"nope"}},
	} {
		if _, err := Select(all, s); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestValidate(t *testing.T) {
	m := newManager(newRegistry(t, 1))
	for name, s := range map[string]Spec{
		"unknown type":       {Type: "boom"},
		"rate > 1":           {Type: HTTP503, Rate: 2},
		"rate on outage":     {Type: APIUnreachable, Rate: 0.5},
		"latency missing":    {Type: Latency},
		"latency on 503":     {Type: HTTP503, Latency: dur(time.Second)},
		"recover on 503":     {Type: HTTP503, Recover: true},
		"recover no end":     {Type: ClusterRemoval, Recover: true},
		"clusters not count": {Type: HTTP503, Clusters: "ten"},
		"negative duration":  {Type: HTTP503, Duration: dur(-time.Second)},
	} {
		if _, err := m.Start(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestFaultScenarioAppliesAndExpires(t *testing.T) {
	r := newRegistry(t, 10)
	m := newManager(r)
	sc, err := m.Start(Spec{Type: HTTP503, Clusters: "4", Seed: 7, Duration: dur(200 * time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	if sc.Count != 4 || len(sc.Targets) != 4 || sc.Spec.Seed != 7 || sc.EndsAt.IsZero() {
		t.Fatalf("scenario %+v", sc)
	}
	inScenario := map[string]bool{}
	for _, n := range sc.Targets {
		inScenario[n] = true
	}
	for _, c := range r.List() {
		d, ok := c.DecideFault("get")
		if inScenario[c.Name] != (ok && d.ErrorCode == 503) {
			t.Fatalf("%s: in scenario %v, decision %+v %v", c.Name, inScenario[c.Name], d, ok)
		}
	}
	if l := m.List(); len(l) != 1 || l[0].Targets != nil {
		t.Fatalf("list %+v", l)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(m.List()) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(m.List()) != 0 {
		t.Fatal("scenario did not expire")
	}
	for _, c := range r.List() {
		if c.HasFaults() {
			t.Fatalf("%s still has faults after expiry", c.Name)
		}
	}
}

func TestSameSeedSameFaultSequence(t *testing.T) {
	seq := func() []int {
		r := newRegistry(t, 3)
		m := newManager(r)
		if _, err := m.Start(Spec{Type: HTTP500, Rate: 0.5, Seed: 99}); err != nil {
			t.Fatal(err)
		}
		var out []int
		for _, c := range r.List() {
			for range 20 {
				d, _ := c.DecideFault("list")
				out = append(out, d.ErrorCode)
			}
		}
		return out
	}
	a, b := seq(), seq()
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed, different fault sequence")
	}
	if !strings.Contains(fmt.Sprint(a), "500") || !strings.Contains(fmt.Sprint(a), "0") {
		t.Fatalf("rate 0.5 should give a mix: %v", a)
	}
}

func TestOverlapRejectedAndStopRestoresManualFaults(t *testing.T) {
	r := newRegistry(t, 4)
	manual := &cluster.Faults{Latency: dur(time.Second)}
	if _, err := r.Update("c-0000", func(cfg *cluster.Config) error { cfg.Faults = manual; return nil }); err != nil {
		t.Fatal(err)
	}
	m := newManager(r)
	sc, err := m.Start(Spec{Type: Timeout, Names: []string{"c-0000", "c-0001"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(Spec{Type: HTTP429, Clusters: "all"}); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "2 of 4") {
		t.Fatalf("overlap: %v", err)
	}
	// Disjoint clusters are fine.
	if _, err := m.Start(Spec{Type: HTTP429, Names: []string{"c-0002"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop(sc.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := r.Get("c-0000")
	if got := c.Config().Faults; got == nil || got.Latency.Duration != time.Second || got.TimeoutRate != 0 {
		t.Fatalf("manual profile not restored: %+v", got)
	}
	if c1, _ := r.Get("c-0001"); c1.HasFaults() {
		t.Fatal("c-0001 not reverted")
	}
	if err := m.Stop(sc.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second stop: %v", err)
	}
}

func TestAPIUnreachable(t *testing.T) {
	r := newRegistry(t, 2)
	m := newManager(r)
	sc, err := m.Start(Spec{Type: APIUnreachable, Names: []string{"c-0001"}})
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := r.Get("c-0001"); c.Available() {
		t.Fatal("still available")
	}
	if c, _ := r.Get("c-0000"); !c.Available() {
		t.Fatal("other cluster affected")
	}
	_ = m.Stop(sc.ID)
	if c, _ := r.Get("c-0001"); !c.Available() {
		t.Fatal("not restored")
	}
}

func TestClusterRemovalAndRecovery(t *testing.T) {
	r := newRegistry(t, 3)
	before, _ := r.Get("c-0001")
	uid, token, cfg := before.UID, before.Token(), before.Config()
	m := newManager(r)
	sc, err := m.Start(Spec{Type: ClusterRemoval, Names: []string{"c-0001", "c-0002"}, Recover: true, Duration: dur(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get("c-0001"); ok || r.Len() != 1 {
		t.Fatalf("not removed, %d clusters", r.Len())
	}
	// Somebody recreates c-0002 by hand meanwhile: recovery leaves it alone.
	manual, _ := r.Create("c-0002", r.Defaults())
	if err := m.Stop(sc.ID); err != nil {
		t.Fatal(err)
	}
	after, ok := r.Get("c-0001")
	if !ok || after.UID != uid || after.Token() != token || !reflect.DeepEqual(after.Config(), cfg) {
		t.Fatalf("recovered cluster differs: ok=%v uid %s/%s", ok, after.UID, uid)
	}
	if c2, _ := r.Get("c-0002"); c2.UID != manual.UID {
		t.Fatal("manually recreated cluster replaced")
	}

	// Without recover the clusters stay gone.
	sc, _ = m.Start(Spec{Type: ClusterRemoval, Names: []string{"c-0000"}})
	_ = m.Stop(sc.ID)
	if _, ok := r.Get("c-0000"); ok {
		t.Fatal("removed cluster came back without recover")
	}
}

func TestBoundedAndClose(t *testing.T) {
	r := newRegistry(t, 3)
	m := newManager(r)
	m.maxActive = 2
	for i := range 2 {
		if _, err := m.Start(Spec{Type: Latency, Latency: dur(time.Millisecond), Names: []string{fmt.Sprintf("c-%04d", i)}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Start(Spec{Type: Latency, Latency: dur(time.Millisecond), Names: []string{"c-0002"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("limit: %v", err)
	}
	m.Close()
	if _, err := m.Start(Spec{Type: HTTP503, Names: []string{"c-0002"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("after close: %v", err)
	}
}

// Acceptance: a scenario on 1,000 clusters is applied and reverted within 2 s each.
func TestThousandClusterScenarioTiming(t *testing.T) {
	r := newRegistry(t, 1000)
	m := newManager(r)
	for _, typ := range []string{HTTP503, APIUnreachable, ClusterRemoval} {
		spec := Spec{Type: typ, Clusters: "all", Seed: 1}
		if typ == ClusterRemoval {
			spec.Recover, spec.Duration = true, dur(time.Hour)
		}
		start := time.Now()
		sc, err := m.Start(spec)
		if err != nil {
			t.Fatal(err)
		}
		applied := time.Since(start)
		start = time.Now()
		if err := m.Stop(sc.ID); err != nil {
			t.Fatal(err)
		}
		reverted := time.Since(start)
		t.Logf("%s on 1000 clusters: apply %v, revert %v", typ, applied, reverted)
		if applied > 2*time.Second || reverted > 2*time.Second {
			t.Fatalf("%s: apply %v, revert %v (limit 2s each)", typ, applied, reverted)
		}
		if r.Len() != 1000 {
			t.Fatalf("%s: %d clusters after revert", typ, r.Len())
		}
	}
}

func TestWorkloadScenarios(t *testing.T) {
	r := newRegistry(t, 4)
	if _, err := r.Update("c-0000", func(cfg *cluster.Config) error {
		cfg.Workload = &cluster.WorkloadFaults{FailingImages: []string{"keep:*"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := newManager(r)
	nn, err := m.Start(Spec{Type: NodeNotReady, Names: []string{"c-0000", "c-0001"}, Nodes: 2})
	if err != nil {
		t.Fatal(err)
	}
	c0, _ := r.Get("c-0000")
	if w := c0.Workload(); w == nil || w.NotReadyNodes != 2 || len(w.FailingImages) != 1 {
		t.Fatalf("node-not-ready must keep other workload settings: %+v", w)
	}
	ip, err := m.Start(Spec{Type: ImagePullFailure, Names: []string{"c-0002"}, Images: []string{"bad:*"}, Seed: 3})
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := r.Get("c-0002")
	if w := c2.Workload(); w == nil || !w.ImageFails("bad:1") || w.ImageFails("good:1") || w.Seed == 0 {
		t.Fatalf("image-pull-failure: %+v", w)
	}
	rate, err := m.Start(Spec{Type: ImagePullFailure, Names: []string{"c-0003"}})
	if err != nil {
		t.Fatal(err)
	}
	if c3, _ := r.Get("c-0003"); c3.Workload().ImagePullFailureRate != 1 {
		t.Fatal("image-pull-failure without images must fail all pulls")
	}
	if _, err := m.Start(Spec{Type: PodFailure, Names: []string{"c-0003"}}); err == nil {
		t.Fatal("overlapping workload scenario must be rejected")
	}
	pf, err := m.Start(Spec{Type: PodFailure, Names: []string{"c-0001"}, Rate: 0.25})
	if err == nil {
		t.Fatal("c-0001 already has node-not-ready: expected conflict")
	}
	pf, err = m.Start(Spec{Type: PodFailure, Prefix: "none-"})
	if err == nil {
		t.Fatal("no matching clusters must be rejected")
	}
	if err := m.Stop(rate.ID); err != nil {
		t.Fatal(err)
	}
	pf, err = m.Start(Spec{Type: PodFailure, Names: []string{"c-0003"}, Rate: 0.25})
	if err != nil {
		t.Fatal(err)
	}
	if c3, _ := r.Get("c-0003"); c3.Workload().PodFailureRate != 0.25 {
		t.Fatalf("pod-failure: %+v", c3.Workload())
	}
	rate = pf
	for _, id := range []string{nn.ID, ip.ID, rate.ID} {
		if err := m.Stop(id); err != nil {
			t.Fatal(err)
		}
	}
	if w := c0.Workload(); w == nil || w.NotReadyNodes != 0 || len(w.FailingImages) != 1 {
		t.Fatalf("revert must restore the manual workload settings: %+v", w)
	}
	for _, n := range []string{"c-0001", "c-0002", "c-0003"} {
		if c, _ := r.Get(n); c.Workload() != nil {
			t.Fatalf("%s not reverted: %+v", n, c.Workload())
		}
	}
	for name, s := range map[string]Spec{
		"nodes on 503":     {Type: HTTP503, Nodes: 1},
		"images on 503":    {Type: HTTP503, Images: []string{"x"}},
		"images and rate":  {Type: ImagePullFailure, Images: []string{"x"}, Rate: 0.5},
		"bad pattern":      {Type: ImagePullFailure, Images: []string{"["}},
		"negative nodes":   {Type: NodeNotReady, Nodes: -1},
		"rate on notready": {Type: NodeNotReady, Rate: 0.5},
	} {
		if _, err := m.Start(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}
