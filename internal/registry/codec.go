// Package registry implements Kubernetes object semantics on top of a cluster store: metadata
// management, defaulting, validation, generation, status subresource handling, optimistic
// concurrency, no-op detection, finalizers and graceful deletion. It is used by both the API
// handlers and the simulation controllers so that all writes behave identically.
package registry

import (
	"bytes"
	"encoding/json"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	sigsjson "sigs.k8s.io/json"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
)

// Decode decodes stored or request JSON into a new typed object of the resource. strictErrs
// contains unknown/duplicate field errors (only populated when strict is true).
func Decode(r *resources.Resource, data []byte, strict bool) (obj runtime.Object, strictErrs []error, err error) {
	if r.Unstructured {
		m := map[string]any{}
		if err := sigsjson.UnmarshalCaseSensitivePreserveInts(data, &m); err != nil {
			return nil, nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		if u.GetAPIVersion() == "" && u.GetKind() == "" {
			u.SetGroupVersionKind(r.GVK)
		}
		return u, nil, nil
	}
	obj = r.New()
	if strict {
		strictErrs, err = sigsjson.UnmarshalStrict(data, obj)
	} else {
		err = sigsjson.UnmarshalCaseSensitivePreserveInts(data, obj)
	}
	if err != nil {
		return nil, nil, err
	}
	return obj, strictErrs, nil
}

// DecodeStored decodes a stored object.
func DecodeStored(r *resources.Resource, o *storage.Object) (runtime.Object, error) {
	var obj runtime.Object
	err := o.ReadTemp(func(b []byte) (err error) {
		obj, _, err = Decode(r, b, false)
		return err
	})
	return obj, err
}

// FullJSON returns the stored object including apiVersion and kind.
func FullJSON(r *resources.Resource, o *storage.Object) []byte {
	p := r.ObjectPrefix()
	return o.AppendWithPrefix(make([]byte, 0, len(p)+o.Size()), p)
}

// encodeForStore encodes a typed object without TypeMeta and with the RV sentinel.
func encodeForStore(obj runtime.Object) (*storage.Object, error) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, err
	}
	m.SetResourceVersion(storage.RVSentinel)
	m.SetSelfLink("")
	var data []byte
	if u, ok := obj.(*unstructured.Unstructured); ok {
		m := make(map[string]any, len(u.Object))
		for k, v := range u.Object {
			if k != "apiVersion" && k != "kind" {
				m[k] = v
			}
		}
		data, err = json.Marshal(m)
	} else {
		obj.GetObjectKind().SetGroupVersionKind(emptyGVK)
		data, err = json.Marshal(obj)
	}
	if err != nil {
		return nil, err
	}
	var owners []storage.OwnerRef
	if refs := m.GetOwnerReferences(); len(refs) > 0 {
		owners = make([]storage.OwnerRef, len(refs))
		for i, ref := range refs {
			owners[i] = storage.OwnerRef{UID: ref.UID, Kind: ref.Kind, Name: ref.Name, Controller: ref.Controller != nil && *ref.Controller}
		}
	}
	return storage.PrepareObject(data, m.GetNamespace(), m.GetName(), m.GetUID(), owners)
}

// sameExceptRV reports whether pending (with sentinel) equals cur, whose JSON is cd, apart from
// resourceVersion.
func sameExceptRV(pending, cur *storage.Object, cd []byte) bool {
	sentinel := []byte(`"resourceVersion":"` + storage.RVSentinel + `"`)
	pd := pending.Bytes()
	i := bytes.Index(pd, sentinel)
	if i < 0 || len(cd) <= i {
		return false
	}
	prefix := len(`"resourceVersion":"`)
	if !bytes.Equal(pd[:i+prefix], cd[:i+prefix]) {
		return false
	}
	rvs := fmt.Sprintf("%d", cur.RV)
	rest := cd[i+prefix:]
	if !bytes.HasPrefix(rest, []byte(rvs)) {
		return false
	}
	return bytes.Equal(pd[i+prefix+len(storage.RVSentinel):], rest[len(rvs):])
}
