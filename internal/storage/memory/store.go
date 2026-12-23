// Package memory implements the default in-memory storage backend. Each simulated cluster has
// one ClusterStore with its own lock, resourceVersion counter, tables, owner index, bounded
// event history and watchers. See docs/adr/0003-in-memory-storage.md.
package memory

import (
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
)

// Options configure cluster stores.
type Options struct {
	// HistorySize bounds the number of retained watch events per cluster.
	HistorySize int
	// HistoryTTL bounds the age of retained watch events.
	HistoryTTL time.Duration
	// WatchBuffer bounds the number of undelivered live events per watcher before the watch
	// is terminated as too slow.
	WatchBuffer int
	// Compress stores objects as zstd frames against a fixed dictionary (process-wide, see
	// storage.SetCompression; applied by the application at startup).
	Compress bool
}

// DefaultOptions are tuned for many clusters with modest per-cluster activity.
func DefaultOptions() Options {
	// HistoryTTL matches kube-apiserver's watch cache event freshness (75s).
	return Options{HistorySize: 128, HistoryTTL: 75 * time.Second, WatchBuffer: 1000, Compress: true}
}

// Hook is invoked synchronously, under the cluster lock, for every committed change. It must
// not block or call back into the store.
type Hook func(cs *ClusterStore, ev *storage.Event)

type objRef struct {
	res       resources.ID
	namespace string
	name      string
}

// table holds the objects of one resource type, keyed by namespace then name.
type table struct {
	byNS  map[string]map[string]*storage.Object
	count int
}

// ClusterStore is the storage of one simulated cluster.
type ClusterStore struct {
	// Owner is an opaque reference to the owning cluster, available to hooks.
	Owner any

	opts Options
	hook Hook
	// persist mirrors changes to an external store (etcd profile); nil by default.
	persist Persister

	mu        sync.RWMutex
	rv        uint64
	compacted uint64 // events with RV <= compacted are no longer in history
	// expiredBefore: list continue tokens with an older RV are rejected with 410 (set only by
	// ExpireHistory, so normal history eviction does not break paginated lists).
	expiredBefore uint64
	closed        bool
	tables        []*table // indexed by resources.ID, allocated lazily
	owners        map[types.UID]map[objRef]struct{}
	history       ring
	watchers      map[resources.ID][]*Watcher
	objects       int
}

var (
	opCreate        = metrics.StorageOps.WithLabelValues("create", "ok")
	opUpdate        = metrics.StorageOps.WithLabelValues("update", "ok")
	opDelete        = metrics.StorageOps.WithLabelValues("delete", "ok")
	opConflict      = metrics.StorageOps.WithLabelValues("write", "conflict")
	persistFailures = metrics.StorageOps.WithLabelValues("persist", "error")
)

// NewClusterStore creates an empty store. numResources is the catalog size.
func NewClusterStore(numResources int, opts Options, hook Hook, owner any) *ClusterStore {
	if opts.HistorySize <= 0 {
		opts.HistorySize = DefaultOptions().HistorySize
	}
	if opts.WatchBuffer <= 0 {
		opts.WatchBuffer = DefaultOptions().WatchBuffer
	}
	return &ClusterStore{
		Owner:  owner,
		opts:   opts,
		hook:   hook,
		tables: make([]*table, numResources),
		rv:     1,
	}
}

// ResourceVersion returns the latest committed resourceVersion.
func (s *ClusterStore) ResourceVersion() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rv
}

// ObjectCount returns the number of stored objects.
func (s *ClusterStore) ObjectCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.objects
}

// Get returns the current object.
func (s *ClusterStore) Get(res resources.ID, namespace, name string) (*storage.Object, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, storage.ErrClusterDeleted
	}
	if o := s.getLocked(res, namespace, name); o != nil {
		return o, nil
	}
	return nil, storage.ErrNotFound
}

func (s *ClusterStore) getLocked(res resources.ID, namespace, name string) *storage.Object {
	if int(res) >= len(s.tables) {
		return nil
	}
	t := s.tables[res]
	if t == nil {
		return nil
	}
	return t.byNS[namespace][name]
}

// ListOptions select objects for List.
type ListOptions struct {
	Namespace string // empty: all namespaces
	Pred      *storage.Predicate
	Limit     int64
	// After is the exclusive start key ("namespace/name") for pagination.
	After string
}

