//go:build etcd

package etcdstore

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// endpoints of the test etcd (KWOI_ETCD_ENDPOINTS); these tests need a real etcd.
func endpoints(t *testing.T) []string {
	ep := os.Getenv("KWOI_ETCD_ENDPOINTS")
	if ep == "" {
		t.Skip("KWOI_ETCD_ENDPOINTS not set (start etcd, see docs/storage-etcd.md)")
	}
	return strings.Split(ep, ",")
}

func TestStoragePrefix(t *testing.T) {
	cat := resources.DefaultCatalog()
	for gvr, want := range map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "pods"}:                                                     "pods",
		{Version: "v1", Resource: "services"}:                                                 "services/specs",
		{Version: "v1", Resource: "nodes"}:                                                    "minions",
		{Group: "apps", Version: "v1", Resource: "deployments"}:                               "deployments",
		{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}:                    "ingress",
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "apiextensions.k8s.io/customresourcedefinitions",
	} {
		r, ok := cat.ByGVR(gvr)
		if !ok {
			t.Fatalf("%v not served", gvr)
		}
		if got := StoragePrefix(r); got != want {
			t.Errorf("%v: %s, want %s", gvr, got, want)
		}
	}
}

func TestOpen(t *testing.T) {
	ep := endpoints(t)
	for _, p := range []string{"/", "/registry", "registry/"} {
		if _, err := Open(Config{Endpoints: ep, Prefix: p}); err == nil {
			t.Errorf("prefix %q accepted", p)
		}
	}
	cli, err := clientv3.New(clientv3.Config{Endpoints: ep, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx := context.Background()
	const prefix = "/kwoi-unit-open"
	if _, err := cli.Put(ctx, prefix+"/pods/old/ns/x", "left over"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Config{Endpoints: ep, Prefix: prefix}); err == nil || !strings.Contains(err.Error(), "--etcd-reset") {
		t.Fatalf("keys of an earlier run accepted: %v", err)
	}
	b, err := Open(Config{Endpoints: ep, Prefix: prefix, Reset: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if r, _ := cli.Get(ctx, prefix+"/", clientv3.WithPrefix(), clientv3.WithCountOnly()); r.Count != 0 {
		t.Fatalf("reset left %d keys", r.Count)
	}
}

func TestPersisterTransactions(t *testing.T) {
	ep := endpoints(t)
	const prefix = "/kwoi-unit-txn"
	b, err := Open(Config{Endpoints: ep, Prefix: prefix, Reset: true, Watch: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	reg := cluster.NewRegistry(resources.DefaultCatalog(), memory.DefaultOptions(), cluster.Config{}, cluster.Hooks{})
	c, err := reg.Create("unit", cluster.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pods, _ := c.Resources().Base.ByGVR(schema.GroupVersionResource{Version: "v1", Resource: "pods"})
	nodes, _ := c.Resources().Base.ByGVR(schema.GroupVersionResource{Version: "v1", Resource: "nodes"})
	p := b.ForCluster(c)
	r1, err := p.Create(pods.ID, "ns", "a", []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Create(pods.ID, "ns", "a", []byte("again")); err == nil {
		t.Fatal("create of an existing key succeeded")
	}
	r2, err := p.Update(pods.ID, "ns", "a", []byte("v2"), r1)
	if err != nil || r2 <= r1 {
		t.Fatalf("update: %v %d", err, r2)
	}
	if _, err := p.Update(pods.ID, "ns", "a", []byte("stale"), r1); err == nil || !strings.Contains(err.Error(), "precondition") {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := p.Delete(pods.ID, "ns", "a", r1); err == nil {
		t.Fatal("stale delete succeeded")
	}
	if _, err := p.Create(nodes.ID, "", "n1", []byte("node")); err != nil {
		t.Fatal(err)
	}
	cli, _ := clientv3.New(clientv3.Config{Endpoints: ep, DialTimeout: 5 * time.Second})
	defer cli.Close()
	ctx := context.Background()
	for key, want := range map[string]string{prefix + "/pods/unit/ns/a": "v2", prefix + "/minions/unit/n1": "node"} {
		r, err := cli.Get(ctx, key)
		if err != nil || len(r.Kvs) != 1 || string(r.Kvs[0].Value) != want {
			t.Fatalf("%s: %v %v", key, err, r)
		}
	}
	if err := p.DeleteCluster(); err != nil {
		t.Fatal(err)
	}
	if r, _ := cli.Get(ctx, prefix+"/", clientv3.WithPrefix(), clientv3.WithCountOnly()); r.Count != 0 {
		t.Fatalf("delete cluster left %d keys", r.Count)
	}
}
