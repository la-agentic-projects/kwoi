// Package resources defines the catalog of Kubernetes resource types served by every
// simulated cluster: identity (GVR/GVK), discovery metadata, typed object factories and
// per-type semantics (status subresource, generation, field selectors, defaulting).
package resources

import (
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
)

//go:embed reference/*.json reference/openapi-v2.json.gz reference/openapi-v3/*.json.gz
var referenceFS embed.FS

// ID is a compact numeric identifier of a resource within a Catalog.
type ID uint16

// Resource describes one served resource type.
type Resource struct {
	ID         ID
	GVR        schema.GroupVersionResource
	GVK        schema.GroupVersionKind
	ListKind   string
	Namespaced bool
	// API is the discovery entry captured from the reference cluster.
	API metav1.APIResource
	// Subresources maps subresource name (status, scale, log, ...) to its discovery entry.
	Subresources map[string]metav1.APIResource
	// HasStatus is true when a status subresource exists: main-resource writes ignore status.
	HasStatus bool
	// HasGeneration is true when metadata.generation is maintained.
	HasGeneration bool
	// Unstructured resources are handled as *unstructured.Unstructured (CRDs and custom
	// resources); all others use typed objects from the client-go scheme.
	Unstructured bool
	// Custom is true for resources defined by a CustomResourceDefinition.
	Custom bool
	// SchemaHash identifies the CRD version's openAPIV3Schema (empty: none). The schema itself
	// is read from the CRD object when OpenAPI documents are built, not kept per cluster.
	SchemaHash string
	// PrinterColumns are CRD additionalPrinterColumns (Table output).
	PrinterColumns []PrinterColumn
	// objectPrefix is `{"kind":"<Kind>","apiVersion":"<gv>",` used to add TypeMeta to stored
	// bytes (which are stored without TypeMeta).
	objectPrefix []byte
}

// PrinterColumn is a CRD additionalPrinterColumn.
type PrinterColumn struct {
	Name, Type, Format, Description, JSONPath string
	Priority                                  int32
}

// SetObjectPrefix computes the TypeMeta prefix from GVK.
func (r *Resource) SetObjectPrefix() {
	r.objectPrefix = []byte(fmt.Sprintf(`{"kind":%q,"apiVersion":%q,`, r.GVK.Kind, r.GVK.GroupVersion().String()))
}

// New returns a new empty object for the resource.
func (r *Resource) New() runtime.Object {
	if r.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{}}
		u.SetGroupVersionKind(r.GVK)
		return u
	}
	o, err := scheme.Scheme.New(r.GVK)
	if err != nil {
		panic(fmt.Sprintf("resource %s not registered in scheme: %v", r.GVK, err))
	}
	return o
}

// ObjectPrefix returns the JSON prefix carrying kind and apiVersion; callers write it followed
// by stored bytes without their leading '{'.
func (r *Resource) ObjectPrefix() []byte { return r.objectPrefix }

