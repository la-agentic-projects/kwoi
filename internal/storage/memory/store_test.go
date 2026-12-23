package memory

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/storage"
)

const res = 0

func obj(t testing.TB, ns, name string, extra string) *storage.Object {
	data := fmt.Sprintf(`{"metadata":{"name":%q,"namespace":%q,"resourceVersion":%q},"x":%q}`, name, ns, storage.RVSentinel, extra)
	o, err := storage.PrepareObject([]byte(data), ns, name, types.UID(ns+"/"+name), nil)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func newStore(opts Options) *ClusterStore { return NewClusterStore(4, opts, nil, nil) }

func TestCreateGetUpdateDelete(t *testing.T) {
	s := newStore(DefaultOptions())
	o, err := s.Create(res, obj(t, "ns", "a", "1"))
	if err != nil {
		t.Fatal(err)
	}
	if o.RV != 2 || string(o.Bytes()) != `{"metadata":{"name":"a","namespace":"ns","resourceVersion":"2"},"x":"1"}` {
		t.Fatalf("created: %d %s", o.RV, o.Bytes())
	}
	if _, err := s.Create(res, obj(t, "ns", "a", "1")); !errors.Is(err, storage.ErrExists) {
		t.Fatalf("want exists, got %v", err)
	}
	if _, err := s.Update(res, obj(t, "ns", "a", "2"), 1); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	u, err := s.Update(res, obj(t, "ns", "a", "2"), o.RV)
	if err != nil || u.RV != 3 {
		t.Fatalf("update: %v %d", err, u.RV)
	}
	g, _ := s.Get(res, "ns", "a")
	if g != u {
		t.Fatal("get returned a different object")
	}
	if _, err := s.Delete(res, "ns", "a", 2, nil); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("delete precondition: %v", err)
	}
	if _, err := s.Delete(res, "ns", "a", 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(res, "ns", "a"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("want not found, got %v", err)
	}
	if s.ObjectCount() != 0 {
		t.Fatalf("count %d", s.ObjectCount())
	}
}

func TestListOrderNamespaceAndPagination(t *testing.T) {
	s := newStore(DefaultOptions())
	for _, k := range [][2]string{{"b", "2"}, {"a", "3"}, {"a", "1"}, {"c", "1"}} {
		if _, err := s.Create(res, obj(t, k[0], k[1], "")); err != nil {
			t.Fatal(err)
		}
	}
	lr, _ := s.List(res, ListOptions{})
	var got []string
	for _, o := range lr.Items {
		got = append(got, o.Namespace+"/"+o.Name)
	}
	if fmt.Sprint(got) != "[a/1 a/3 b/2 c/1]" {
		t.Fatalf("order: %v", got)
	}
	lr, _ = s.List(res, ListOptions{Namespace: "a"})
	if len(lr.Items) != 2 {
		t.Fatalf("namespace filter: %d", len(lr.Items))
	}
	lr, _ = s.List(res, ListOptions{Limit: 2})
	if len(lr.Items) != 2 || lr.Next != "a/3" || lr.Remaining != 2 {
		t.Fatalf("page1: %d %q %d", len(lr.Items), lr.Next, lr.Remaining)
	}
	lr, _ = s.List(res, ListOptions{Limit: 2, After: lr.Next})
	if len(lr.Items) != 2 || lr.Next != "" || lr.Items[0].Name != "2" {
		t.Fatalf("page2: %+v %q", lr.Items, lr.Next)
	}
}

func TestOwnerIndex(t *testing.T) {
	s := newStore(DefaultOptions())
	o := obj(t, "ns", "child", "")
	o.Owners = []storage.OwnerRef{{UID: "owner-1", Kind: "ReplicaSet", Name: "rs", Controller: true}}
	created, _ := s.Create(1, o)
	if deps := s.Dependents("owner-1"); len(deps) != 1 || deps[0].Name != "child" || deps[0].Resource != 1 {
		t.Fatalf("dependents: %+v", deps)
	}
	if created.ControllerRef().Name != "rs" {
		t.Fatal("controller ref")
	}
	// Updating without owners removes the index entry.
	if _, err := s.Update(1, obj(t, "ns", "child", "x"), created.RV); err != nil {
		t.Fatal(err)
	}
	if deps := s.Dependents("owner-1"); len(deps) != 0 {
		t.Fatalf("stale owner index: %+v", deps)
	}
}

func TestWatchFromRVAndCompaction(t *testing.T) {
	s := newStore(Options{HistorySize: 4, WatchBuffer: 100})
	var rvs []uint64
	for i := 0; i < 6; i++ {
		o, _ := s.Create(res, obj(t, "ns", fmt.Sprint(i), ""))
		rvs = append(rvs, o.RV)
	}
	// History holds the last 4 events (rvs[2..5]); watching from rvs[1] is still complete.
	w, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: rvs[1]})
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := w.TryNext(nil)
	if len(evs) != 4 || evs[0].Object.RV != rvs[2] {
		t.Fatalf("replay: %d events", len(evs))
	}
	w.Stop()
	if _, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: rvs[0]}); !errors.Is(err, storage.ErrGone) {
		t.Fatalf("want gone, got %v", err)
	}
	if _, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: rvs[5] + 10}); !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("want too large, got %v", err)
	}
}

