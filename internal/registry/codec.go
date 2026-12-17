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
	obj, _, err := Decode(r, o.Data, false)
	return obj, err
}

// FullJSON returns the stored object including apiVersion and kind.
func FullJSON(r *resources.Resource, o *storage.Object) []byte {
	p := r.ObjectPrefix()
	out := make([]byte, 0, len(p)+len(o.Data))
	out = append(out, p...)
	if len(o.Data) > 2 {
		out = append(out, o.Data[1:]...)
	} else {
		out = append(out[:len(out)-1], '}')
	}
	return out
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

// sameExceptRV reports whether pending (with sentinel) equals cur apart from resourceVersion.
func sameExceptRV(pending, cur *storage.Object) bool {
	sentinel := []byte(`"resourceVersion":"` + storage.RVSentinel + `"`)
	i := bytes.Index(pending.Data, sentinel)
	if i < 0 || len(cur.Data) <= i {
		return false
	}
	prefix := len(`"resourceVersion":"`)
	if !bytes.Equal(pending.Data[:i+prefix], cur.Data[:i+prefix]) {
		return false
	}
	rvs := fmt.Sprintf("%d", cur.RV)
	rest := cur.Data[i+prefix:]
	if !bytes.HasPrefix(rest, []byte(rvs)) {
		return false
	}
	return bytes.Equal(pending.Data[i+prefix+len(storage.RVSentinel):], rest[len(rvs):])
}
