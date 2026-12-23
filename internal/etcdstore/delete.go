//go:build etcd

package etcdstore

import (
	"context"
	"errors"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// deletePrefixes deletes every key under the given prefixes: with range deletes, up to 100 per
// transaction (etcd --max-txn-ops defaults to 128), or key by key on endpoints that reject
// range deletes, such as kine (task 30, ADR 0023). Errors are logged and returned; the
// caller's objects are gone from memory either way.
func (b *Backend) deletePrefixes(prefixes []string) error {
	var errs []error
	for len(prefixes) > 0 && !b.noRangeDelete.Load() {
		n := min(len(prefixes), 100)
		ops := make([]clientv3.Op, n)
		for i, pre := range prefixes[:n] {
			ops[i] = clientv3.OpDelete(pre+"/", clientv3.WithPrefix())
		}
		ctx, cancel := context.WithTimeout(context.Background(), b.cfg.RequestTimeout)
		start := time.Now()
		_, err := b.cli.Txn(ctx).Then(ops...).Commit()
		cancel()
		b.observe("delete_range", start, err)
		if err != nil && rangeDeleteUnsupported(err) {
			b.noRangeDelete.Store(true)
			b.cfg.Log.Info("etcd endpoint does not support range deletes (e.g. kine): deleting keys one by one", "err", err)
			break // this batch is deleted key by key below
		}
		if err != nil {
			b.cfg.Log.Warn("etcd range delete failed, keys left behind", "prefixes", prefixes[:n], "err", err)
			errs = append(errs, err)
		}
		prefixes = prefixes[n:]
	}
	for _, pre := range prefixes {
		if err := b.deleteKeys(pre + "/"); err != nil {
			b.cfg.Log.Warn("etcd delete failed, keys left behind", "prefix", pre, "err", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// deleteKeys lists the keys under a prefix page by page and deletes each in the transaction
// kube-apiserver uses for a delete (precondition on its mod_revision). A key changed in between
// is left alone: it belongs to a newer write.
func (b *Backend) deleteKeys(prefix string) error {
	end := clientv3.GetPrefixRangeEnd(prefix)
	from := prefix
	for {
		ctx, cancel := context.WithTimeout(context.Background(), b.cfg.RequestTimeout)
		start := time.Now()
		resp, err := b.cli.Get(ctx, from, clientv3.WithRange(end), clientv3.WithKeysOnly(), clientv3.WithLimit(500))
		cancel()
		b.observe("list_keys", start, err)
		if err != nil {
			return err
		}
		for _, kv := range resp.Kvs {
			key := string(kv.Key)
			ctx, cancel := context.WithTimeout(context.Background(), b.cfg.RequestTimeout)
			start := time.Now()
			_, err := b.cli.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(key), "=", kv.ModRevision)).
				Then(clientv3.OpDelete(key)).Else(clientv3.OpGet(key, clientv3.WithKeysOnly())).Commit()
			cancel()
			b.observe("delete", start, err)
			if err != nil {
				return err
			}
		}
		if !resp.More || len(resp.Kvs) == 0 {
			return nil
		}
		from = string(resp.Kvs[len(resp.Kvs)-1].Key) + "\x00"
	}
}

// rangeDeleteUnsupported reports whether an endpoint rejected a range delete or a transaction
// with several operations as not implemented (kine: "delete is not implemented by kine",
// "unsupported operations in txn request").
func rangeDeleteUnsupported(err error) bool {
	switch status.Code(err) {
	case codes.Unimplemented:
		return true
	case codes.InvalidArgument:
		return strings.Contains(err.Error(), "unsupported operations")
	}
	var coded interface{ Code() codes.Code } // etcd's rpctypes.EtcdError
	if errors.As(err, &coded) && coded.Code() == codes.Unimplemented {
		return true
	}
	return strings.Contains(err.Error(), "not implemented")
}
