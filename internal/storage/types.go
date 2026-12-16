// Package storage defines the storage model shared by all backends: immutable stored objects,
// watch events and errors. The default backend lives in storage/memory.
package storage

import (
	"bytes"
	"errors"
	"strconv"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"kwoi.dev/kwoi/internal/resources"
)

// RVSentinel is written as metadata.resourceVersion by encoders before a write; the store
// replaces it with the assigned resourceVersion while holding the cluster lock.
const RVSentinel = "kwoi-rv-sentinel-0f3a9c"

var sentinelField = []byte(`"resourceVersion":"` + RVSentinel + `"`)

// Errors returned by stores. The API layer maps them to Kubernetes Status errors.
var (
	ErrNotFound       = errors.New("not found")
	ErrExists         = errors.New("already exists")
	ErrConflict       = errors.New("resource version conflict")
	ErrGone           = errors.New("resource version too old")
	ErrTooLarge       = errors.New("resource version too large")
	ErrClusterDeleted = errors.New("cluster deleted")
)

// Object is an immutable stored object. Data is the JSON encoding without apiVersion/kind
// (see resources.Resource.ObjectPrefix). Objects must never be mutated after being stored and
// can therefore be shared by readers and watchers without copying.
type Object struct {
	Data      []byte
	Namespace string
	Name      string
	UID       types.UID
	RV        uint64
	// Owners are metadata.ownerReferences (owner index for garbage collection and routing of
	// events to controllers).
	Owners []OwnerRef

	attrs atomic.Pointer[Attrs]
}

// OwnerRef is the subset of metav1.OwnerReference kept in memory.
type OwnerRef struct {
	UID        types.UID
	Kind       string
	Name       string
	Controller bool
}

// ControllerRef returns the controlling owner reference, if any.
func (o *Object) ControllerRef() *OwnerRef {
	for i := range o.Owners {
		if o.Owners[i].Controller {
			return &o.Owners[i]
		}
	}
	return nil
}

// Attrs are the selector attributes of an object, computed lazily.
type Attrs struct {
	Labels labels.Set
	Fields fields.Set
}

// AttrsFunc computes the selector attributes of an object.
type AttrsFunc func(o *Object) (*Attrs, error)

// GetAttrs returns cached selector attributes, computing them on first use.
func (o *Object) GetAttrs(f AttrsFunc) (*Attrs, error) {
	if a := o.attrs.Load(); a != nil {
		return a, nil
	}
	a, err := f(o)
	if err != nil {
		return nil, err
	}
	o.attrs.Store(a)
	return a, nil
}

// PrepareObject builds a pending object from encoded data that contains the RV sentinel.
func PrepareObject(data []byte, namespace, name string, uid types.UID, owners []OwnerRef) (*Object, error) {
	if bytes.Index(data, sentinelField) < 0 {
		return nil, errors.New("encoded object lacks resourceVersion sentinel")
	}
	return &Object{Data: data, Namespace: namespace, Name: name, UID: uid, Owners: owners}, nil
}

// Finalize returns a copy of o with the sentinel replaced by rv. Only stores call this.
func (o *Object) Finalize(rv uint64) *Object {
	i := bytes.Index(o.Data, sentinelField)
	rvs := strconv.FormatUint(rv, 10)
	prefix := len(`"resourceVersion":"`)
	out := make([]byte, 0, len(o.Data)-len(RVSentinel)+len(rvs))
	out = append(out, o.Data[:i+prefix]...)
	out = append(out, rvs...)
	out = append(out, o.Data[i+prefix+len(RVSentinel):]...)
	return &Object{Data: out, Namespace: o.Namespace, Name: o.Name, UID: o.UID, RV: rv, Owners: o.Owners}
}

// Event is a change notification.
type Event struct {
	Type     watch.EventType
	Resource resources.ID
	Object   *Object
	// Prev is the previous version for MODIFIED events (used for selector transitions).
	Prev *Object
	// unixNano is the time the event was recorded (history age limits).
	UnixNano int64
}

// Predicate filters objects by label and field selectors.
type Predicate struct {
	Label labels.Selector
	Field fields.Selector
	Attrs AttrsFunc
}

// Empty reports whether the predicate matches everything.
func (p *Predicate) Empty() bool {
	return p == nil || ((p.Label == nil || p.Label.Empty()) && (p.Field == nil || p.Field.Empty()))
}

// Matches evaluates the predicate.
func (p *Predicate) Matches(o *Object) bool {
	if p.Empty() {
		return true
	}
	a, err := o.GetAttrs(p.Attrs)
	if err != nil {
		return false
	}
	if p.Label != nil && !p.Label.Matches(a.Labels) {
		return false
	}
	if p.Field != nil && !p.Field.Matches(a.Fields) {
		return false
	}
	return true
}
