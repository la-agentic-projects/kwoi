package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/scenario"
)

func startTestApp(t *testing.T, dir string, persist bool) *App {
	t.Helper()
	cfg := DefaultConfig()
	cfg.API.Listen = "127.0.0.1:0"
	cfg.API.DataDir = dir
	cfg.PersistClusters = persist
	cfg.CompactInterval = 0
	a, err := Start(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func stopTestApp(t *testing.T, a *App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

func clientFor(a *App, name, token string) *kubernetes.Clientset {
	return kubernetes.NewForConfigOrDie(&rest.Config{Host: a.Server.URL() + "/clusters/" + name, BearerToken: token,
		TLSClientConfig: rest.TLSClientConfig{CAData: a.Server.CA.CertPEM}})
}

// A restarted server serves the same clusters with the same UID, token and configuration,
// without their objects; scenario changes and clusters deleted for good are not persisted.
func TestPersistedIdentitiesSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	a := startTestApp(t, dir, true)

	def := a.Clusters.Defaults()
	def.Labels = map[string]string{"env": "prod"}
	def.Nodes = 2
	for _, n := range []string{"keep", "rotated", "unreachable", "removed-recover", "removed-gone", "deleted"} {
		if _, err := a.Clusters.Create(n, def); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Clusters.RotateToken("rotated"); err != nil {
		t.Fatal(err)
	}
	if err := a.Clusters.Delete("deleted"); err != nil {
		t.Fatal(err)
	}
	keep, _ := a.Clusters.Get("keep")
	if _, err := clientFor(a, "keep", keep.Token()).CoreV1().ConfigMaps("default").Create(ctx,
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "gone-after-restart"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, sp := range []scenario.Spec{
		{Type: scenario.APIUnreachable, Names: []string{"unreachable"}},
		{Type: scenario.ClusterRemoval, Names: []string{"removed-recover"}, Recover: true, Duration: metav1.Duration{Duration: time.Hour}},
		{Type: scenario.ClusterRemoval, Names: []string{"removed-gone"}},
	} {
		if _, err := a.Scenarios.Start(sp); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]*cluster.Cluster{}
	for _, n := range []string{"keep", "rotated", "unreachable"} {
		c, _ := a.Clusters.Get(n)
		want[n] = c
	}
	wantTokens := map[string]string{}
	for n, c := range want {
		wantTokens[n] = c.Token()
	}
	stopTestApp(t, a)

	if fi, err := os.Stat(filepath.Join(dir, identityFileName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("identity file: %v %v", fi, err)
	}

	b := startTestApp(t, dir, true)
	defer stopTestApp(t, b)
	if b.Restored != 4 {
		t.Fatalf("restored %d clusters, want 4 (keep, rotated, unreachable, removed-recover)", b.Restored)
	}
	for n, old := range want {
		c, ok := b.Clusters.Get(n)
		if !ok {
			t.Fatalf("%s not restored", n)
		}
		if c.UID != old.UID || c.Token() != wantTokens[n] || !c.CreatedAt.Equal(old.CreatedAt) {
			t.Errorf("%s: identity changed: uid %s/%s created %v/%v", n, c.UID, old.UID, c.CreatedAt, old.CreatedAt)
		}
		cfg := c.Config()
		if cfg.Labels["env"] != "prod" || cfg.Nodes != 2 || !cfg.Available {
			t.Errorf("%s: config %+v, want labels, 2 nodes and the pre-scenario availability", n, cfg)
		}
	}
	if _, ok := b.Clusters.Get("removed-recover"); !ok {
		t.Error("cluster of a recovering removal scenario not restored")
	}
	for _, n := range []string{"removed-gone", "deleted"} {
		if _, ok := b.Clusters.Get(n); ok {
			t.Errorf("%s restored, want gone", n)
		}
	}

	// The old kubeconfig works, the objects are gone, the cluster is bootstrapped again.
	cs := clientFor(b, "keep", wantTokens["keep"])
	if _, err := cs.CoreV1().ConfigMaps("default").Get(ctx, "gone-after-restart", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("object after restart: %v, want NotFound", err)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{}); err != nil {
		t.Errorf("restored cluster not bootstrapped: %v", err)
	}
	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil || len(nodes.Items) != 2 {
		t.Errorf("nodes after restart: %v, %d, want 2", err, len(nodes.Items))
	}
}

func TestPersistedIdentitiesFollowChanges(t *testing.T) {
	dir := t.TempDir()
	a := startTestApp(t, dir, true)
	defer stopTestApp(t, a)
	if _, err := a.Clusters.Create("c1", a.Clusters.Defaults()); err != nil {
		t.Fatal(err)
	}
	// Written in the background without a shutdown (a killed server keeps the identities).
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(dir, identityFileName)); err == nil && strings.Contains(string(b), `"name":"c1"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("identity file not written within 5 s of a change")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPersistClustersOff(t *testing.T) {
	dir := t.TempDir()
	a := startTestApp(t, dir, false)
	if _, err := a.Clusters.Create("c1", a.Clusters.Defaults()); err != nil {
		t.Fatal(err)
	}
	stopTestApp(t, a)
	if _, err := os.Stat(filepath.Join(dir, identityFileName)); !os.IsNotExist(err) {
		t.Fatalf("identity file written with persistence off: %v", err)
	}
	b := startTestApp(t, dir, false)
	defer stopTestApp(t, b)
	if b.Clusters.Len() != 0 {
		t.Fatalf("%d clusters after restart without persistence", b.Clusters.Len())
	}
}

func TestRestoreRejectsBadFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, identityFileName), []byte(`{"version":9,"clusters":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.API.Listen = "127.0.0.1:0"
	cfg.API.DataDir = dir
	if a, err := Start(cfg, nil); err == nil {
		stopTestApp(t, a)
		t.Fatal("start with an unsupported identity file version succeeded")
	}
}
