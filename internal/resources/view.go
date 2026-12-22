package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// View is the immutable set of resources served by one cluster: the shared base catalog plus
// the cluster's custom resources (from its CustomResourceDefinitions). A new View is built
// whenever the cluster's CRDs change; readers never see partial state.
type View struct {
	Base *Catalog
	// Custom resources, one entry per served version. Versions of the same CRD share an ID
	// (storage table) and differ only in GVR/GVK.
	custom []*Resource
	byGVR  map[schema.GroupVersionResource]*Resource
	byID   map[ID]*Resource // storage version
	byGK   map[schema.GroupKind]*Resource
	groups []CustomGroup

	memoMu sync.Mutex
	memo   map[string]any

	// Fingerprint identifies the served custom API surface (equal for clusters with identical
	// CRD sets), so derived documents can be shared between clusters.
	Fingerprint string
}

// CustomGroup is a served custom API group with versions in preference order.
type CustomGroup struct {
	Name     string
	Versions []string
}

// NewView builds a view. custom lists custom resources; storage marks the entry used for ID
// lookups per ID. groups gives discovery order.
func NewView(base *Catalog, custom []*Resource, storage map[ID]*Resource, groups []CustomGroup) *View {
	v := &View{Base: base, custom: custom, byGVR: map[schema.GroupVersionResource]*Resource{}, byID: storage,
		byGK: map[schema.GroupKind]*Resource{}, groups: groups, memo: map[string]any{}}
	for _, r := range custom {
		v.byGVR[r.GVR] = r
	}
	for _, r := range storage {
		v.byGK[r.GVK.GroupKind()] = r
	}
	if len(custom) > 0 {
		h := sha256.New()
		enc := json.NewEncoder(h)
		for _, r := range custom {
			_ = enc.Encode([]any{r.GVR, r.API, r.Subresources, r.PrinterColumns, r.SchemaHash})
		}
		_ = enc.Encode(groups)
		v.Fingerprint = hex.EncodeToString(h.Sum(nil))
	}
	return v
}

// BaseView returns the shared, immutable view without custom resources (clusters without
// CRDs all reference the same instance).
func (c *Catalog) BaseView() *View {
	c.baseOnce.Do(func() { c.baseView = NewView(c, nil, map[ID]*Resource{}, nil) })
	return c.baseView
}

// Get returns the resource for a storage ID (base or custom storage version).
func (v *View) Get(id ID) *Resource {
	if int(id) < v.Base.Len() {
		return v.Base.Get(id)
	}
	return v.byID[id]
}

// ByGVR resolves a resource; base resources take precedence.
func (v *View) ByGVR(gvr schema.GroupVersionResource) (*Resource, bool) {
	if r, ok := v.Base.ByGVR(gvr); ok {
		return r, true
	}
	r, ok := v.byGVR[gvr]
	return r, ok
}

// ByGroupKind resolves a resource by group and kind.
func (v *View) ByGroupKind(gk schema.GroupKind) (*Resource, bool) {
	if r, ok := v.Base.ByGroupKind(gk); ok {
		return r, true
	}
	r, ok := v.byGK[gk]
	return r, ok
}

// Custom returns custom resources (all served versions).
func (v *View) Custom() []*Resource { return v.custom }

// CustomGroups returns custom groups in discovery order.
func (v *View) CustomGroups() []CustomGroup { return v.groups }

// HasCustom reports whether the view has custom resources.
func (v *View) HasCustom() bool { return len(v.custom) > 0 }

// CustomDiscovery returns the APIResourceList for a custom group version.
func (v *View) CustomDiscovery(gv schema.GroupVersion) (*metav1.APIResourceList, bool) {
	l := &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: gv.String()}
	for _, r := range v.custom {
		if r.GVR.GroupVersion() != gv {
			continue
		}
		l.APIResources = append(l.APIResources, r.API)
		for _, s := range []string{"scale", "status"} {
			if sr, ok := r.Subresources[s]; ok {
				l.APIResources = append(l.APIResources, sr)
			}
		}
	}
	return l, len(l.APIResources) > 0
}

// Memo caches a value derived from this immutable view (e.g. encoded discovery documents).
func (v *View) Memo(key string, f func() any) any {
	v.memoMu.Lock()
	defer v.memoMu.Unlock()
	if x, ok := v.memo[key]; ok {
		return x
	}
	x := f()
	v.memo[key] = x
	return x
}
