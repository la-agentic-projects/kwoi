package app

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/scenario"
)

// Churn reaches clients as ordinary watch events of the changed objects.
func TestChurnScenarioWithEngine(t *testing.T) {
	ctx := context.Background()
	a := startTestApp(t, "", false)
	defer stopTestApp(t, a)
	cfg := a.Clusters.Defaults()
	cfg.Nodes = 2
	c, err := a.Clusters.Create("churny", cfg)
	if err != nil {
		t.Fatal(err)
	}
	cs := clientFor(a, c.Name, c.Token())
	readyHeartbeat := func(node string) time.Time {
		n, err := cs.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
		if err != nil {
			return time.Time{}
		}
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady {
				return cond.LastHeartbeatTime.Time
			}
		}
		return time.Time{}
	}
	deadline := time.Now().Add(5 * time.Second)
	for readyHeartbeat("kwoi-node-0").IsZero() || readyHeartbeat("kwoi-node-1").IsZero() {
		if time.Now().After(deadline) {
			t.Fatal("nodes not ready")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// configmap: MODIFIED events on kube-system ConfigMaps.
	w, err := cs.CoreV1().ConfigMaps(metav1.NamespaceSystem).Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=kwoi-churn"})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := a.Scenarios.Start(scenario.Spec{Type: scenario.Churn, Names: []string{c.Name}, UpdatesPerSecond: 20})
	if err != nil {
		t.Fatal(err)
	}
	events := 0
	timeout := time.After(time.Second)
loop:
	for {
		select {
		case ev := <-w.ResultChan():
			if ev.Type == watch.Added || ev.Type == watch.Modified {
				events++
			}
		case <-timeout:
			break loop
		}
	}
	w.Stop()
	if events < 12 || events > 28 {
		t.Errorf("%d ConfigMap events in 1 s at 20 updates/s", events)
	}
	if err := a.Scenarios.Stop(sc.ID); err != nil {
		t.Fatal(err)
	}

	// lease: kubelet-style Leases for every node, renewed.
	sc, err = a.Scenarios.Start(scenario.Spec{Type: scenario.Churn, Names: []string{c.Name}, UpdatesPerSecond: 20, Object: scenario.ChurnLease})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	first := map[string]time.Time{}
	for _, n := range []string{"kwoi-node-0", "kwoi-node-1"} {
		l, err := cs.CoordinationV1().Leases(corev1.NamespaceNodeLease).Get(ctx, n, metav1.GetOptions{})
		if err != nil || l.Spec.RenewTime == nil || *l.Spec.HolderIdentity != n {
			t.Fatalf("lease %s: %v %+v", n, err, l)
		}
		first[n] = l.Spec.RenewTime.Time
	}
	time.Sleep(300 * time.Millisecond)
	for n, t0 := range first {
		l, _ := cs.CoordinationV1().Leases(corev1.NamespaceNodeLease).Get(ctx, n, metav1.GetOptions{})
		if !l.Spec.RenewTime.After(t0) {
			t.Errorf("lease %s not renewed", n)
		}
	}
	_ = a.Scenarios.Stop(sc.ID)

	// node-status: the Ready heartbeat moves forward (second resolution).
	before := readyHeartbeat("kwoi-node-0")
	sc, err = a.Scenarios.Start(scenario.Spec{Type: scenario.Churn, Names: []string{c.Name}, UpdatesPerSecond: 10, Object: scenario.ChurnNodeStatus})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2100 * time.Millisecond)
	if after := readyHeartbeat("kwoi-node-0"); !after.After(before) {
		t.Errorf("node heartbeat %v not after %v", after, before)
	}
	got, _ := a.Scenarios.Get(sc.ID)
	if got.Updates < 15 || got.UpdateErrors != 0 {
		t.Errorf("node-status counters: %+v", got)
	}
	_ = a.Scenarios.Stop(sc.ID)
}
