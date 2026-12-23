package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

const initialEventsAnnotation = "k8s.io/initial-events-end"

func (x *reqCtx) watch() error {
	out := negotiate(x.r.Header.Get("Accept"))
	if out == outNotAcceptable {
		return notAcceptable()
	}
	pred, err := x.predicate()
	if err != nil {
		return err
	}
	opts := memory.WatchOptions{Namespace: x.ri.Namespace, Pred: pred}
	rvParam := x.param("resourceVersion")
	sendInitial := x.param("sendInitialEvents") == "true"
	bookmarks := x.param("allowWatchBookmarks") == "true"
	if x.param("sendInitialEvents") != "" {
		if x.param("resourceVersionMatch") != "NotOlderThan" {
			return apierrors.NewInvalid(x.res.GVK.GroupKind(), "", nil)
		}
	}
	switch {
	case sendInitial || rvParam == "" || rvParam == "0":
		opts.Mode = memory.WatchInitialEvents
	default:
		rv, err := strconv.ParseUint(rvParam, 10, 64)
		if err != nil {
			return apierrors.NewBadRequest(fmt.Sprintf("invalid resource version: %s", rvParam))
		}
		opts.Mode, opts.FromRV = memory.WatchFromRV, rv
	}
	timeout := x.s.opts.WatchTimeout
	if t := x.param("timeoutSeconds"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n < 0 {
			return apierrors.NewBadRequest("invalid timeoutSeconds")
		}
		if n > 0 {
			timeout = time.Duration(n) * time.Second
		}
	} else {
		// Spread reconnects like kube-apiserver (minRequestTimeout * [1,2)).
		timeout += time.Duration(rand.Int64N(int64(timeout)))
	}

	w := x.w
	flusher, ok := w.(http.Flusher)
	if !ok {
		return apierrors.NewInternalError(errors.New("streaming unsupported"))
	}
	wt, err := x.store().Watch(x.res.ID, opts)
	if err != nil {
		if errors.Is(err, storage.ErrGone) {
			// kube-apiserver answers 200 with a single ERROR event (410 Gone).
			w.Header().Set("Content-Type", mimeJSON)
			w.WriteHeader(http.StatusOK)
			x.writeErrorEvent(apierrors.NewResourceExpired(fmt.Sprintf("too old resource version: %s (%d)", rvParam, x.store().ResourceVersion())))
			flusher.Flush()
			return nil
		}
		if errors.Is(err, storage.ErrTooLarge) {
			return apierrors.NewTimeoutError(fmt.Sprintf("Too large resource version: %s, current: %d", rvParam, x.store().ResourceVersion()), 1)
		}
		return registryErr(x, err)
	}
	defer wt.Stop()

	w.Header().Set("Content-Type", mimeJSON)
	w.Header().Set("Cache-Control", "no-cache, private")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ctx, cancel := context.WithTimeout(x.r.Context(), timeout)
	defer cancel()
	// Fault profile (task 15): end the watch early, cleanly or abruptly.
	var faultC <-chan time.Time
	var fault cluster.WatchDecision
	if x.c.HasFaults() {
		if fault = x.c.DecideWatch(); fault.After > 0 && fault.After < timeout {
			t := time.NewTimer(fault.After)
			defer t.Stop()
			faultC = t.C
		}
	}
	var bookmarkC <-chan time.Time
	if bookmarks {
		t := time.NewTicker(x.s.opts.BookmarkInterval)
		defer t.Stop()
		bookmarkC = t.C
	}
	enc := &eventWriter{x: x, out: out}
	var batch []storage.Event
	initialLeft := -1 // events before the initial-events-end bookmark
	if sendInitial {
		initialLeft = wt.InitialCount
	}
	for {
		select {
		case <-faultC:
			endWatchFault(fault)
			return nil
		default:
		}
		batch, err = wt.TryNext(batch)
		if err != nil {
			// Terminated by the server (slow consumer, reset, cluster deleted): close the
			// stream; clients rewatch from their last resourceVersion or relist.
			return nil
		}
		if len(batch) > 0 || initialLeft == 0 {
			now := time.Now().UnixNano()
			for i := range batch {
				if initialLeft == 0 {
					if enc.bookmark(wt.InitialRV, true) != nil {
						return nil
					}
					initialLeft = -1
				}
				if enc.write(&batch[i]) != nil {
					return nil
				}
				if initialLeft > 0 {
					initialLeft--
				} else if batch[i].UnixNano > 0 {
					metrics.WatchDeliveryLatency.Observe(float64(now-batch[i].UnixNano) / 1e9)
				}
				batch[i] = storage.Event{}
			}
			if initialLeft == 0 {
				if enc.bookmark(wt.InitialRV, true) != nil {
					return nil
				}
				initialLeft = -1
			}
			metrics.WatchEvents.Add(float64(len(batch)))
			flusher.Flush()
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-faultC:
			endWatchFault(fault)
			return nil
		case <-wt.Notify():
		case <-bookmarkC:
			if rv, ok := wt.BookmarkRV(); ok {
				if enc.bookmark(rv, false) != nil {
					return nil
				}
				flusher.Flush()
			}
		}
	}
}

