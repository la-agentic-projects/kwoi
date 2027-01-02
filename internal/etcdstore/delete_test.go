//go:build etcd

package etcdstore

import (
	"testing"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func elseRead(kvs ...*mvccpb.KeyValue) *clientv3.TxnResponse {
	return &clientv3.TxnResponse{Succeeded: false, Responses: []*pb.ResponseOp{
		{Response: &pb.ResponseOp_ResponseRange{ResponseRange: &pb.RangeResponse{Kvs: kvs}}}}}
}

// A conditional delete reported as failed while the key is unchanged is retried (kine reports
// a failed write of the delete this way); a deleted or rewritten key is left alone.
func TestDeleteNeedsRetry(t *testing.T) {
	const rev = 42
	cases := map[string]struct {
		resp *clientv3.TxnResponse
		want bool
	}{
		"deleted":               {&clientv3.TxnResponse{Succeeded: true}, false},
		"failed, key unchanged": {elseRead(&mvccpb.KeyValue{Key: []byte("k"), ModRevision: rev}), true},
		"failed, key rewritten": {elseRead(&mvccpb.KeyValue{Key: []byte("k"), ModRevision: rev + 5}), false},
		"failed, key gone":      {elseRead(), false},
		"failed, no read":       {&clientv3.TxnResponse{Succeeded: false}, false},
	}
	for name, c := range cases {
		if got := deleteNeedsRetry(c.resp, rev); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