// ListResult is a page of objects.
type ListResult struct {
	Items []*storage.Object
	RV    uint64
	// Next is the last returned key when more items remain, empty otherwise.
	Next string
	// Remaining counts items after this page (only computed without a selector).
	Remaining int64
}

func key(ns, name string) string { return ns + "/" + name }

// List returns objects sorted by namespace/name.
func (s *ClusterStore) List(res resources.ID, opts ListOptions) (ListResult, error) {
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return ListResult{}, storage.ErrClusterDeleted
	}
	rv := s.rv
	var all []*storage.Object
	if t := s.table(res); t != nil {
		if opts.Namespace != "" {
			for _, o := range t.byNS[opts.Namespace] {
				all = append(all, o)
			}
		} else {
			all = make([]*storage.Object, 0, t.count)
			for _, m := range t.byNS {
				for _, o := range m {
					all = append(all, o)
				}
			}
		}
	}
	s.mu.RUnlock()

	sort.Slice(all, func(i, j int) bool {
		if all[i].Namespace != all[j].Namespace {
			return all[i].Namespace < all[j].Namespace
		}
		return all[i].Name < all[j].Name
	})
	start := 0
	if opts.After != "" {
		ans, aname, _ := strings.Cut(opts.After, "/")
		start = sort.Search(len(all), func(i int) bool {
			o := all[i]
			return o.Namespace > ans || (o.Namespace == ans && o.Name > aname)
		})
	}
	res2 := ListResult{RV: rv}
	filtered := !opts.Pred.Empty()
	for i := start; i < len(all); i++ {
		o := all[i]
		if filtered && !opts.Pred.Matches(o) {
			continue
		}
		if opts.Limit > 0 && int64(len(res2.Items)) == opts.Limit {
			last := res2.Items[len(res2.Items)-1]
			res2.Next = key(last.Namespace, last.Name)
			if !filtered {
				res2.Remaining = int64(len(all) - i)
			}
			break
		}
		res2.Items = append(res2.Items, o)
	}
	return res2, nil
}

// Create stores a new object prepared with storage.PrepareObject.
func (s *ClusterStore) Create(res resources.ID, pending *storage.Object) (*storage.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, storage.ErrClusterDeleted
	}
	if s.getLocked(res, pending.Namespace, pending.Name) != nil {
		return nil, storage.ErrExists
	}
	var srev int64
	if s.persist != nil {
		var err error
		if srev, err = s.persist.Create(res, pending.Namespace, pending.Name, persistData(pending)); err != nil {
			return nil, &PersistError{err}
		}
	}
	s.rv++
	o := pending.Finalize(s.rv)
	o.StoreRev = srev
	s.putLocked(res, o, nil)
	s.objects++
	metrics.Resources.Inc()
	opCreate.Inc()
	s.emitLocked(&storage.Event{Type: watch.Added, Resource: res, Object: o})
	return o, nil
}

// Update replaces an object if its current resourceVersion equals expectedRV.
func (s *ClusterStore) Update(res resources.ID, pending *storage.Object, expectedRV uint64) (*storage.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, storage.ErrClusterDeleted
	}
	cur := s.getLocked(res, pending.Namespace, pending.Name)
	if cur == nil {
		return nil, storage.ErrNotFound
	}
	if cur.RV != expectedRV {
		opConflict.Inc()
		return nil, storage.ErrConflict
	}
	var srev int64
	if s.persist != nil {
		var err error
		if srev, err = s.persist.Update(res, pending.Namespace, pending.Name, persistData(pending), cur.StoreRev); err != nil {
			return nil, &PersistError{err}
		}
	}
	s.rv++
	o := pending.Finalize(s.rv)
	o.StoreRev = srev
	s.putLocked(res, o, cur)
	opUpdate.Inc()
	s.emitLocked(&storage.Event{Type: watch.Modified, Resource: res, Object: o, Prev: cur})
	return o, nil
}