func TestHistoryTTL(t *testing.T) {
	s := newStore(Options{HistorySize: 100, HistoryTTL: time.Millisecond, WatchBuffer: 10})
	o, _ := s.Create(res, obj(t, "ns", "a", ""))
	time.Sleep(5 * time.Millisecond)
	s.Compact(time.Now())
	if s.history.count != 0 {
		t.Fatalf("history not expired: %d", s.history.count)
	}
	if _, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: o.RV - 1}); !errors.Is(err, storage.ErrGone) {
		t.Fatalf("want gone after expiry, got %v", err)
	}
	// Watching from the current RV is always possible.
	if _, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: o.RV}); err != nil {
		t.Fatal(err)
	}
}

func TestSlowConsumerTerminated(t *testing.T) {
	s := newStore(Options{HistorySize: 8, WatchBuffer: 5})
	w, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: s.ResourceVersion()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := s.Create(res, obj(t, "ns", fmt.Sprint(i), "")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.TryNext(nil); !errors.Is(err, storage.ErrGone) {
		t.Fatalf("want slow consumer termination, got %v", err)
	}
	if len(s.watchers[res]) != 0 {
		t.Fatal("terminated watcher still registered")
	}
	if w.buf != nil {
		t.Fatal("terminated watcher retains events")
	}
}

func TestWatchSelectorTransitions(t *testing.T) {
	s := newStore(DefaultOptions())
	attrs := func(o *storage.Object) (*storage.Attrs, error) {
		if b := o.Bytes(); string(b[len(b)-4:len(b)-2]) == "on" {
			return &storage.Attrs{Labels: labels.Set{"sel": "on"}}, nil
		}
		return &storage.Attrs{Labels: labels.Set{}}, nil
	}
	sel, _ := labels.Parse("sel=on")
	w, _ := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: s.ResourceVersion(), Pred: &storage.Predicate{Label: sel, Attrs: attrs}})
	a, _ := s.Create(res, obj(t, "ns", "a", "of"))
	b, _ := s.Update(res, obj(t, "ns", "a", "on"), a.RV)
	c, _ := s.Update(res, obj(t, "ns", "a", "on"), b.RV)
	_, _ = s.Update(res, obj(t, "ns", "a", "of"), c.RV)
	evs, _ := w.TryNext(nil)
	var types []watch.EventType
	for _, e := range evs {
		types = append(types, e.Type)
	}
	if fmt.Sprint(types) != "[ADDED MODIFIED DELETED]" {
		t.Fatalf("transitions: %v", types)
	}
}

func TestCloseTerminatesWatchersAndReleasesData(t *testing.T) {
	s := newStore(DefaultOptions())
	_, _ = s.Create(res, obj(t, "ns", "a", ""))
	w, _ := s.Watch(res, WatchOptions{Mode: WatchInitialEvents})
	s.Close()
	evs, err := w.TryNext(nil)
	if len(evs) != 0 || !errors.Is(err, storage.ErrClusterDeleted) {
		t.Fatalf("after close: %d %v", len(evs), err)
	}
	if _, err := s.Create(res, obj(t, "ns", "b", "")); !errors.Is(err, storage.ErrClusterDeleted) {
		t.Fatalf("create after close: %v", err)
	}
	if s.tables != nil || s.owners != nil || s.history.count != 0 {
		t.Fatal("data retained after close")
	}
	w.Stop() // must not panic
}

