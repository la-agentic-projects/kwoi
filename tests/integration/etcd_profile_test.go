//go:build etcd

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer/protobuf"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"

	"kwoi.dev/kwoi/internal/etcdstore"
)

// TestEtcdProfile checks the etcd storage profile (KWOI_STORAGE=etcd, -tags etcd): etcd holds
// exactly the objects of the in-memory store, in kube-apiserver's key layout and encoding,
// at the revisions the store recorded, and cluster deletion removes the cluster's keys.
func TestEtcdProfile(t *testing.T) {
	if !strings.HasPrefix(storageProfile, "etcd") {
		t.Skip("KWOI_STORAGE!=etcd")
	}
	c, rc := newCluster(t, 2)
	cs, _ := clients(t, rc)
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, newDeployment("web", 3), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "deployment available", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		return err == nil && deploymentAvailable(d), err
	})
	cli, err := clientv3.New(clientv3.Config{Endpoints: sim.EtcdConfig().Endpoints, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	prefix := sim.EtcdConfig().Prefix
	dec := protobuf.NewSerializer(scheme.Scheme, scheme.Scheme)

	// Every stored object of the cluster is in etcd at the recorded revision, decodable as
	// kube-apiserver would, with the same identity and without resourceVersion.
	want := map[string]bool{}
	view := c.Resources()
	for _, r := range append(view.Base.All(), view.Custom()...) {
		l, err := c.Store.List(r.ID, memoryListAll)
		if err != nil {
			continue
		}
		for _, o := range l.Items {
			key := prefix + "/" + etcdstore.StoragePrefix(r) + "/" + c.Name + "/" + o.Name
			if o.Namespace != "" {
				key = prefix + "/" + etcdstore.StoragePrefix(r) + "/" + c.Name + "/" + o.Namespace + "/" + o.Name
			}
			if want[key] {
				continue // versions of one custom resource share a table
			}
			want[key] = true
			gr, err := cli.Get(ctx, key)
			if err != nil || len(gr.Kvs) != 1 {
				t.Fatalf("%s: %v %v", key, err, gr)
			}
			kv := gr.Kvs[0]
			if kv.ModRevision != o.StoreRev {
				t.Errorf("%s: etcd mod_revision %d, store recorded %d", key, kv.ModRevision, o.StoreRev)
			}
			var obj runtime.Object
			if bytes.HasPrefix(kv.Value, []byte("k8s\x00")) {
				obj, _, err = dec.Decode(kv.Value, nil, nil)
			} else {
				u := &unstructured.Unstructured{}
				err = json.Unmarshal(kv.Value, &u.Object)
				obj = u
			}
			if err != nil {
				t.Fatalf("%s: %v", key, err)
			}
			m, _ := meta.Accessor(obj)
			if m.GetName() != o.Name || m.GetUID() != o.UID || m.GetResourceVersion() != "" {
				t.Errorf("%s: name %q uid %q rv %q", key, m.GetName(), m.GetUID(), m.GetResourceVersion())
			}
			if obj.GetObjectKind().GroupVersionKind() != r.GVK {
				t.Errorf("%s: kind %v, want %v", key, obj.GetObjectKind().GroupVersionKind(), r.GVK)
			}
		}
	}
	keys, err := cli.Get(ctx, prefix+"/", clientv3.WithPrefix(), clientv3.WithKeysOnly())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, kv := range keys.Kvs {
		if strings.Contains(string(kv.Key), "/"+c.Name+"/") {
			n++
			if !want[string(kv.Key)] {
				t.Errorf("etcd key without stored object: %s", kv.Key)
			}
		}
	}
	if n != len(want) || n < 20 {
		t.Fatalf("etcd holds %d keys of the cluster, store %d objects", n, len(want))
	}
	// The deployment's spec in etcd follows an update.
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	gr, err := cli.Get(ctx, prefix+"/deployments/"+c.Name+"/default/web")
	if err != nil || len(gr.Kvs) != 1 {
		t.Fatal(err)
	}
	d, _, err := dec.Decode(gr.Kvs[0].Value, nil, &appsv1.Deployment{})
	if err != nil || *d.(*appsv1.Deployment).Spec.Replicas != 1 {
		t.Fatalf("%v %+v", err, d)
	}
	// Cluster deletion removes every key of the cluster.
	if err := sim.Clusters.Delete(c.Name); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	left, err := cli.Get(cctx, prefix+"/", clientv3.WithPrefix(), clientv3.WithKeysOnly())
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range left.Kvs {
		if strings.Contains(string(kv.Key), "/"+c.Name+"/") {
			t.Errorf("key left after cluster deletion: %s", kv.Key)
		}
	}
}