// Delete removes an object if its current resourceVersion equals expectedRV (0 means any).
// final is the encoded deleted object (with RV sentinel) delivered to watchers; if nil the
// last stored state is used with a new resourceVersion assigned only to the event ordering.
func (s *ClusterStore) Delete(res resources.ID, namespace, name string, expectedRV uint64, final *storage.Object) (*storage.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, storage.ErrClusterDeleted
	}
	cur := s.getLocked(res, namespace, name)
	if cur == nil {
		return nil, storage.ErrNotFound
	}
	if expectedRV != 0 && cur.RV != expectedRV {
		opConflict.Inc()
		return nil, storage.ErrConflict
	}
	if s.persist != nil {
		if _, err := s.persist.Delete(res, namespace, name, cur.StoreRev); err != nil {
			return nil, &PersistError{err}
		}
	}
	s.rv++
	var o *storage.Object
	if final != nil {
		o = final.Finalize(s.rv)
	} else {
		o = cur.WithRV(s.rv)
	}
	t := s.tables[res]
	m := t.byNS[namespace]
	delete(m, name)
	if len(m) == 0 {
		delete(t.byNS, namespace)
	}
	t.count--
	s.unindexOwnersLocked(res, cur)
	s.objects--
	metrics.Resources.Dec()
	opDelete.Inc()
	s.emitLocked(&storage.Event{Type: watch.Deleted, Resource: res, Object: o})
	return o, nil
}

// table returns the table of a resource or nil (custom resource IDs may exceed the slice).
func (s *ClusterStore) table(res resources.ID) *table {
	if int(res) >= len(s.tables) {
		return nil
	}
	return s.tables[res]
}

func (s *ClusterStore) putLocked(res resources.ID, o, prev *storage.Object) {
	for int(res) >= len(s.tables) {
		s.tables = append(s.tables, nil)
	}
	t := s.tables[res]
	if t == nil {
		t = &table{byNS: map[string]map[string]*storage.Object{}}
		s.tables[res] = t
	}
	m := t.byNS[o.Namespace]
	if m == nil {
		m = map[string]*storage.Object{}
		t.byNS[o.Namespace] = m
	}
	m[o.Name] = o
	if prev == nil {
		t.count++
	} else {
		s.unindexOwnersLocked(res, prev)
	}
	if len(o.Owners) > 0 {
		if s.owners == nil {
			s.owners = map[types.UID]map[objRef]struct{}{}
		}
		ref := objRef{res, o.Namespace, o.Name}
		for _, ow := range o.Owners {
			d := s.owners[ow.UID]
			if d == nil {
				d = map[objRef]struct{}{}
				s.owners[ow.UID] = d
			}
			d[ref] = struct{}{}
		}
	}
}

func (s *ClusterStore) unindexOwnersLocked(res resources.ID, o *storage.Object) {
	ref := objRef{res, o.Namespace, o.Name}
	for _, ow := range o.Owners {
		if d := s.owners[ow.UID]; d != nil {
			delete(d, ref)
			if len(d) == 0 {
				delete(s.owners, ow.UID)
			}
		}
	}
}

// Ref identifies a stored object.
type Ref struct {
	Resource  resources.ID
	Namespace string
	Name      string
}

