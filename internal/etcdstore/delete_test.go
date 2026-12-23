//go:build etcd

package etcdstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRangeDeleteUnsupported(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{status.Error(codes.Unimplemented, "delete is not implemented by kine"), true},
		{status.Error(codes.InvalidArgument, "etcdserver: unsupported operations in txn request"), true},
		{fmt.Errorf("wrapped: %w", status.Error(codes.Unimplemented, "x")), true},
		{rpctypes.ErrGRPCNotCapable, false},
		{status.Error(codes.InvalidArgument, "etcdserver: too many operations in txn request"), false},
		{status.Error(codes.Unavailable, "connection refused"), false},
		{context.DeadlineExceeded, false},
		{errors.New("mvcc: database space exceeded"), false},
	} {
		if got := rangeDeleteUnsupported(c.err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}

// TestDeleteKeyByKey runs the kine fallback against a real etcd: more keys than one list page,
// several prefixes, neighbors outside the prefixes untouched.
func TestDeleteKeyByKey(t *testing.T) {
	ep := endpoints(t)
	cli, err := clientv3.New(clientv3.Config{Endpoints: ep, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx := context.Background()
	const root = "/kwoi-unit-fallback"
	b := &Backend{cli: cli, cfg: Config{RequestTimeout: 10 * time.Second, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	b.noRangeDelete.Store(true) // the fallback under test; also works on kine for setup
	if err := b.deletePrefixes([]string{root}); err != nil {
		t.Fatal(err)
	}
	put := func(k string) {
		if _, err := cli.Put(ctx, k, "v"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 1203; i++ { // three list pages of 500
		put(fmt.Sprintf("%s/pods/c1/ns/p%04d", root, i))
	}
	put(root + "/minions/c1/n1")
	put(root + "/pods/c10/ns/keep") // other cluster with a longer name sharing the prefix text
	put(root + "/pods/c1x")         // neighbor key outside "pods/c1/"
	if err := b.deletePrefixes([]string{root + "/pods/c1", root + "/minions/c1"}); err != nil {
		t.Fatal(err)
	}
	r, err := cli.Get(ctx, root+"/", clientv3.WithPrefix(), clientv3.WithKeysOnly())
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, kv := range r.Kvs {
		left = append(left, string(kv.Key))
	}
	if fmt.Sprint(left) != fmt.Sprint([]string{root + "/pods/c10/ns/keep", root + "/pods/c1x"}) {
		t.Fatalf("keys left: %v", left)
	}
	if err := b.deletePrefixes([]string{root}); err != nil {
		t.Fatal(err)
	}
}