// supported lists the served resources in discovery order. Resources not listed are not
// served (404). generation: whether metadata.generation is maintained (verified against a
// v1.37 reference cluster for the common types).
var supported = []struct {
	gvr        schema.GroupVersionResource
	generation bool
}{
	{gv("", "v1", "namespaces"), false},
	{gv("", "v1", "nodes"), false},
	{gv("", "v1", "pods"), true},
	{gv("", "v1", "services"), false},
	{gv("", "v1", "endpoints"), false},
	{gv("", "v1", "configmaps"), false},
	{gv("", "v1", "secrets"), false},
	{gv("", "v1", "serviceaccounts"), false},
	{gv("", "v1", "events"), false},
	{gv("", "v1", "persistentvolumes"), false},
	{gv("", "v1", "persistentvolumeclaims"), false},
	{gv("", "v1", "limitranges"), false},
	{gv("", "v1", "resourcequotas"), false},
	{gv("", "v1", "replicationcontrollers"), true}, // stored only (kube-scheduler lists it)
	{gv("apps", "v1", "deployments"), true},
	{gv("apps", "v1", "replicasets"), true},
	{gv("apps", "v1", "statefulsets"), true},
	{gv("apps", "v1", "daemonsets"), true},
	{gv("apps", "v1", "controllerrevisions"), false},
	{gv("batch", "v1", "jobs"), true},
	{gv("batch", "v1", "cronjobs"), true},
	{gv("networking.k8s.io", "v1", "ingresses"), true},
	{gv("networking.k8s.io", "v1", "ingressclasses"), false},
	{gv("networking.k8s.io", "v1", "networkpolicies"), true},
	{gv("discovery.k8s.io", "v1", "endpointslices"), false},
	{gv("rbac.authorization.k8s.io", "v1", "roles"), false},
	{gv("rbac.authorization.k8s.io", "v1", "rolebindings"), false},
	{gv("rbac.authorization.k8s.io", "v1", "clusterroles"), false},
	{gv("rbac.authorization.k8s.io", "v1", "clusterrolebindings"), false},
	{gv("coordination.k8s.io", "v1", "leases"), false},
	{gv("policy", "v1", "poddisruptionbudgets"), true},
	{gv("autoscaling", "v2", "horizontalpodautoscalers"), false},
	{gv("storage.k8s.io", "v1", "storageclasses"), false},
	// Stored only, for kube-scheduler's informers (task 28, ADR 0019): no CSI or DRA behavior.
	{gv("storage.k8s.io", "v1", "csinodes"), false},
	{gv("storage.k8s.io", "v1", "csidrivers"), false},
	{gv("storage.k8s.io", "v1", "csistoragecapacities"), false},
	{gv("storage.k8s.io", "v1", "volumeattachments"), false},
	{gv("resource.k8s.io", "v1", "deviceclasses"), true},
	{gv("resource.k8s.io", "v1", "resourceclaims"), false},
	{gv("resource.k8s.io", "v1", "resourceslices"), true},
	{gv("resource.k8s.io", "v1", "devicetaintrules"), true},
	{gv("scheduling.k8s.io", "v1", "priorityclasses"), false},
	{gv("apiextensions.k8s.io", "v1", "customresourcedefinitions"), true},
	// Stored only: KWOI never calls admission webhooks (charts install these alongside CRDs).
	{gv("admissionregistration.k8s.io", "v1", "mutatingwebhookconfigurations"), true},
	{gv("admissionregistration.k8s.io", "v1", "validatingwebhookconfigurations"), true},
	// Stored only: KWOI does not evaluate CEL admission policies (no type checking status).
	{gv("admissionregistration.k8s.io", "v1", "validatingadmissionpolicies"), true},
	{gv("admissionregistration.k8s.io", "v1", "validatingadmissionpolicybindings"), true},
	{gv("admissionregistration.k8s.io", "v1", "mutatingadmissionpolicies"), true},
	{gv("admissionregistration.k8s.io", "v1", "mutatingadmissionpolicybindings"), true},
	// Stored only: approval works, no signer issues certificates (no kube-controller-manager).
	{gv("certificates.k8s.io", "v1", "certificatesigningrequests"), false},
}

// unstructuredGroups are served without typed client-go structs.
var unstructuredGroups = map[string]bool{"apiextensions.k8s.io": true}

// Subresources implemented by the API server (others are hidden from discovery).
var implementedSubresources = map[string]bool{"status": true, "scale": true, "log": true, "binding": true, "eviction": true, "token": true, "approval": true}

func gv(g, v, r string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: g, Version: v, Resource: r}
}

// Catalog is an immutable set of resources shared by all clusters.
type Catalog struct {
	list      []*Resource
	byGVR     map[schema.GroupVersionResource]*Resource
	byGV      map[schema.GroupVersion][]*Resource
	byGK      map[schema.GroupKind]*Resource
	groups    []string // ordered API groups (excluding core)
	version   map[string]any
	discovery map[schema.GroupVersion]*metav1.APIResourceList

	baseOnce sync.Once
	baseView *View
}

// DefaultCatalog returns the default catalog, built from embedded reference discovery data.
func DefaultCatalog() *Catalog {
	c, err := newCatalog()
	if err != nil {
		panic(err)
	}
	return c
}

