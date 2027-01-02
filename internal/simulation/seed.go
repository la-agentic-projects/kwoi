package simulation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/registry"
)

// Seed profiles: named sets of manifests that every cluster using the profile contains from
// the start, like the operators' CRDs and objects of a real cluster. They are applied when a
// cluster is created, reset or restored (ADR 0028), so simulated clusters can be as large as
// real ones without a client creating the objects.

// SeedProfile is a parsed seed profile. It is immutable after loading.
type SeedProfile struct {
	Name string
	docs []seedDoc // namespaces, then CRDs, then everything else in file order
}

type seedDoc struct {
	gvk       schema.GroupVersionKind
	namespace string
	name      string
	data      []byte // JSON
	source    string // file:document, for errors
}

// Len returns the number of objects in the profile.
func (p *SeedProfile) Len() int { return len(p.docs) }

// LoadSeedProfile reads YAML or JSON manifests (multi-document files; directories are read
// recursively, *.yaml, *.yml and *.json, sorted by path). List kinds (v1 List) are expanded.
func LoadSeedProfile(name string, paths []string) (*SeedProfile, error) {
	if err := cluster.ValidateName(name); err != nil {
		return nil, fmt.Errorf("seed profile: %w", err)
	}
	var files []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("seed profile %s: %w", name, err)
		}
		if !fi.IsDir() {
			files = append(files, p)
			continue
		}
		var found []string
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".yaml", ".yml", ".json":
				if !d.IsDir() {
					found = append(found, path)
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("seed profile %s: %w", name, err)
		}
		sort.Strings(found)
		files = append(files, found...)
	}
	var nss, crds, rest []seedDoc
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("seed profile %s: %w", name, err)
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
		for i := 1; ; i++ {
			var u unstructured.Unstructured
			if err := dec.Decode(&u.Object); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return nil, fmt.Errorf("seed profile %s: %s document %d: %w", name, f, i, err)
			}
			if len(u.Object) == 0 {
				continue // empty document
			}
			items := []unstructured.Unstructured{u}
			if u.IsList() {
				l, err := u.ToList()
				if err != nil {
					return nil, fmt.Errorf("seed profile %s: %s document %d: %w", name, f, i, err)
				}
				items = l.Items
			}
			for _, it := range items {
				d, err := newSeedDoc(&it, fmt.Sprintf("%s:%d", f, i))
				if err != nil {
					return nil, fmt.Errorf("seed profile %s: %w", name, err)
				}
				switch d.gvk.GroupKind() {
				case schema.GroupKind{Kind: "Namespace"}:
					nss = append(nss, d)
				case schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}:
					crds = append(crds, d)
				default:
					rest = append(rest, d)
				}
			}
		}
	}
	docs := append(append(nss, crds...), rest...)
	if len(docs) == 0 {
		return nil, fmt.Errorf("seed profile %s: no manifests in %v", name, paths)
	}
	return &SeedProfile{Name: name, docs: docs}, nil
}

func newSeedDoc(u *unstructured.Unstructured, source string) (seedDoc, error) {
	gvk := u.GroupVersionKind()
	if gvk.Kind == "" || gvk.Version == "" || u.GetName() == "" {
		return seedDoc{}, fmt.Errorf("%s: apiVersion, kind and metadata.name are required", source)
	}
	// Server-set fields of an exported object would be rejected or misleading.
	for _, f := range []string{"uid", "resourceVersion", "creationTimestamp", "managedFields", "generation", "selfLink"} {
		unstructured.RemoveNestedField(u.Object, "metadata", f)
	}
	data, err := u.MarshalJSON()
	if err != nil {
		return seedDoc{}, fmt.Errorf("%s: %w", source, err)
	}
	return seedDoc{gvk: gvk, namespace: u.GetNamespace(), name: u.GetName(), data: data, source: source}, nil
}

// SetSeedProfiles makes profiles available to clusters (before clusters are created).
func (e *Engine) SetSeedProfiles(p map[string]*SeedProfile) { e.seedProfiles = p }

// SeedProfile returns a loaded profile.
func (e *Engine) SeedProfile(name string) (*SeedProfile, bool) {
	p, ok := e.seedProfiles[name]
	return p, ok
}

// ApplySeed creates the profile's objects in the cluster: namespaces, then CRDs (their types
// are served right away), then the other objects. Missing namespaces of namespaced objects
// are created. Existing objects are kept. It returns the number of objects created and the
// joined errors of objects that could not be created.
func (e *Engine) ApplySeed(c *cluster.Cluster, p *SeedProfile) (int, error) {
	cs := c.Store
	opts := registry.WriteOptions{FieldManager: "kwoi-seed"}
	var errs []error
	created := 0
	crdsServed := false
	ensured := map[string]bool{}
	for _, d := range p.docs {
		if !crdsServed && d.gvk.GroupKind() != (schema.GroupKind{Kind: "Namespace"}) &&
			d.gvk.GroupKind() != (schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}) {
			// Serve the new types now instead of waiting for the CRD controller.
			if err := e.syncCRDs(key{c: c, kind: ctrlCRD}); err != nil {
				errs = append(errs, fmt.Errorf("serve CRDs: %w", err))
			}
			crdsServed = true
		}
		res, ok := c.Resources().ByGroupKind(d.gvk.GroupKind())
		if !ok || res.GVK.Version != d.gvk.Version {
			errs = append(errs, fmt.Errorf("%s: %s is not served (missing CRD or another version)", d.source, d.gvk))
			continue
		}
		ns := d.namespace
		if res.Namespaced && ns == "" {
			ns = "default" // like kubectl apply without --namespace
		}
		if res.Namespaced && !ensured[ns] {
			ensured[ns] = true
			nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
			if _, err := e.reg.Create(cs, e.namespaces, nsObj, opts); err == nil {
				created++
			} else if !apierrors.IsAlreadyExists(err) {
				errs = append(errs, fmt.Errorf("%s: namespace %s: %w", d.source, ns, err))
				continue
			}
		}
		obj, _, err := registry.Decode(res, d.data, false)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", d.source, err))
			continue
		}
		if m, err := meta.Accessor(obj); err == nil && res.Namespaced {
			m.SetNamespace(ns)
		}
		if _, err := e.reg.Create(cs, res, obj, opts); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				errs = append(errs, fmt.Errorf("%s: %s %s: %w", d.source, d.gvk.Kind, d.name, err))
			}
			continue
		}
		created++
	}
	if !crdsServed {
		if err := e.syncCRDs(key{c: c, kind: ctrlCRD}); err != nil {
			errs = append(errs, fmt.Errorf("serve CRDs: %w", err))
		}
	}
	metrics.SeededObjects.Add(float64(created))
	if len(errs) > 10 {
		errs = append(errs[:10], fmt.Errorf("... and %d more", len(errs)-10))
	}
	return created, errors.Join(errs...)
}

// seed applies the cluster's seed profile during bootstrap; failures are logged (profiles are
// checked when the server starts, see app.Start).
func (e *Engine) seed(c *cluster.Cluster) {
	name := c.Config().SeedProfile
	if name == "" {
		return
	}
	p, ok := e.seedProfiles[name]
	if !ok {
		e.log.Warn("seed profile not loaded", "cluster", c.Name, "profile", name)
		return
	}
	if _, err := e.ApplySeed(c, p); err != nil {
		metrics.SeedErrors.Inc()
		e.log.Warn("seed profile", "cluster", c.Name, "profile", name, "err", err)
	}
}
