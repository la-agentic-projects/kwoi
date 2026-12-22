package integration

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
)

// Task 15: watch disruptions. Real client-go informers must recover from each disruption type
// without missing or duplicating events; the informer cache is checked against a final LIST.

// trackedInformer records ConfigMap events and flags duplicate ADDs (an ADD for an object the
// informer already holds) and out-of-order updates.
type trackedInformer struct {
	mu      sync.Mutex
	present map[string]string // name -> last seen resourceVersion
	errs    []string
	store   cache.Store
}

func startInformer(t *testing.T, cs kubernetes.Interface) *trackedInformer {
	t.Helper()
	ti := &trackedInformer{present: map[string]string{}}
	f := informers.NewSharedInformerFactoryWithOptions(cs, 0, informers.WithNamespace("default"))
	inf := f.Core().V1().ConfigMaps().Informer()
	_, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj any) {
			cm := obj.(*corev1.ConfigMap)
			ti.mu.Lock()
			defer ti.mu.Unlock()
			if _, ok := ti.present[cm.Name]; ok {
				ti.errs = append(ti.errs, "duplicate ADD for "+cm.Name)
			}
			ti.present[cm.Name] = cm.ResourceVersion
		},
		UpdateFunc: func(_, obj any) {
			cm := obj.(*corev1.ConfigMap)
			ti.mu.Lock()
			defer ti.mu.Unlock()
			if _, ok := ti.present[cm.Name]; !ok {
				ti.errs = append(ti.errs, "UPDATE for unknown "+cm.Name)
			}
			ti.present[cm.Name] = cm.ResourceVersion
		},
		DeleteFunc: func(obj any) {
			if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = d.Obj
			}
			cm := obj.(*corev1.ConfigMap)
			ti.mu.Lock()
			defer ti.mu.Unlock()
			delete(ti.present, cm.Name)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ti.store = inf.GetStore()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); f.Shutdown() })
	f.Start(stop)
	if !cache.WaitForCacheSync(stop, inf.HasSynced) {
		t.Fatal("informer did not sync")
	}
	return ti
}

// churn creates, updates and deletes ConfigMaps until ctx ends.
func churn(ctx context.Context, t *testing.T, cs kubernetes.Interface) {
	cms := cs.CoreV1().ConfigMaps("default")
	for i := 0; ctx.Err() == nil; i++ {
		name := fmt.Sprintf("churn-%02d", i%25)
		switch (i / 25) % 3 {
		case 0:
			_, _ = cms.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name}, Data: map[string]string{"i": fmt.Sprint(i)}}, metav1.CreateOptions{})
		case 1:
			if cm, err := cms.Get(ctx, name, metav1.GetOptions{}); err == nil {
				cm.Data = map[string]string{"i": fmt.Sprint(i)}
				_, _ = cms.Update(ctx, cm, metav1.UpdateOptions{})
			}
		case 2:
			if i%2 == 0 { // keep some objects to the end
				_ = cms.Delete(ctx, name, metav1.DeleteOptions{})
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// verifyConsistent waits until the informer cache equals a fresh LIST (names and RVs).
func (ti *trackedInformer) verifyConsistent(t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	var diff string
	eventually(t, 20*time.Second, "informer cache matches LIST", func() (bool, error) {
		list, err := cs.CoreV1().ConfigMaps("default").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		want := map[string]string{}
		for _, cm := range list.Items {
			want[cm.Name] = cm.ResourceVersion
		}
		ti.mu.Lock()
		defer ti.mu.Unlock()
		diff = ""
		if len(ti.present) != len(want) {
			diff = fmt.Sprintf("handler view has %d objects, LIST %d", len(ti.present), len(want))
		}
		for n, rv := range want {
			if ti.present[n] != rv {
				diff = fmt.Sprintf("%s: handler rv %q, LIST rv %q", n, ti.present[n], rv)
			}
			o, ok, _ := ti.store.GetByKey("default/" + n)
			if !ok || o.(*corev1.ConfigMap).ResourceVersion != rv {
				diff = "informer store differs for " + n
			}
		}
		return diff == "", fmt.Errorf("%s", diff)
	})
	ti.mu.Lock()
	defer ti.mu.Unlock()
	if len(ti.errs) > 0 {
		t.Fatalf("event errors: %v", ti.errs)
	}
}

func counter(c prometheus.Counter) float64 {
	var m dto.Metric
	_ = c.Write(&m)
	return m.GetCounter().GetValue()
}

func terminated(reason string) float64 {
	return counter(metrics.WatchTerminated.WithLabelValues(reason))
}

// relistCounter wraps a client's transport and counts full relists: plain LISTs and
// WatchList streams (sendInitialEvents=true), which client-go 1.34 informers use.
type relistCounter struct {
	mu sync.Mutex
	n  int
}

func (rc *relistCounter) get() int { rc.mu.Lock(); defer rc.mu.Unlock(); return rc.n }

type countingRT struct {
	next http.RoundTripper
	rc   *relistCounter
}

func (c countingRT) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.URL.Query()
	if r.Method == http.MethodGet && (q.Get("sendInitialEvents") == "true" || (q.Get("watch") == "" && !strings.Contains(r.URL.Path, "/configmaps/"))) {
		c.rc.mu.Lock()
		c.rc.n++
		c.rc.mu.Unlock()
	}
	return c.next.RoundTrip(r)
}

