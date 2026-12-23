package integration

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/cluster"
)

func goroutinesSettled(base, slack int) (int, bool) {
	var n int
	for i := 0; i < 100; i++ {
		runtime.GC()
		n = runtime.NumGoroutine()
		if n <= base+slack {
			return n, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return n, false
}

// TestClusterChurnNoLeak repeatedly creates clusters with workloads and open watches, deletes
// them, and verifies goroutines, watches and in-flight simulation state return to baseline.
func TestClusterChurnNoLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in -short mode")
	}
	// One client transport for all clusters. client-go (v0.37) caches transports only weakly:
	// a GC between two clientsets drops the cached transport without closing its idle
	// connections, so a new connection per cluster would linger until the 90 s idle timeout
	// and count as goroutines here, although the server released everything.
	shared, err := rest.TransportFor(&rest.Config{TLSClientConfig: rest.TLSClientConfig{CAData: sim.Server.CA.CertPEM}})
	if err != nil {
		t.Fatal(err)
	}
	defer utilnet.CloseIdleConnectionsFor(shared)
	churnConfig := func(c *cluster.Cluster) *rest.Config {
		rc := restConfig(c)
		rc.TLSClientConfig, rc.Transport = rest.TLSClientConfig{}, shared
		return rc
	}
	base, _ := goroutinesSettled(0, 1<<30)
	for round := 0; round < 3; round++ {
		var cs []*cluster.Cluster
		var watchers sync.WaitGroup
		wctx, cancel := context.WithCancel(ctx)
		for i := 0; i < 40; i++ {
			cfg := sim.Clusters.Defaults()
			cfg.Nodes = 2
			c, err := sim.Clusters.Create(fmt.Sprintf("churn-%d-%d", round, i), cfg)
			if err != nil {
				t.Fatal(err)
			}
			cs = append(cs, c)
			client, _ := clients(t, churnConfig(c))
			if _, err := client.AppsV1().Deployments("default").Create(ctx, newDeployment("app", 2), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			w, err := client.CoreV1().Pods("default").Watch(wctx, metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			watchers.Add(1)
			go func() {
				defer watchers.Done()
				for range w.ResultChan() {
				}
			}()
		}
		for _, c := range cs {
			client, _ := clients(t, churnConfig(c))
			eventually(t, 15*time.Second, "deployment available", func() (bool, error) {
				d, err := client.AppsV1().Deployments("default").Get(ctx, "app", metav1.GetOptions{})
				return err == nil && deploymentAvailable(d), err
			})
		}
		for _, c := range cs {
			if err := sim.Clusters.Delete(c.Name); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan struct{})
		go func() { watchers.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("watches not terminated by cluster deletion")
		}
		cancel()
	}
	// Allow idle HTTP/2 client connections and timers some slack.
	if n, ok := goroutinesSettled(base, 20); !ok {
		buf := make([]byte, 1<<20)
		t.Fatalf("goroutine leak: baseline %d, now %d\n%s", base, n, buf[:runtime.Stack(buf, true)])
	}
	eventually(t, 10*time.Second, "simulation in-flight state released", func() (bool, error) {
		return sim.Engine.InFlight() == 0, fmt.Errorf("%d in flight", sim.Engine.InFlight())
	})
}

// TestThousandClusterIdentities validates quality gate 6: one process manages >= 1,000
// independently addressable cluster identities created through the admin API.
func TestThousandClusterIdentities(t *testing.T) {
	if testing.Short() {
		t.Skip("skipped in -short mode")
	}
	ac, err := adminclient.New(sim.Server.URL(), sim.Server.CA.CertPEM, sim.Server.AdminToken())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := ac.BulkCreate(apiserver.BulkCreate{Prefix: "k", Count: 1000, Spec: apiserver.ClusterSpec{Nodes: ptrInt(3)}})
	if err != nil || res.Created != 1000 {
		t.Fatalf("bulk create: %v %+v", err, res)
	}
	t.Logf("created 1000 clusters in %s", time.Since(start))
	defer func() {
		r, err := ac.DeleteClusters(false, "k-")
		if err != nil || r.Deleted != 1000 {
			t.Errorf("bulk delete: %v %+v", err, r)
		}
	}()
	creds, err := ac.AllCredentials("k-")
	if err != nil || len(creds) != 1000 {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	// Bootstrap writes of 1,000 clusters are queued behind each other; an external store bounds
	// their rate (kine on SQLite: 47 s to create them, minutes until all nodes report status).
	ready := 10 * time.Second
	if storageProfile != "memory" {
		ready = 3 * time.Minute
	}
	for _, i := range []int{0, 1, 499, 998, 999} {
		c, _ := sim.Clusters.Get(apiserver.BulkName("k", i))
		client, _ := clients(t, restConfig(c))
		eventually(t, ready, "3 ready nodes", func() (bool, error) {
			l, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			return err == nil && len(l.Items) == 3 && len(l.Items[2].Status.Conditions) > 0, err
		})
	}
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	t.Logf("heap in use with >=1000 clusters: %.1f MiB", float64(ms.HeapInuse)/(1<<20))
}

func ptrInt(i int) *int { return &i }
