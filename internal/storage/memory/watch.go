package memory

import (
	"context"
	"sync"

	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
)

// WatchMode selects how a watch starts.
type WatchMode int

const (
	// WatchFromRV replays history after the given resourceVersion.
	WatchFromRV WatchMode = iota
	// WatchInitialEvents starts with synthetic ADDED events for all current objects.
	WatchInitialEvents
)

// WatchOptions configure a watch.
type WatchOptions struct {
	Namespace string
	Pred      *storage.Predicate
	Mode      WatchMode
	FromRV    uint64
}

// Watcher receives events for one resource of one cluster. Its buffer is bounded: when a
// consumer falls behind by more than the configured number of live events the watch is
// terminated (the client relists/rewatches, as with kube-apiserver's cacher).
type Watcher struct {
	store *ClusterStore
	res   resources.ID
	ns    string
	pred  *storage.Predicate

	mu     sync.Mutex
	buf    []storage.Event
	limit  int
	notify chan struct{}
	err    error
	done   bool
	// InitialRV is the store resourceVersion at registration time.
	InitialRV uint64
	// InitialCount is the number of initial (synthetic or replayed) events queued at
	// registration; they precede all live events.
	InitialCount int
}

// Watch registers a watcher. Registration and initial event collection happen atomically with
// respect to writes, so no event is lost or duplicated between the initial state and the
// live stream.
func (s *ClusterStore) Watch(res resources.ID, opts WatchOptions) (*Watcher, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, storage.ErrClusterDeleted
	}
	w := &Watcher{store: s, res: res, ns: opts.Namespace, pred: opts.Pred, notify: make(chan struct{}, 1), InitialRV: s.rv}
	switch opts.Mode {
	case WatchInitialEvents:
		if t := s.tables[res]; t != nil {
			add := func(o *storage.Object) {
				if w.pred.Matches(o) {
					w.buf = append(w.buf, storage.Event{Type: watch.Added, Resource: res, Object: o})
				}
			}
			if opts.Namespace != "" {
				for _, o := range t.byNS[opts.Namespace] {
					add(o)
				}
			} else {
				for _, m := range t.byNS {
					for _, o := range m {
						add(o)
					}
				}
			}
		}
	case WatchFromRV:
		if opts.FromRV > s.rv {
			return nil, storage.ErrTooLarge
		}
		if opts.FromRV < s.compacted {
			return nil, storage.ErrGone
		}
		s.history.each(func(ev *storage.Event) {
			if ev.Resource == res && ev.Object.RV > opts.FromRV {
				if e, ok := w.filter(ev); ok {
					w.buf = append(w.buf, e)
				}
			}
		})
	}
	w.InitialCount = len(w.buf)
	w.limit = len(w.buf) + s.opts.WatchBuffer
	if s.watchers == nil {
		s.watchers = map[resources.ID][]*Watcher{}
	}
	s.watchers[res] = append(s.watchers[res], w)
	metrics.WatchConnections.Inc()
	return w, nil
}

// filter converts a store event into the event seen by this watcher, handling namespace and
// selector transitions (an object leaving the selector is reported as DELETED, entering as
// ADDED).
func (w *Watcher) filter(ev *storage.Event) (storage.Event, bool) {
	if w.ns != "" && ev.Object.Namespace != w.ns {
		return storage.Event{}, false
	}
	if w.pred.Empty() {
		return *ev, true
	}
	cur := w.pred.Matches(ev.Object)
	switch ev.Type {
	case watch.Modified:
		if ev.Prev == nil {
			// Replayed from history (previous version not retained): report MODIFIED for a
			// matching object and DELETED for a non-matching one. Informers treat both as
			// idempotent upsert/delete, so the resulting cache is correct.
			if cur {
				return *ev, true
			}
			return storage.Event{Type: watch.Deleted, Resource: ev.Resource, Object: ev.Object, UnixNano: ev.UnixNano}, true
		}
		prev := w.pred.Matches(ev.Prev)
		switch {
		case cur && prev:
			return *ev, true
		case cur && !prev:
			return storage.Event{Type: watch.Added, Resource: ev.Resource, Object: ev.Object, UnixNano: ev.UnixNano}, true
		case !cur && prev:
			return storage.Event{Type: watch.Deleted, Resource: ev.Resource, Object: ev.Object, UnixNano: ev.UnixNano}, true
		}
		return storage.Event{}, false
	default:
		return *ev, cur
	}
}

