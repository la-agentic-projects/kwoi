// Package integration starts the simulator as a real HTTPS server and exercises it with
// standard Kubernetes clients (client-go, kubectl).
package integration

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/app"
	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/storage/memory"
	"kwoi.dev/kwoi/internal/testenv"
)

var sim *app.App

// storageProfile is "memory" or the etcd profile description (KWOI_STORAGE=etcd).
var storageProfile string

func TestMain(m *testing.M) {
	cfg := app.DefaultConfig()
	cfg.API.Listen = "127.0.0.1:0"
	cfg.API.ClusterDomain = "kwoi.localhost" // hostname routing (task 21); *.localhost resolves to loopback
	cfg.Simulation.SchedulingDelay = 10 * time.Millisecond
	cfg.Simulation.PodStartupDelay = 20 * time.Millisecond
	cfg.Simulation.ReadinessDelay = 20 * time.Millisecond
	cfg.Simulation.Workers = 4
	cfg.Simulation.OrphanQuarantine = 200 * time.Millisecond
	storageProfile = testenv.Storage(&cfg, "integration")
	var err error
	sim, err = app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = sim.Stop(ctx)
	cancel()
	os.Exit(code)
}

var clusterSeq atomic.Int64

// newCluster creates a uniquely named cluster and returns it with its client config.
func newCluster(t *testing.T, nodes int) (*cluster.Cluster, *rest.Config) {
	t.Helper()
	cfg := sim.Clusters.Defaults()
	cfg.Nodes = nodes
	c, err := sim.Clusters.Create(fmt.Sprintf("it-%d-%d", os.Getpid()%1000, clusterSeq.Add(1)), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sim.Clusters.Delete(c.Name) })
	return c, restConfig(c)
}

func restConfig(c *cluster.Cluster) *rest.Config {
	cr := sim.Server.Credentials(c)
	return &rest.Config{Host: cr.Server, BearerToken: cr.Token, TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}, QPS: 1000, Burst: 1000}
}

func clients(t *testing.T, rc *rest.Config) (*kubernetes.Clientset, *dynamic.DynamicClient) {
	t.Helper()
	cs, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	dc, err := dynamic.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	return cs, dc
}

// eventually polls cond until it returns true or the timeout expires.
func eventually(t *testing.T, timeout time.Duration, msg string, cond func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ok, err := cond()
		if ok {
			return
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (last error: %v)", msg, lastErr)
}

// kubectl runs the kubectl binary against a cluster; tests calling it are skipped (and
// reported as skipped) when kubectl is not installed.
func kubectl(t *testing.T, c *cluster.Cluster, args ...string) (string, error) {
	t.Helper()
	return kubectlRouting(t, c, apiserver.RoutingPath, args...)
}

// kubectlRouting runs kubectl with a kubeconfig of the given routing mode (path or host).
func kubectlRouting(t *testing.T, c *cluster.Cluster, routing string, args ...string) (string, error) {
	t.Helper()
	path, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl not found in PATH")
	}
	kc := filepath.Join(t.TempDir(), "kubeconfig")
	b, err := sim.Server.Kubeconfig(c, routing)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kc, b, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, append([]string{"--kubeconfig", kc, "--cache-dir", filepath.Join(t.TempDir(), "cache")}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

var memoryListAll = memory.ListOptions{}
