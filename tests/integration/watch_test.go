package integration

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
)

func cmName(i int) string { return fmt.Sprintf("w-%03d", i) }

func TestWatchEventsOrderAndResume(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	// Bootstrap objects are created asynchronously; watch only the test's own changes.
	eventually(t, 10*time.Second, "bootstrap ConfigMap", func() (bool, error) {
		_, err := cs.CoreV1().ConfigMaps("default").Get(ctx, "kube-root-ca.crt", metav1.GetOptions{})
		return err == nil, err
	})
	l, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{ResourceVersion: l.ResourceVersion})
	if err != nil {
		t.Fatal(err)
	}
	cm, _ := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "a"}}, metav1.CreateOptions{})
	cm.Data = map[string]string{"x": "1"}
	cm, _ = cs.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{})
	_ = cs.CoreV1().ConfigMaps("default").Delete(ctx, "a", metav1.DeleteOptions{})
	want := []watch.EventType{watch.Added, watch.Modified, watch.Deleted}
	var lastRV int
	for i, typ := range want {
		select {
		case ev := <-w.ResultChan():
			o := ev.Object.(*corev1.ConfigMap)
			rv, _ := strconv.Atoi(o.ResourceVersion)
			if ev.Type != typ || o.Name != "a" || rv <= lastRV {
				t.Fatalf("event %d: got %s %s rv=%d (last %d)", i, ev.Type, o.Name, rv, lastRV)
			}
			lastRV = rv
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %s", typ)
		}
	}
	w.Stop()
	// Resume from the RV of the ADDED event replays MODIFIED and DELETED.
	w2, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{ResourceVersion: cm.ResourceVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Stop()
	select {
	case ev := <-w2.ResultChan():
		if ev.Type != watch.Deleted {
			t.Fatalf("resume: want DELETED, got %s", ev.Type)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resume timeout")
	}
}

func TestWatchTooOldResourceVersion(t *testing.T) {
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	for i := 0; i < 300; i++ { // history holds 128 events per cluster by default
		if _, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: cmName(i)}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	_ = c
	w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{ResourceVersion: "2"})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	select {
	case ev := <-w.ResultChan():
		if ev.Type != watch.Error {
			t.Fatalf("want ERROR event, got %s", ev.Type)
		}
		if st, ok := ev.Object.(*metav1.Status); !ok || st.Code != 410 {
			t.Fatalf("want 410 status, got %#v", ev.Object)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
}

func TestWatchSelectorTransitions(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{LabelSelector: "sel=yes", ResourceVersion: "0"})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	cm, _ := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "t", Labels: map[string]string{"sel": "no"}}}, metav1.CreateOptions{})
	cm.Labels["sel"] = "yes"
	cm, _ = cs.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{})
	cm.Labels["sel"] = "no"
	_, _ = cs.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{})
	for _, typ := range []watch.EventType{watch.Added, watch.Deleted} {
		select {
		case ev := <-w.ResultChan():
			if ev.Type != typ {
				t.Fatalf("want %s, got %s", typ, ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %s", typ)
		}
	}
}

func TestWatchListSendInitialEvents(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	for i := 0; i < 5; i++ {
		if _, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: cmName(i)}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{
		SendInitialEvents: ptr.To(true), AllowWatchBookmarks: true,
		ResourceVersionMatch: metav1.ResourceVersionMatchNotOlderThan,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	added := 0
	for {
		select {
		case ev := <-w.ResultChan():
			switch ev.Type {
			case watch.Added:
				added++
			case watch.Bookmark:
				o := ev.Object.(*corev1.ConfigMap)
				if o.Annotations["k8s.io/initial-events-end"] != "true" {
					t.Fatalf("bookmark without initial-events-end annotation: %+v", o.ObjectMeta)
				}
				if added != 6 { // 5 + kube-root-ca.crt
					t.Fatalf("initial events: %d", added)
				}
				return
			default:
				t.Fatalf("unexpected %s", ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timeout")
		}
	}
}

// TestInformerConsistency drives a client-go informer through concurrent writes and a forced
// disconnect (cluster reset) and checks its cache converges to the server state.
func TestInformerConsistency(t *testing.T) {
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	f := informers.NewSharedInformerFactoryWithOptions(cs, 0, informers.WithNamespace("default"))
	inf := f.Core().V1().ConfigMaps().Informer()
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.Start(ictx.Done())
	if !cache.WaitForCacheSync(ictx.Done(), inf.HasSynced) {
		t.Fatal("cache sync")
	}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				name := fmt.Sprintf("c-%d-%d", w, i)
				cm, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{})
				if err != nil {
					t.Error(err)
					return
				}
				if i%3 == 0 {
					cm.Data = map[string]string{"i": strconv.Itoa(i)}
					_, _ = cs.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{})
				}
				if i%5 == 0 {
					_ = cs.CoreV1().ConfigMaps("default").Delete(ctx, name, metav1.DeleteOptions{})
				}
			}
		}(w)
	}
	wg.Wait()
	check := func(stage string) {
		eventually(t, 10*time.Second, "informer converged "+stage, func() (bool, error) {
			l, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{})
			if err != nil {
				return false, err
			}
			keys := inf.GetStore().ListKeys()
			if len(keys) != len(l.Items) {
				return false, fmt.Errorf("informer %d vs server %d", len(keys), len(l.Items))
			}
			for _, it := range l.Items {
				o, ok, _ := inf.GetStore().GetByKey("default/" + it.Name)
				if !ok || o.(*corev1.ConfigMap).ResourceVersion != it.ResourceVersion {
					return false, fmt.Errorf("mismatch for %s", it.Name)
				}
			}
			return true, nil
		})
	}
	check("after writes")
	// Reset terminates watches: the informer must relist and converge to the re-bootstrapped state.
	if err := sim.Clusters.Reset(c.Name); err != nil {
		t.Fatal(err)
	}
	check("after reset")
}

func TestWatchTerminatedOnClusterDeletion(t *testing.T) {
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	w, err := cs.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	// Drain initial events.
	drain := time.After(500 * time.Millisecond)
loop:
	for {
		select {
		case <-w.ResultChan():
		case <-drain:
			break loop
		}
	}
	if err := sim.Clusters.Delete(c.Name); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-w.ResultChan():
		for ok {
			_, ok = <-w.ResultChan()
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch not terminated after cluster deletion")
	}
	_, err = cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("deleted cluster list: %v", err)
	}
}