// dispatch is called with the store lock held. It returns false when the watcher has been
// terminated and must be removed from the store.
func (w *Watcher) dispatch(ev *storage.Event) bool {
	e, ok := w.filter(ev)
	if !ok {
		return true
	}
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return false
	}
	if len(w.buf) >= w.limit {
		w.mu.Unlock()
		w.terminate(storage.ErrGone, "slow_consumer")
		return false
	}
	w.buf = append(w.buf, e)
	w.mu.Unlock()
	select {
	case w.notify <- struct{}{}:
	default:
	}
	return true
}

func (w *Watcher) terminate(err error, reason string) {
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return
	}
	w.done = true
	w.err = err
	w.buf = nil
	w.mu.Unlock()
	metrics.WatchTerminated.WithLabelValues(reason).Inc()
	metrics.WatchConnections.Dec()
	select {
	case w.notify <- struct{}{}:
	default:
	}
}

func (s *ClusterStore) removeLocked(w *Watcher) {
	ws := s.watchers[w.res]
	for i, x := range ws {
		if x == w {
			ws[i] = ws[len(ws)-1]
			ws[len(ws)-1] = nil
			ws = ws[:len(ws)-1]
			break
		}
	}
	if len(ws) == 0 {
		delete(s.watchers, w.res)
	} else {
		s.watchers[w.res] = ws
	}
}

// TryNext returns pending events without blocking (ownership transferred to the caller, dst
// is reused). A non-nil error means the watch was terminated by the store.
func (w *Watcher) TryNext(dst []storage.Event) ([]storage.Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		out := append(dst[:0], w.buf...)
		for i := range w.buf {
			w.buf[i] = storage.Event{}
		}
		w.buf = w.buf[:0]
		if cap(w.buf) > 64 {
			w.buf = nil
		}
		return out, nil
	}
	if w.done {
		if w.err == nil {
			return nil, storage.ErrGone
		}
		return nil, w.err
	}
	return dst[:0], nil
}

// Next blocks until events are available, the watch is terminated or ctx is done.
func (w *Watcher) Next(ctx context.Context, dst []storage.Event) ([]storage.Event, error) {
	for {
		out, err := w.TryNext(dst)
		if err != nil || len(out) > 0 {
			return out, err
		}
		select {
		case <-w.notify:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Notify returns a channel signalled when events may be available.
func (w *Watcher) Notify() <-chan struct{} { return w.notify }

// BookmarkRV returns a resourceVersion safe to report in a BOOKMARK event: all events up to
// it have been handed to the consumer. ok is false while events are still pending.
func (w *Watcher) BookmarkRV() (uint64, bool) {
	w.store.mu.RLock()
	defer w.store.mu.RUnlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 || w.done {
		return 0, false
	}
	return w.store.rv, true
}

// Stop unregisters the watcher. Safe to call multiple times.
func (w *Watcher) Stop() {
	w.store.mu.Lock()
	defer w.store.mu.Unlock()
	w.mu.Lock()
	done := w.done
	w.done = true
	w.err = storage.ErrGone
	w.buf = nil
	w.mu.Unlock()
	if !done {
		metrics.WatchConnections.Dec()
		w.store.removeLocked(w)
	}
}

// PendingWatchEvents returns the number of undelivered events across this cluster's watchers.
func (s *ClusterStore) PendingWatchEvents() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, ws := range s.watchers {
		for _, w := range ws {
			w.mu.Lock()
			n += len(w.buf)
			w.mu.Unlock()
		}
	}
	return n
}
