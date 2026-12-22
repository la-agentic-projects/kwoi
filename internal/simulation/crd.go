package simulation

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

var customVerbs = metav1.Verbs{"delete", "deletecollection", "get", "list", "patch", "create", "update", "watch"}

type crdInfo struct {
	u        *unstructured.Unstructured
	gr       schema.GroupResource
	kind     string
	terminal bool // deletionTimestamp set
}

// syncCRDs rebuilds the cluster's resource view from its CustomResourceDefinitions, maintains
// CRD status (NamesAccepted, Established, storedVersions) and performs CRD deletion cleanup.
// Like kube-apiserver, a new CRD becomes served asynchronously (shortly after creation).
func (e *Engine) syncCRDs(k key) error {
	c := k.c
	lr, err := c.Store.List(e.crds.ID, memory.ListOptions{})
	if err != nil {
		return nil
	}
	var crds []crdInfo
	for _, o := range lr.Items {
		obj, err := registry.DecodeStored(e.crds, o)
		if err != nil {
			return err
		}
		u := obj.(*unstructured.Unstructured)
		group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
		plural, _, _ := unstructured.NestedString(u.Object, "spec", "names", "plural")
		kind, _, _ := unstructured.NestedString(u.Object, "spec", "names", "kind")
		crds = append(crds, crdInfo{u: u, gr: schema.GroupResource{Group: group, Resource: plural}, kind: kind, terminal: u.GetDeletionTimestamp() != nil})
	}
	// Build and publish the new view before reporting Established.
	view := e.buildView(c, crds)
	c.SetResources(view)
	requeue := false
	defined := map[schema.GroupResource]bool{}
	for _, ci := range crds {
		defined[ci.gr] = true
	}
	// Instances whose CRD vanished without cleanup (deleted before the finalizer was added).
	for gr, id := range c.CustomIDs() {
		if !defined[gr] {
			c.Store.DeleteAll(id)
		}
	}
	for _, ci := range crds {
		if ci.terminal {
			done, err := e.cleanupCRD(c, view, ci)
			if err != nil {
				return err
			}
			requeue = requeue || !done
			continue
		}
		if err := e.updateCRDStatus(c, ci); err != nil {
			return err
		}
	}
	if requeue {
		e.addAfter(k, 200*time.Millisecond)
	}
	return nil
}

// schemaHashes caches openAPIV3Schema hashes by CRD UID, resourceVersion and version, so view
// rebuilds (one per CRD change) do not re-serialize every schema. Bounded: reset when full.
var (
	schemaHashMu sync.Mutex
	schemaHashes = map[string]string{}
)

const maxSchemaHashes = 100000

func schemaHash(u *unstructured.Unstructured, version string, vm map[string]any) string {
	sch, ok, _ := unstructured.NestedMap(vm, "schema", "openAPIV3Schema")
	if !ok {
		return ""
	}
	key := string(u.GetUID()) + "/" + u.GetResourceVersion() + "/" + version
	schemaHashMu.Lock()
	h, hit := schemaHashes[key]
	schemaHashMu.Unlock()
	if hit {
		return h
	}
	b, err := json.Marshal(sch) // map keys are sorted: deterministic
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	h = hex.EncodeToString(sum[:16])
	schemaHashMu.Lock()
	if len(schemaHashes) >= maxSchemaHashes {
		schemaHashes = map[string]string{}
	}
	schemaHashes[key] = h
	schemaHashMu.Unlock()
	return h
}

func storageVersionHash(group, version, kind string) string {
	h := sha256.Sum256([]byte(group + "/" + version + "/" + kind))
	return base64.StdEncoding.EncodeToString(h[:8])
}

