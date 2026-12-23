package registry

import (
	"bytes"
	"encoding/json"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer/protobuf"
	"k8s.io/client-go/kubernetes/scheme"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

var protoSerializer = protobuf.NewSerializer(scheme.Scheme, scheme.Scheme)

// StorageEncoding returns obj as kube-apiserver writes it to etcd: protobuf with the "k8s\x00"
// envelope for built-in types, JSON for custom resources, in both cases with apiVersion/kind
// and without metadata.resourceVersion (etcd's mod_revision is the version). It modifies the
// object's resourceVersion and type meta; callers encode the stored JSON afterwards.
func StorageEncoding(res *resources.Resource, obj runtime.Object) ([]byte, error) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	m.SetResourceVersion("")
	obj.GetObjectKind().SetGroupVersionKind(res.GVK)
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return json.Marshal(u.Object)
	}
	var b bytes.Buffer
	if err := protoSerializer.Encode(obj, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// encode prepares obj for the cluster store cs: the stored JSON (encodeForStore) and, when cs
// mirrors changes to an external store, the Kubernetes storage encoding computed outside the
// store lock.
func encode(cs *memory.ClusterStore, res *resources.Resource, obj runtime.Object) (*storage.Object, error) {
	var ext []byte
	if cs.Persisting() {
		var err error
		if ext, err = StorageEncoding(res, obj); err != nil {
			return nil, err
		}
	}
	o, err := encodeForStore(obj)
	if err != nil {
		return nil, err
	}
	o.SetPersistData(ext)
	return o, nil
}