// endWatchFault records an injected watch disruption; a drop resets the stream (no final chunk).
func endWatchFault(d cluster.WatchDecision) {
	if d.Drop {
		metrics.WatchTerminated.WithLabelValues("fault_drop").Inc()
		panic(http.ErrAbortHandler)
	}
	metrics.WatchTerminated.WithLabelValues("fault_disconnect").Inc()
}

func registryErr(x *reqCtx, err error) error {
	if errors.Is(err, storage.ErrClusterDeleted) {
		return apierrors.NewServiceUnavailable("cluster is being deleted")
	}
	return apierrors.NewInternalError(err)
}

type eventWriter struct {
	x   *reqCtx
	out outputKind
	buf bytes.Buffer
}

func (e *eventWriter) write(ev *storage.Event) error {
	b := &e.buf
	b.Reset()
	b.WriteString(`{"type":"`)
	b.WriteString(string(ev.Type))
	b.WriteString(`","object":`)
	switch e.out {
	case outTable:
		t, err := e.x.s.table(e.x.res, []*storage.Object{ev.Object}, strconv.FormatUint(ev.Object.RV, 10), e.x.param("includeObject"))
		if err != nil {
			return err
		}
		t.ColumnDefinitions = nil // kubectl only needs definitions from the first (list) response
		if ev.Type == watch.Added || ev.Type == watch.Modified || ev.Type == watch.Deleted {
			tb, _ := json.Marshal(t)
			b.Write(tb)
		}
	case outPartialMetadata:
		pm, err := partialMetadata(ev.Object)
		if err != nil {
			return err
		}
		b.Write(pm)
	default:
		b.Write(ev.Object.AppendWithPrefix(b.AvailableBuffer(), e.x.res.ObjectPrefix()))
	}
	b.WriteString("}\n")
	_, err := e.x.w.Write(b.Bytes())
	return err
}

func (e *eventWriter) bookmark(rv uint64, initialEnd bool) error {
	ann := ""
	if initialEnd {
		ann = `,"annotations":{"` + initialEventsAnnotation + `":"true"}`
	}
	kind, apiVersion := e.x.res.GVK.Kind, e.x.res.GVR.GroupVersion().String()
	switch e.out {
	case outTable:
		kind, apiVersion = "Table", "meta.k8s.io/v1"
	case outPartialMetadata:
		kind, apiVersion = "PartialObjectMetadata", "meta.k8s.io/v1"
	}
	_, err := fmt.Fprintf(e.x.w, `{"type":"BOOKMARK","object":{"kind":%q,"apiVersion":%q,"metadata":{"resourceVersion":"%d"%s}}}`+"\n", kind, apiVersion, rv, ann)
	return err
}

func (x *reqCtx) writeErrorEvent(err error) {
	st := toStatus(err)
	b, _ := json.Marshal(st)
	fmt.Fprintf(x.w, `{"type":"ERROR","object":%s}`+"\n", b)
}