func (e *Engine) buildView(c *cluster.Cluster, crds []crdInfo) *resources.View {
	var custom []*resources.Resource
	storage := map[resources.ID]*resources.Resource{}
	groupVersions := map[string]map[string]bool{}
	for _, ci := range crds {
		if _, isBase := e.cat.ByGVR(schema.GroupVersionResource{Group: ci.gr.Group, Resource: ci.gr.Resource}); isBase || ci.gr.Resource == "" {
			continue
		}
		u := ci.u.Object
		scope, _, _ := unstructured.NestedString(u, "spec", "scope")
		singular, _, _ := unstructured.NestedString(u, "spec", "names", "singular")
		listKind, _, _ := unstructured.NestedString(u, "spec", "names", "listKind")
		shortNames, _, _ := unstructured.NestedStringSlice(u, "spec", "names", "shortNames")
		categories, _, _ := unstructured.NestedStringSlice(u, "spec", "names", "categories")
		if singular == "" {
			singular = strings.ToLower(ci.kind)
		}
		if listKind == "" {
			listKind = ci.kind + "List"
		}
		id := c.CustomID(ci.gr)
		versions, _, _ := unstructured.NestedSlice(u, "spec", "versions")
		for _, v := range versions {
			vm, _ := v.(map[string]any)
			name, _ := vm["name"].(string)
			served, _ := vm["served"].(bool)
			isStorage, _ := vm["storage"].(bool)
			if name == "" || (!served && !isStorage) {
				continue
			}
			r := &resources.Resource{
				ID:       id,
				GVR:      schema.GroupVersionResource{Group: ci.gr.Group, Version: name, Resource: ci.gr.Resource},
				GVK:      schema.GroupVersionKind{Group: ci.gr.Group, Version: name, Kind: ci.kind},
				ListKind: listKind, Namespaced: scope == "Namespaced", Unstructured: true, Custom: true, HasGeneration: true,
				Subresources: map[string]metav1.APIResource{},
			}
			r.API = metav1.APIResource{Name: ci.gr.Resource, SingularName: singular, Namespaced: r.Namespaced, Kind: ci.kind,
				Verbs: customVerbs, ShortNames: shortNames, Categories: categories, StorageVersionHash: storageVersionHash(ci.gr.Group, name, ci.kind)}
			if _, ok, _ := unstructured.NestedMap(vm, "subresources", "status"); ok {
				r.HasStatus = true
				r.Subresources["status"] = metav1.APIResource{Name: ci.gr.Resource + "/status", Namespaced: r.Namespaced, Kind: ci.kind, Verbs: metav1.Verbs{"get", "patch", "update"}}
			}
			cols, _, _ := unstructured.NestedSlice(vm, "additionalPrinterColumns")
			for _, col := range cols {
				cm, _ := col.(map[string]any)
				pc := resources.PrinterColumn{}
				pc.Name, _ = cm["name"].(string)
				pc.Type, _ = cm["type"].(string)
				pc.Format, _ = cm["format"].(string)
				pc.Description, _ = cm["description"].(string)
				pc.JSONPath, _ = cm["jsonPath"].(string)
				if p, ok := cm["priority"].(int64); ok {
					pc.Priority = int32(p)
				}
				r.PrinterColumns = append(r.PrinterColumns, pc)
			}
			r.SchemaHash = schemaHash(ci.u, name, vm)
			r.SetObjectPrefix()
			if isStorage {
				storage[id] = r
			}
			if !served {
				continue
			}
			custom = append(custom, r)
			if groupVersions[ci.gr.Group] == nil {
				groupVersions[ci.gr.Group] = map[string]bool{}
			}
			groupVersions[ci.gr.Group][name] = true
		}
	}
	var groups []resources.CustomGroup
	for g, vs := range groupVersions {
		cg := resources.CustomGroup{Name: g}
		for v := range vs {
			cg.Versions = append(cg.Versions, v)
		}
		// Preferred version first (Kubernetes version priority: v2 > v1 > v1beta1 > v1alpha1).
		sort.Slice(cg.Versions, func(i, j int) bool { return version.CompareKubeAwareVersionStrings(cg.Versions[i], cg.Versions[j]) > 0 })
		groups = append(groups, cg)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	sort.Slice(custom, func(i, j int) bool {
		if custom[i].GVR.GroupVersion() != custom[j].GVR.GroupVersion() {
			return custom[i].GVR.GroupVersion().String() < custom[j].GVR.GroupVersion().String()
		}
		return custom[i].GVR.Resource < custom[j].GVR.Resource
	})
	return resources.NewView(e.cat, custom, storage, groups)
}

func setCRDCondition(conds []any, typ, status, reason, msg string, now string) ([]any, bool) {
	for i, c := range conds {
		cm, _ := c.(map[string]any)
		if cm["type"] == typ {
			if cm["status"] == status && cm["reason"] == reason {
				return conds, false
			}
			conds[i] = map[string]any{"type": typ, "status": status, "reason": reason, "message": msg, "lastTransitionTime": now}
			return conds, true
		}
	}
	return append(conds, map[string]any{"type": typ, "status": status, "reason": reason, "message": msg, "lastTransitionTime": now}), true
}

func (e *Engine) updateCRDStatus(c *cluster.Cluster, ci crdInfo) error {
	_, err := e.reg.GuaranteedUpdate(c.Store, e.crds, "", ci.u.GetName(), registry.WriteOptions{FieldManager: "kube-apiserver", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		u := cur.(*unstructured.Unstructured)
		now := metav1.Now().UTC().Format(time.RFC3339)
		names, _, _ := unstructured.NestedMap(u.Object, "spec", "names")
		if names != nil {
			if _, ok := names["singular"]; !ok {
				names["singular"] = strings.ToLower(ci.kind)
			}
			if _, ok := names["listKind"]; !ok {
				names["listKind"] = ci.kind + "List"
			}
			_ = unstructured.SetNestedMap(u.Object, names, "status", "acceptedNames")
		}
		conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
		conds, _ = setCRDCondition(conds, "NamesAccepted", "True", "NoConflicts", "no conflicts found", now)
		conds, _ = setCRDCondition(conds, "Established", "True", "InitialNamesAccepted", "the initial names have been accepted", now)
		_ = unstructured.SetNestedSlice(u.Object, conds, "status", "conditions")
		stored, _, _ := unstructured.NestedStringSlice(u.Object, "status", "storedVersions")
		versions, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
		for _, v := range versions {
			vm, _ := v.(map[string]any)
			if s, _ := vm["storage"].(bool); s {
				name, _ := vm["name"].(string)
				found := false
				for _, x := range stored {
					found = found || x == name
				}
				if !found {
					stored = append(stored, name)
				}
			}
		}
		_ = unstructured.SetNestedStringSlice(u.Object, stored, "status", "storedVersions")
		return u, nil
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// cleanupCRD deletes all instances of a terminating CRD; when none remain it removes the
// cleanup finalizer so the CRD is deleted. It returns true when finished.
func (e *Engine) cleanupCRD(c *cluster.Cluster, view *resources.View, ci crdInfo) (bool, error) {
	id := c.CustomID(ci.gr)
	res := view.Get(id)
	lr, err := c.Store.List(id, memory.ListOptions{})
	if err != nil {
		return true, nil
	}
	if len(lr.Items) > 0 && res != nil {
		for _, o := range lr.Items {
			if _, _, err := e.reg.Delete(c.Store, res, o.Namespace, o.Name, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return false, err
			}
		}
		if lr2, _ := c.Store.List(id, memory.ListOptions{}); len(lr2.Items) > 0 {
			return false, nil
		}
	}
	_, err = e.reg.GuaranteedUpdate(c.Store, e.crds, "", ci.u.GetName(), registry.WriteOptions{FieldManager: "kube-apiserver"}, func(cur runtime.Object) (runtime.Object, error) {
		u := cur.(*unstructured.Unstructured)
		var fs []string
		for _, f := range u.GetFinalizers() {
			if f != registry.CRDCleanupFinalizer {
				fs = append(fs, f)
			}
		}
		u.SetFinalizers(fs)
		return u, nil
	})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	return err == nil, err
}
