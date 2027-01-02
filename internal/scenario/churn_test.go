package scenario

import (
	"errors"
	"sync"
	"testing"
	"time"

	"kwoi.dev/kwoi/internal/cluster"
)

type fakeChurner struct {
	mu    sync.Mutex
	calls map[string]int
	obj   map[string]bool
	fail  string
}

func (f *fakeChurner) Churn(c *cluster.Cluster, object string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[c.Name]++
	f.obj[object] = true
	if c.Name == f.fail {
		return errors.New("boom")
	}
	return nil
}

func (f *fakeChurner) total() (n int, per map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	per = map[string]int{}
	for k, v := range f.calls {
		n += v
		per[k] = v
	}
	return n, per
}

func TestChurnValidation(t *testing.T) {
	m := newManager(newRegistry(t, 3))
	m.SetChurner(&fakeChurner{calls: map[string]int{}, obj: map[string]bool{}})
	for name, s := range map[string]Spec{
		"no rate":        {Type: Churn},
		"too fast":       {Type: Churn, UpdatesPerSecond: MaxChurnPerCluster + 1},
		"unknown object": {Type: Churn, UpdatesPerSecond: 1, Object: "pods"},
		"rate field":     {Type: Churn, UpdatesPerSecond: 1, Rate: 0.5},
		"object on http": {Type: HTTP503, Object: ChurnLease},
		"ups on latency": {Type: Latency, Latency: dur(time.Millisecond), UpdatesPerSecond: 1},
	} {
		if _, err := m.Start(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want invalid", name, err)
		}
	}
	m.Close()

	// Total limit over all selected clusters.
	big := newManager(newRegistry(t, 600))
	big.SetChurner(&fakeChurner{calls: map[string]int{}, obj: map[string]bool{}})
	if _, err := big.Start(Spec{Type: Churn, UpdatesPerSecond: 100}); !errors.Is(err, ErrInvalid) {
		t.Errorf("60,000 updates/s accepted: %v", err)
	}
	big.Close()

	// Without an engine churn is unavailable.
	none := newManager(newRegistry(t, 1))
	if _, err := none.Start(Spec{Type: Churn, UpdatesPerSecond: 1}); !errors.Is(err, ErrConflict) {
		t.Errorf("churn without churner: %v", err)
	}
}

func TestChurnRateSpreadOverlapAndStop(t *testing.T) {
	r := newRegistry(t, 4)
	m := newManager(r)
	f := &fakeChurner{calls: map[string]int{}, obj: map[string]bool{}, fail: "c-0003"}
	m.SetChurner(f)
	// A failure scenario on the same clusters does not block churn, and churn does not block it.
	if _, err := m.Start(Spec{Type: HTTP503, Names: []string{"c-0000"}}); err != nil {
		t.Fatal(err)
	}
	sc, err := m.Start(Spec{Type: Churn, UpdatesPerSecond: 50})
	if err != nil {
		t.Fatal(err)
	}
	if sc.Spec.Object != ChurnConfigMap || sc.Count != 4 {
		t.Fatalf("defaults: %+v", sc)
	}
	if _, err := m.Start(Spec{Type: APIUnreachable, Names: []string{"c-0001"}}); err != nil {
		t.Fatalf("failure scenario next to churn: %v", err)
	}
	// c-0001 is unreachable now: its updates fail without calling the engine.
	time.Sleep(time.Second)
	got, err := m.Get(sc.ID)
	if err != nil {
		t.Fatal(err)
	}
	n, per := f.total()
	// 4 clusters × 50/s for 1 s = 200 updates, one quarter (c-0001) skipped as unreachable.
	if n < 100 || n > 180 {
		t.Errorf("%d engine calls in 1 s, want about 150", n)
	}
	if per["c-0001"] != 0 || per["c-0000"] == 0 || per["c-0002"] == 0 {
		t.Errorf("spread: %v", per)
	}
	if got.Updates == 0 || got.UpdateErrors == 0 || got.Updates+got.UpdateErrors < int64(n) {
		t.Errorf("counters: updates %d errors %d behind %d, engine calls %d", got.Updates, got.UpdateErrors, got.UpdatesBehind, n)
	}
	if saved := m.Saved(); len(saved) != 2 { // the two failure scenarios; churn saves nothing
		t.Errorf("saved identities: %v", saved)
	}
	if err := m.Stop(sc.ID); err != nil {
		t.Fatal(err)
	}
	after, _ := f.total()
	time.Sleep(200 * time.Millisecond)
	if again, _ := f.total(); again != after {
		t.Errorf("churn continued after stop: %d -> %d", after, again)
	}
	m.Close()
}

func TestChurnEndsWithDuration(t *testing.T) {
	m := newManager(newRegistry(t, 1))
	f := &fakeChurner{calls: map[string]int{}, obj: map[string]bool{}}
	m.SetChurner(f)
	if _, err := m.Start(Spec{Type: Churn, UpdatesPerSecond: 100, Object: ChurnLease, Duration: dur(300 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	if len(m.List()) != 0 {
		t.Fatal("churn scenario still active after its duration")
	}
	n, _ := f.total()
	if n < 15 || n > 45 || !f.obj[ChurnLease] {
		t.Errorf("%d updates in 300 ms at 100/s, objects %v", n, f.obj)
	}
	m.Close()
}
