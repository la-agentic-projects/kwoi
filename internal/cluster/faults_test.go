package cluster

import (
	"math"
	"net/http"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	return NewRegistry(resources.DefaultCatalog(), memory.Options{}, Config{Nodes: 0, Available: true}, Hooks{})
}

func dur(d time.Duration) metav1.Duration { return metav1.Duration{Duration: d} }

func TestFaultsValidate(t *testing.T) {
	for name, f := range map[string]Faults{
		"error rate > 1":   {ErrorRate: 1.5},
		"timeout rate < 0": {TimeoutRate: -0.1},
		"sum > 1":          {ErrorRate: 0.6, TimeoutRate: 0.6},
		"bad code":         {ErrorRate: 0.1, ErrorCode: 404},
		"negative latency": {Latency: dur(-time.Second)},
		"unknown verb":     {Latency: dur(time.Millisecond), Verbs: []string{"proxy"}},
	} {
		f := f
		if err := f.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
	ok := Faults{Latency: dur(time.Millisecond), ErrorRate: 0.2, ErrorCode: 429, TimeoutRate: 0.1, Verbs: []string{"list", "watch"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestFaultsLifecycle(t *testing.T) {
	r := testRegistry(t)
	c, err := r.Create("c1", r.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if c.HasFaults() {
		t.Fatal("new cluster must not have faults")
	}
	if _, ok := c.DecideFault("get"); ok {
		t.Fatal("no decision expected without profile")
	}
	if _, err := r.Update("c1", func(cfg *Config) error { cfg.Faults = &Faults{ErrorRate: 2}; return nil }); err == nil {
		t.Fatal("invalid profile accepted")
	}
	if _, err := r.Update("c1", func(cfg *Config) error {
		cfg.Faults = &Faults{Latency: dur(10 * time.Millisecond)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !c.HasFaults() || c.Config().Faults == nil {
		t.Fatal("profile not installed")
	}
	// An empty profile removes it.
	if _, err := r.Update("c1", func(cfg *Config) error { cfg.Faults = &Faults{}; return nil }); err != nil {
		t.Fatal(err)
	}
	if c.HasFaults() || c.Config().Faults != nil {
		t.Fatal("empty profile must remove faults")
	}
}

func decisions(c *Cluster, n int) []FaultDecision {
	out := make([]FaultDecision, n)
	for i := range out {
		out[i], _ = c.DecideFault("get")
	}
	return out
}

func TestFaultsDeterministic(t *testing.T) {
	prof := &Faults{Latency: dur(100 * time.Millisecond), Jitter: dur(50 * time.Millisecond), ErrorRate: 0.3, ErrorCode: 429, TimeoutRate: 0.1, Seed: 42}
	r := testRegistry(t)
	cfg := r.Defaults()
	cfg.Faults = prof
	a, _ := r.Create("a", cfg)
	b, _ := r.Create("b", cfg)
	da, db := decisions(a, 200), decisions(b, 200)
	for i := range da {
		if da[i] != db[i] {
			t.Fatalf("decision %d differs with the same seed: %+v vs %+v", i, da[i], db[i])
		}
	}
	// Re-applying a changed profile resets the sequence.
	if _, err := r.Update("a", func(c *Config) error { p := *prof; p.Seed = 7; c.Faults = &p; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Update("a", func(c *Config) error { c.Faults = prof; return nil }); err != nil {
		t.Fatal(err)
	}
	if again := decisions(a, 200); again[0] != da[0] || again[199] != da[199] {
		t.Fatal("profile change must restart the PRNG sequence")
	}
	// Without an explicit seed, clusters with different names get different sequences.
	cfg.Faults = &Faults{ErrorRate: 0.5}
	x, _ := r.Create("x", cfg)
	y, _ := r.Create("y", cfg)
	dx, dy := decisions(x, 64), decisions(y, 64)
	same := true
	for i := range dx {
		same = same && dx[i] == dy[i]
	}
	if same {
		t.Fatal("name-derived seeds should differ")
	}
}

func TestFaultsRatesAndBounds(t *testing.T) {
	r := testRegistry(t)
	cfg := r.Defaults()
	cfg.Faults = &Faults{Latency: dur(100 * time.Millisecond), Jitter: dur(40 * time.Millisecond), ErrorRate: 0.1, TimeoutRate: 0.05}
	c, _ := r.Create("rates", cfg)
	const n = 20000
	errs, timeouts := 0, 0
	for _, d := range decisions(c, n) {
		if d.Delay < 60*time.Millisecond || d.Delay > 140*time.Millisecond {
			t.Fatalf("delay %s outside latency±jitter", d.Delay)
		}
		if d.ErrorCode != 0 {
			errs++
			if d.ErrorCode != http.StatusServiceUnavailable {
				t.Fatalf("default error code should be 503, got %d", d.ErrorCode)
			}
		}
		if d.Timeout {
			timeouts++
			if d.TimeoutAfter != DefaultTimeoutAfter {
				t.Fatalf("default timeoutAfter: %s", d.TimeoutAfter)
			}
		}
	}
	if e := float64(errs) / n; math.Abs(e-0.1) > 0.015 {
		t.Fatalf("error rate %.3f, want ~0.1", e)
	}
	if to := float64(timeouts) / n; math.Abs(to-0.05) > 0.01 {
		t.Fatalf("timeout rate %.3f, want ~0.05", to)
	}
}

func TestFaultsVerbFilter(t *testing.T) {
	r := testRegistry(t)
	cfg := r.Defaults()
	cfg.Faults = &Faults{ErrorRate: 1, Verbs: []string{"list", "watch"}}
	c, _ := r.Create("verbs", cfg)
	if _, ok := c.DecideFault("get"); ok {
		t.Fatal("get must not match a list/watch profile")
	}
	if d, ok := c.DecideFault("watch"); !ok || d.ErrorCode == 0 {
		t.Fatalf("watch should fail: %+v %v", d, ok)
	}
}

func BenchmarkNoFaultProfile(b *testing.B) {
	r := NewRegistry(resources.DefaultCatalog(), memory.Options{}, Config{Available: true}, Hooks{})
	c, _ := r.Create("bench", r.Defaults())
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if c.HasFaults() {
			b.Fatal("unexpected profile")
		}
	}
}

func TestFaultsWatchDecision(t *testing.T) {
	r := testRegistry(t)
	cfg := r.Defaults()
	cfg.Faults = &Faults{WatchDisconnectAfter: dur(time.Second), WatchDisconnectJitter: dur(200 * time.Millisecond), WatchDropRate: 0.25}
	c, err := r.Create("watch", cfg)
	if err != nil {
		t.Fatal(err)
	}
	drops := 0
	for i := 0; i < 4000; i++ {
		d := c.DecideWatch()
		if d.After < 800*time.Millisecond || d.After > 1200*time.Millisecond {
			t.Fatalf("disconnect after %s outside 1s±200ms", d.After)
		}
		if d.Drop {
			drops++
		}
	}
	if f := float64(drops) / 4000; math.Abs(f-0.25) > 0.03 {
		t.Fatalf("drop rate %.3f, want ~0.25", f)
	}
	// Drop without a disconnect time: cut within the default window.
	if _, err := r.Update("watch", func(c *Config) error { c.Faults = &Faults{WatchDropRate: 1}; return nil }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if d := c.DecideWatch(); !d.Drop || d.After <= 0 || d.After > DefaultWatchDropWindow {
			t.Fatalf("drop decision %+v", d)
		}
	}
	// A verb filter without "watch" disables watch faults; request faults do not affect watches' end.
	if _, err := r.Update("watch", func(c *Config) error {
		c.Faults = &Faults{WatchDropRate: 1, Verbs: []string{"list"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if d := c.DecideWatch(); d.After != 0 {
		t.Fatalf("verb filter ignored: %+v", d)
	}
	if err := (&Faults{WatchDropRate: 1.5}).Validate(); err == nil {
		t.Fatal("watchDropRate > 1 accepted")
	}
	if err := (&Faults{WatchDisconnectAfter: dur(-time.Second)}).Validate(); err == nil {
		t.Fatal("negative watchDisconnectAfter accepted")
	}
}