func newCatalog() (*Catalog, error) {
	c := &Catalog{
		byGVR:     map[schema.GroupVersionResource]*Resource{},
		byGV:      map[schema.GroupVersion][]*Resource{},
		byGK:      map[schema.GroupKind]*Resource{},
		discovery: map[schema.GroupVersion]*metav1.APIResourceList{},
	}
	refLists := map[schema.GroupVersion]*metav1.APIResourceList{}
	loadList := func(gvr schema.GroupVersion) (*metav1.APIResourceList, error) {
		if l, ok := refLists[gvr]; ok {
			return l, nil
		}
		file := "reference/api-v1.json"
		if gvr.Group != "" {
			file = fmt.Sprintf("reference/apis-%s_%s.json", gvr.Group, gvr.Version)
		}
		b, err := referenceFS.ReadFile(file)
		if err != nil {
			return nil, err
		}
		l := &metav1.APIResourceList{}
		if err := json.Unmarshal(b, l); err != nil {
			return nil, err
		}
		refLists[gvr] = l
		return l, nil
	}
	seenGroups := map[string]bool{}
	for i, s := range supported {
		gvv := s.gvr.GroupVersion()
		ref, err := loadList(gvv)
		if err != nil {
			return nil, fmt.Errorf("reference discovery for %s: %w", gvv, err)
		}
		r := &Resource{ID: ID(i), GVR: s.gvr, HasGeneration: s.generation, Subresources: map[string]metav1.APIResource{}}
		found := false
		for _, ar := range ref.APIResources {
			if ar.Name == s.gvr.Resource {
				r.API = ar
				found = true
			} else if strings.HasPrefix(ar.Name, s.gvr.Resource+"/") {
				sub := strings.TrimPrefix(ar.Name, s.gvr.Resource+"/")
				if implementedSubresources[sub] {
					r.Subresources[sub] = ar
				}
			}
		}
		if !found {
			return nil, fmt.Errorf("resource %s not in reference discovery", s.gvr)
		}
		r.Namespaced = r.API.Namespaced
		r.GVK = gvv.WithKind(r.API.Kind)
		r.ListKind = r.API.Kind + "List"
		_, r.HasStatus = r.Subresources["status"]
		r.Unstructured = unstructuredGroups[gvv.Group]
		if !r.Unstructured && !scheme.Scheme.Recognizes(r.GVK) {
			return nil, fmt.Errorf("kind %s not in client-go scheme", r.GVK)
		}
		r.SetObjectPrefix()
		c.list = append(c.list, r)
		c.byGVR[s.gvr] = r
		c.byGV[gvv] = append(c.byGV[gvv], r)
		c.byGK[r.GVK.GroupKind()] = r
		if gvv.Group != "" && !seenGroups[gvv.Group] {
			seenGroups[gvv.Group] = true
			c.groups = append(c.groups, gvv.Group)
		}
	}
	// Build per-GV discovery lists containing only served resources and subresources.
	for gvv, rs := range c.byGV {
		l := &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: gvv.String()}
		for _, r := range rs {
			l.APIResources = append(l.APIResources, r.API)
			subs := make([]string, 0, len(r.Subresources))
			for s := range r.Subresources {
				subs = append(subs, s)
			}
			sort.Strings(subs)
			for _, s := range subs {
				l.APIResources = append(l.APIResources, r.Subresources[s])
			}
		}
		c.discovery[gvv] = l
	}
	b, err := referenceFS.ReadFile("reference/version.json")
	if err != nil {
		return nil, err
	}
	var v struct {
		ServerVersion map[string]any `json:"serverVersion"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	c.version = v.ServerVersion
	return c, nil
}

// All returns resources in catalog order.
func (c *Catalog) All() []*Resource { return c.list }

// Len returns the number of resources.
func (c *Catalog) Len() int { return len(c.list) }

// Get returns a resource by ID.
func (c *Catalog) Get(id ID) *Resource { return c.list[id] }

// ByGVR looks up a resource by group/version/resource.
func (c *Catalog) ByGVR(gvr schema.GroupVersionResource) (*Resource, bool) {
	r, ok := c.byGVR[gvr]
	return r, ok
}

// ByGroupKind looks up a resource by group and kind.
func (c *Catalog) ByGroupKind(gk schema.GroupKind) (*Resource, bool) {
	r, ok := c.byGK[gk]
	return r, ok
}

// MustGVR returns the resource or panics; for built-in resources used by controllers.
func (c *Catalog) MustGVR(group, version, resource string) *Resource {
	r, ok := c.byGVR[gv(group, version, resource)]
	if !ok {
		panic("unknown resource " + resource)
	}
	return r
}

// Groups returns the served non-core API groups in order.
func (c *Catalog) Groups() []string { return c.groups }

// Discovery returns the APIResourceList for a group version.
func (c *Catalog) Discovery(gvv schema.GroupVersion) (*metav1.APIResourceList, bool) {
	l, ok := c.discovery[gvv]
	return l, ok
}

// GroupVersions returns the served versions of a group (one per group currently).
func (c *Catalog) GroupVersions(group string) []schema.GroupVersion {
	var out []schema.GroupVersion
	seen := map[schema.GroupVersion]bool{}
	for _, r := range c.list {
		gvv := r.GVR.GroupVersion()
		if r.GVR.Group == group && !seen[gvv] {
			seen[gvv] = true
			out = append(out, gvv)
		}
	}
	return out
}

// ReferenceVersion returns the captured reference server version info.
func (c *Catalog) ReferenceVersion() map[string]any { return c.version }

// ReadReference reads an embedded reference file (e.g. OpenAPI documents).
func ReadReference(name string) ([]byte, error) { return referenceFS.ReadFile("reference/" + name) }
