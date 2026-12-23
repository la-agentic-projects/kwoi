package memory

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
)

// fakePersister is an external store keyed like etcd with a global revision.
type fakePersister struct {
	rev   int64
	keys  map[string]int64 // key -> mod revision
	data  map[string]string
	fail  error
	calls []string
}

func newFake() *fakePersister {
	return &fakePersister{keys: map[string]int64{}, data: map[string]string{}}
}

func fkey(res resources.ID, ns, name string) string { return fmt.Sprintf("%d/%s/%s", res, ns, name) }

func (f *fakePersister) Create(res resources.ID, ns, name string, data []byte) (int64, error) {
	f.calls = append(f.calls, "create "+name)
	if f.fail != nil {
		return 0, f.fail
	}
	k := fkey(res, ns, name)
	if f.keys[k] != 0 {
		return 0, errors.New("exists")
	}
	f.rev++
	f.keys[k], f.data[k] = f.rev, string(data)
	return f.rev, nil
}

func (f *fakePersister) Update(res resources.ID, ns, name string, data []byte, prev int64) (int64, error) {
	f.calls = append(f.calls, "update "+name)
	if f.fail != nil {
		return 0, f.fail
	}
	k := fkey(res, ns, name)
	if f.keys[k] != prev {
		return 0, fmt.Errorf("precondition: have %d, prev %d", f.keys[k], prev)
	}
	f.rev++
	f.keys[k], f.data[k] = f.rev, string(data)
	return f.rev, nil
}

func (f *fakePersister) Delete(res resources.ID, ns, name string, prev int64) (int64, error) {
	f.calls = append(f.calls, "delete "+name)
	if f.fail != nil {
		return 0, f.fail
	}
	k := fkey(res, ns, name)
	if f.keys[k] != prev {
		return 0, fmt.Errorf("precondition: have %d, prev %d", f.keys[k], prev)
	}
	f.rev++
	delete(f.keys, k)
	delete(f.data, k)
	return f.rev, nil
}

func (f *fakePersister) DeleteResource(res resources.ID) error {
	f.calls = append(f.calls, fmt.Sprintf("delete-resource %d", res))
	for k := range f.keys {
		if k[:len(fmt.Sprint(res))+1] == fmt.Sprintf("%d/", res) {
			delete(f.keys, k)
		}
	}
	return f.fail
}

func (f *fakePersister) DeleteCluster() error {
	f.calls = append(f.calls, "delete-cluster")
	f.keys = map[string]int64{}
	return f.fail
}

func TestPersister(t *testing.T) {
	s := newStore(DefaultOptions())
	f := newFake()
	s.SetPersister(f)
	if !s.Persisting() {
		t.Fatal("persisting")
	}
	w, err := s.Watch(1, WatchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := obj(t, "ns", "a", "")
	p.SetPersistData([]byte("external-a"))
	o, err := s.Create(1, p)
	if err != nil || o.StoreRev != 1 || f.data[fkey(1, "ns", "a")] != "external-a" {
		t.Fatalf("create: %v %+v %v", err, o, f.data)
	}
	// Without explicit external data the stored JSON is written.
	o2, err := s.Create(1, obj(t, "ns", "b", ""))
	if err != nil || o2.StoreRev != 2 || f.data[fkey(1, "ns", "b")] == "" {
		t.Fatalf("create b: %v %+v", err, o2)
	}
	// Updates chain the external revision.
	u, err := s.Update(1, obj(t, "ns", "a", `,"x":"1"`), o.RV)
	if err != nil || u.StoreRev != 3 {
		t.Fatalf("update: %v %+v", err, u)
	}
	// A failing external write aborts the change: no state change, no event, error type.
	f.fail = errors.New("etcdserver: mvcc: database space exceeded")
	rvBefore := s.ResourceVersion()
	_, err = s.Update(1, obj(t, "ns", "a", `,"x":"2"`), u.RV)
	var pe *PersistError
	if !errors.As(err, &pe) || s.ResourceVersion() != rvBefore {
		t.Fatalf("failed update: %v rv %d -> %d", err, rvBefore, s.ResourceVersion())
	}
	if cur, _ := s.Get(1, "ns", "a"); cur.RV != u.RV {
		t.Fatalf("object changed by a failed external write: %d", cur.RV)
	}
	if _, err := s.Create(1, obj(t, "ns", "c", "")); !errors.As(err, &pe) {
		t.Fatalf("failed create: %v", err)
	}
	if _, err := s.Get(1, "ns", "c"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("object created despite failed external write: %v", err)
	}
	if _, err := s.Delete(1, "ns", "a", 0, nil); !errors.As(err, &pe) {
		t.Fatalf("failed delete: %v", err)
	}
	f.fail = nil
	if _, err := s.Delete(1, "ns", "a", 0, nil); err != nil {
		t.Fatal(err)
	}
	// Watchers saw exactly the committed changes.
	var types []watch.EventType
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for len(types) < 4 {
		evs, err := w.Next(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			types = append(types, ev.Type)
		}
	}
	if fmt.Sprint(types) != fmt.Sprint([]watch.EventType{watch.Added, watch.Added, watch.Modified, watch.Deleted}) {
		t.Fatalf("events %v", types)
	}
	if len(f.keys) != 1 {
		t.Fatalf("external keys %v", f.keys)
	}
	s.DeleteAll(1)
	s.Close()
	want := "[create a create b update a update a create c delete a delete a delete-resource 1 delete-cluster]"
	if fmt.Sprint(f.calls) != want {
		t.Fatalf("calls %v\nwant %s", f.calls, want)
	}
}