func TestWatchDisruption(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		dur    time.Duration // churn duration; longer where client-go backs off
		min    float64       // minimum terminated watches (default 3)
		faults *cluster.Faults
		action func(c *cluster.Cluster) // repeated during churn
	}{
		{name: "clean-disconnect", reason: "fault_disconnect",
			faults: &cluster.Faults{WatchDisconnectAfter: ms(150 * time.Millisecond), WatchDisconnectJitter: ms(50 * time.Millisecond)}},
		{name: "abrupt-drop", reason: "fault_drop", dur: 10 * time.Second, min: 2,
			faults: &cluster.Faults{WatchDisconnectAfter: ms(150 * time.Millisecond), WatchDropRate: 1}},
		{name: "watch-reset", reason: "admin_reset",
			action: func(c *cluster.Cluster) { c.Store.TerminateWatches("admin_reset") }},
		{name: "expire-history", reason: "admin_reset", dur: 10 * time.Second,
			action: func(c *cluster.Cluster) { c.Store.ExpireHistory(); c.Store.TerminateWatches("admin_reset") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rc := newCluster(t, 0)
			cs, _ := clients(t, rc)
			relists := &relistCounter{}
			irc := *rc
			irc.WrapTransport = func(rt http.RoundTripper) http.RoundTripper { return countingRT{next: rt, rc: relists} }
			ics, _ := clients(t, &irc)
			ti := startInformer(t, ics)
			before, listsBefore := terminated(tc.reason), relists.get()
			if tc.faults != nil {
				setFaults(t, c, tc.faults)
			}
			// After an abrupt drop or a 410, client-go's reflector backs off (800ms, doubling)
			// before it relists, so these disruptions happen less often than clean closes.
			dur := tc.dur
			if dur == 0 {
				dur = 4 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), dur)
			defer cancel()
			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); churn(ctx, t, cs) }()
			if tc.action != nil {
				for ctx.Err() == nil {
					time.Sleep(300 * time.Millisecond)
					tc.action(c)
				}
			}
			wg.Wait()
			setFaults(t, c, &cluster.Faults{})
			ti.verifyConsistent(t, cs)
			n := terminated(tc.reason) - before
			t.Logf("%s: %v watches terminated, %d relists", tc.reason, n, relists.get()-listsBefore)
			min := tc.min
			if min == 0 {
				min = 3
			}
			if n < min {
				t.Fatalf("kwoi_watch_terminated_total{reason=%q} grew by %v, want >= %v", tc.reason, n, min)
			}
			if tc.name == "expire-history" && relists.get()-listsBefore < 3 {
				t.Fatal("expired history must force informers to relist")
			}
		})
	}
}

func TestWatchDisruptionExpiredContinue(t *testing.T) {
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprint("p", i)}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil || page.Continue == "" {
		t.Fatalf("first page: %v %q", err, page.Continue)
	}
	rv := page.ResourceVersion
	c.Store.ExpireHistory()
	if _, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{Limit: 1, Continue: page.Continue}); !apierrors.IsResourceExpired(err) {
		t.Fatalf("continue after expiry: %v", err)
	}
	w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{ResourceVersion: rv})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	ev := <-w.ResultChan()
	if st, ok := ev.Object.(*metav1.Status); !ok || st.Code != 410 {
		t.Fatalf("watch from expired RV: %+v", ev)
	}
	// New pagination starting after the expiry works.
	page, err = cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{Limit: 1, Continue: page.Continue}); err != nil {
		t.Fatalf("fresh continue: %v", err)
	}
}

// TestWatchDisruptionNoLeak forces 10,000 watch disconnects over HTTPS and checks that
// goroutines, open watch streams and heap return to baseline.
func TestWatchDisruptionNoLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in -short mode")
	}
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	const perRound, rounds = 100, 100
	base, _ := goroutinesSettled(0, 1<<30)
	watchBase := metrics.Gauge(metrics.WatchConnections)
	var ms0 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	before := terminated("admin_reset")

	ctx := context.Background()
	for r := 0; r < rounds; r++ {
		var wg sync.WaitGroup
		for i := 0; i < perRound; i++ {
			w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range w.ResultChan() {
				}
			}()
		}
		eventually(t, 5*time.Second, "watches registered", func() (bool, error) {
			n := metrics.Gauge(metrics.WatchConnections) - watchBase
			return n == perRound, fmt.Errorf("%v open", n)
		})
		c.Store.TerminateWatches("admin_reset")
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("round %d: watches did not end after reset", r)
		}
	}
	if n := terminated("admin_reset") - before; n != perRound*rounds {
		t.Fatalf("terminated %v watches, want %d", n, perRound*rounds)
	}
	if n := metrics.Gauge(metrics.WatchConnections); n != watchBase {
		t.Fatalf("open watches %v, baseline %v", n, watchBase)
	}
	if n, ok := goroutinesSettled(base, 20); !ok {
		buf := make([]byte, 1<<20)
		t.Fatalf("goroutine leak: baseline %d, now %d\n%s", base, n, buf[:runtime.Stack(buf, true)])
	}
	var ms1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms1)
	t.Logf("heap in use: %.1f MiB -> %.1f MiB after %d disconnects", float64(ms0.HeapInuse)/(1<<20), float64(ms1.HeapInuse)/(1<<20), perRound*rounds)
	if ms1.HeapInuse > ms0.HeapInuse+32<<20 {
		t.Fatalf("heap grew by %d MiB", (ms1.HeapInuse-ms0.HeapInuse)>>20)
	}
}