// Dependents returns objects whose ownerReferences contain the owner UID.
func (s *ClusterStore) Dependents(owner types.UID) []Ref {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d := s.owners[owner]
	out := make([]Ref, 0, len(d))
	for r := range d {
		out = append(out, Ref{r.res, r.namespace, r.name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Resource != out[j].Resource {
			return out[i].Resource < out[j].Resource
		}
		return key(out[i].Namespace, out[i].Name) < key(out[j].Namespace, out[j].Name)
	})
	return out
}

// NamespaceObjects returns references of all objects in a namespace for the given resources.
func (s *ClusterStore) NamespaceObjects(namespace string) []Ref {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Ref
	for id, t := range s.tables {
		if t == nil {
			continue
		}
		for name := range t.byNS[namespace] {
			out = append(out, Ref{resources.ID(id), namespace, name})
		}
	}
	return out
}

// emitLocked records an event in history, dispatches it to watchers and the hook.
func (s *ClusterStore) emitLocked(ev *storage.Event) {
	now := time.Now().UnixNano()
	ev.UnixNano = now
	// History entries do not keep the previous object version (it would double the retained
	// memory); replays use conservative selector semantics (see Watcher.filter).
	hist := ev
	if ev.Prev != nil {
		hist = &storage.Event{Type: ev.Type, Resource: ev.Resource, Object: ev.Object, UnixNano: now}
	}
	if dropped, ok := s.history.push(hist, s.opts.HistorySize); ok {
		s.compacted = dropped
	}
	s.expireLocked(now)
	if ws := s.watchers[ev.Resource]; len(ws) > 0 {
		alive := ws[:0]
		for _, w := range ws {
			if w.dispatch(ev) {
				alive = append(alive, w)
			}
		}
		for i := len(alive); i < len(ws); i++ {
			ws[i] = nil
		}
		if len(alive) == 0 {
			delete(s.watchers, ev.Resource)
		} else {
			s.watchers[ev.Resource] = alive
		}
	}
	if s.hook != nil {
		s.hook(s, ev)
	}
}

func (s *ClusterStore) expireLocked(now int64) {
	if s.opts.HistoryTTL <= 0 {
		return
	}
	limit := now - int64(s.opts.HistoryTTL)
	for {
		e := s.history.front()
		if e == nil || e.UnixNano >= limit {
			return
		}
		s.compacted = e.Object.RV
		s.history.pop()
	}
}

// Compact drops expired history; called periodically by a single shared sweeper so idle
// clusters release old object versions.
func (s *ClusterStore) Compact(now time.Time) {
	s.mu.Lock()
	s.expireLocked(now.UnixNano())
	s.mu.Unlock()
}

// Close deletes all data and terminates watchers. The store is unusable afterwards.
func (s *ClusterStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.persist != nil {
		// The cluster is gone either way; a failed external delete leaves keys behind that
		// a later create of the same name reports as conflicts.
		if err := s.persist.DeleteCluster(); err != nil {
			persistFailures.Inc()
		}
	}
	s.closed = true
	metrics.Resources.Sub(float64(s.objects))
	s.objects = 0
	for _, ws := range s.watchers {
		for _, w := range ws {
			w.terminate(storage.ErrClusterDeleted, "cluster_deleted")
		}
	}
	s.watchers = nil
	s.tables = nil
	s.owners = nil
	s.history = ring{}
}

// Reset removes all objects (watchers are terminated so clients relist) and keeps the store
// usable. Used by "reset cluster".
func (s *ClusterStore) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.persist != nil {
		if err := s.persist.DeleteCluster(); err != nil {
			persistFailures.Inc()
		}
	}
	metrics.Resources.Sub(float64(s.objects))
	s.objects = 0
	for _, ws := range s.watchers {
		for _, w := range ws {
			w.terminate(storage.ErrGone, "cluster_reset")
		}
	}
	s.watchers = nil
	s.tables = make([]*table, len(s.tables))
	s.owners = nil
	s.history = ring{}
	s.rv++
	s.compacted = s.rv
}

// TerminateWatches ends all open watches (simulated connection loss); clients re-watch.
func (s *ClusterStore) TerminateWatches(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ws := range s.watchers {
		for _, w := range ws {
			w.terminate(storage.ErrGone, reason)
		}
	}
	s.watchers = nil
}

// ExpireHistory drops the event history (simulated etcd compaction, task 15): watches and
// paginated lists that resume from a resourceVersion older than the current one get 410 Gone
// and clients relist. Open watches are not affected.
func (s *ClusterStore) ExpireHistory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	// Advance the RV so every resourceVersion handed out so far is strictly older.
	s.rv++
	s.history = ring{}
	s.compacted = s.rv
	s.expiredBefore = s.rv
}

// ContinueExpired reports whether a list continue token issued at rv is no longer valid.
func (s *ClusterStore) ContinueExpired(rv uint64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return rv < s.expiredBefore
}

// DeleteAll removes every object of a resource without per-object semantics (used to drop
// instances of a custom resource whose definition no longer exists). Watchers receive DELETED.
func (s *ClusterStore) DeleteAll(res resources.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.table(res)
	if t == nil || s.closed {
		return
	}
	if s.persist != nil {
		if err := s.persist.DeleteResource(res); err != nil {
			persistFailures.Inc()
		}
	}
	for ns, m := range t.byNS {
		for name, o := range m {
			s.rv++
			s.unindexOwnersLocked(res, o)
			delete(m, name)
			t.count--
			s.objects--
			metrics.Resources.Dec()
			s.emitLocked(&storage.Event{Type: watch.Deleted, Resource: res, Object: o.WithRV(s.rv)})
		}
		delete(t.byNS, ns)
	}
}
