package resources

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func custom(id ID, plural string) *Resource {
	r := &Resource{ID: id, Custom: true, Unstructured: true,
		GVR: schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: plural},
		GVK: schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "K" + plural},
		API: metav1.APIResource{Name: plural, Kind: "K" + plural}}
	r.SetObjectPrefix()
	return r
}

func TestViewResolutionAndFingerprint(t *testing.T) {
	c := DefaultCatalog()
	base := ID(c.Len())
	mk := func(id ID, plural string) *View {
		r := custom(id, plural)
		return NewView(c, []*Resource{r}, map[ID]*Resource{id: r}, []CustomGroup{{Name: "example.com", Versions: []string{"v1"}}})
	}
	a, b, other := mk(base, "widgets"), mk(base+3, "widgets"), mk(base, "gadgets")
	if a.Fingerprint == "" || a.Fingerprint != b.Fingerprint {
		t.Fatal("identical CRD sets must share a fingerprint regardless of storage IDs")
	}
	if a.Fingerprint == other.Fingerprint || c.BaseView().Fingerprint != "" {
		t.Fatal("fingerprints must differ for different custom resources")
	}
	if r, ok := a.ByGVR(schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}); !ok || r.ID != base {
		t.Fatal("custom resolution")
	}
	if r, ok := a.ByGVR(schema.GroupVersionResource{Version: "v1", Resource: "pods"}); !ok || !(int(r.ID) < c.Len()) {
		t.Fatal("base resolution")
	}
	if a.Get(base) == nil || a.Get(0) == nil || c.BaseView() != c.BaseView() {
		t.Fatal("Get / shared base view")
	}
}