func TestConcurrentWritersAndWatcherNoLossNoDup(t *testing.T) {
	s := newStore(Options{HistorySize: 64, WatchBuffer: 100000})
	w, _ := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: s.ResourceVersion()})
	const writers, n = 8, 200
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < n; j++ {
				if _, err := s.Create(res, obj(t, "ns", fmt.Sprintf("%d-%d", i, j), "")); err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	seen := map[string]bool{}
	var last uint64
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for len(seen) < writers*n {
		evs, err := w.Next(ctx, nil)
		if err != nil {
			t.Fatalf("after %d events: %v", len(seen), err)
		}
		for _, e := range evs {
			if e.Object.RV <= last {
				t.Fatalf("out of order: %d after %d", e.Object.RV, last)
			}
			last = e.Object.RV
			if seen[e.Object.Name] {
				t.Fatalf("duplicate %s", e.Object.Name)
			}
			seen[e.Object.Name] = true
		}
	}
	<-done
}

func TestRingGrowsAndShrinks(t *testing.T) {
	var r ring
	for i := 0; i < 20; i++ {
		r.push(&storage.Event{Object: &storage.Object{RV: uint64(i)}}, 16)
	}
	if r.count != 16 || r.front().Object.RV != 4 {
		t.Fatalf("ring: count %d front %d", r.count, r.front().Object.RV)
	}
	for r.count > 0 {
		r.pop()
	}
	if r.buf != nil {
		t.Fatal("empty ring did not release its buffer")
	}
}

func BenchmarkCreate(b *testing.B) {
	s := newStore(DefaultOptions())
	objs := make([]*storage.Object, b.N)
	for i := range objs {
		objs[i] = obj(b, "ns", fmt.Sprint(i), "payload")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.Create(res, objs[i]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGet(b *testing.B) {
	s := newStore(DefaultOptions())
	for i := 0; i < 1000; i++ {
		_, _ = s.Create(res, obj(b, "ns", fmt.Sprint(i), ""))
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if _, err := s.Get(res, "ns", fmt.Sprint(i%1000)); err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}

func BenchmarkList100(b *testing.B) {
	s := newStore(DefaultOptions())
	for i := 0; i < 100; i++ {
		_, _ = s.Create(res, obj(b, "ns", fmt.Sprint(i), ""))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if lr, _ := s.List(res, ListOptions{Namespace: "ns"}); len(lr.Items) != 100 {
			b.Fatal(len(lr.Items))
		}
	}
}

func TestHistoryReplayWithSelectorWithoutPrev(t *testing.T) {
	s := newStore(DefaultOptions())
	attrs := func(o *storage.Object) (*storage.Attrs, error) {
		if b := o.Bytes(); string(b[len(b)-4:len(b)-2]) == "on" {
			return &storage.Attrs{Labels: labels.Set{"sel": "on"}}, nil
		}
		return &storage.Attrs{Labels: labels.Set{}}, nil
	}
	a, _ := s.Create(res, obj(t, "ns", "a", "of"))
	b, _ := s.Update(res, obj(t, "ns", "a", "on"), a.RV)
	_, _ = s.Update(res, obj(t, "ns", "a", "of"), b.RV)
	if s.history.front().Prev != nil {
		t.Fatal("history must not retain previous versions")
	}
	sel, _ := labels.Parse("sel=on")
	w, err := s.Watch(res, WatchOptions{Mode: WatchFromRV, FromRV: a.RV, Pred: &storage.Predicate{Label: sel, Attrs: attrs}})
	if err != nil {
		t.Fatal(err)
	}
	evs, _ := w.TryNext(nil)
	var types []watch.EventType
	for _, e := range evs {
		types = append(types, e.Type)
	}
	if fmt.Sprint(types) != "[MODIFIED DELETED]" {
		t.Fatalf("replay: %v", types)
	}
}
