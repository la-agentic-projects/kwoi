package registry

import (
	"fmt"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/kube-openapi/pkg/validation/spec"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Server-side apply uses apimachinery's structured-merge-diff field manager with a type
// converter built from the embedded OpenAPI v2 definitions. The converter is built lazily on
// the first apply request, so simulations that never use SSA do not pay its memory.
type ssa struct {
	load func() (map[string]*spec.Schema, error) // OpenAPI v3 component schemas

	once sync.Once
	tc   managedfields.TypeConverter
	err  error

	mu  sync.Mutex
	fms map[fmKey]*managedfields.FieldManager
}

// EnableServerSideApply configures SSA with a loader for the OpenAPI v2 document.
// EnableServerSideApply enables apply with a type converter built from the schemas returned
// by load. Use the OpenAPI v3 component schemas: unlike v2 they carry field defaults, which
// structured-merge-diff needs for list-map keys (containerPort+protocol defaults to TCP), as
// in kube-apiserver. With v2 schemas, re-applying ports without protocol duplicated entries.
func (r *Registry) EnableServerSideApply(load func() (map[string]*spec.Schema, error)) {
	r.ssa = &ssa{load: load, fms: map[fmKey]*managedfields.FieldManager{}}
}

type defaulter struct{}

func (defaulter) Default(obj runtime.Object) { resources.Default(obj) }

func (s *ssa) fieldManager(res *resources.Resource) (*managedfields.FieldManager, error) {
	s.once.Do(func() {
		defs, err := s.load()
		if err != nil {
			s.err = err
			return
		}
		s.tc, s.err = managedfields.NewTypeConverter(defs, false)
	})
	if s.err != nil {
		return nil, fmt.Errorf("server-side apply unavailable: %w", s.err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := fmKey{res.GVK, res.Custom}
	if fm, ok := s.fms[key]; ok {
		return fm, nil
	}
	var fm *managedfields.FieldManager
	var err error
	switch {
	case res.Custom:
		// No OpenAPI schema is published for custom resources: maps/lists are deduced
		// (lists are atomic), as for CRDs without structural schemas.
		fm, err = managedfields.NewDefaultCRDFieldManager(managedfields.NewDeducedTypeConverter(), nopConverter{}, defaulter{}, unstructuredCreater{},
			res.GVK, res.GVK.GroupVersion(), "", nil)
	case res.Unstructured:
		fm, err = managedfields.NewDefaultCRDFieldManager(s.tc, nopConverter{}, defaulter{}, unstructuredCreater{},
			res.GVK, res.GVK.GroupVersion(), "", nil)
	default:
		fm, err = managedfields.NewDefaultFieldManager(s.tc, runtime.UnsafeObjectConvertor(scheme.Scheme), defaulter{}, scheme.Scheme,
			res.GVK, res.GVK.GroupVersion(), "", nil)
	}
	if err != nil {
		return nil, err
	}
	s.fms[key] = fm
	return fm, nil
}

// fmKey identifies a field manager. Custom resource IDs are per cluster, so the key is the
// GVK (custom resources use a schema-independent deduced type converter).
type fmKey struct {
	gvk    schema.GroupVersionKind
	custom bool
}

// nopConverter converts unstructured objects between versions by rewriting apiVersion
// (custom resources use conversion strategy None).
type nopConverter struct{}

func (nopConverter) Convert(in, out, context any) error {
	ui, ok1 := in.(*unstructured.Unstructured)
	uo, ok2 := out.(*unstructured.Unstructured)
	if !ok1 || !ok2 {
		return fmt.Errorf("nopConverter: unsupported types %T -> %T", in, out)
	}
	uo.Object = runtime.DeepCopyJSON(ui.Object)
	return nil
}

func (nopConverter) ConvertToVersion(in runtime.Object, gv runtime.GroupVersioner) (runtime.Object, error) {
	u, ok := in.(*unstructured.Unstructured)
	if !ok {
		return nil, fmt.Errorf("nopConverter: unsupported type %T", in)
	}
	if gvk, ok := gv.KindForGroupVersionKinds([]schema.GroupVersionKind{u.GroupVersionKind()}); ok {
		u.SetGroupVersionKind(gvk)
	}
	return u, nil
}

func (nopConverter) ConvertFieldLabel(gvk schema.GroupVersionKind, label, value string) (string, string, error) {
	return label, value, nil
}

type unstructuredCreater struct{}

func (unstructuredCreater) New(gvk schema.GroupVersionKind) (runtime.Object, error) {
	u := &unstructured.Unstructured{Object: map[string]any{}}
	u.SetGroupVersionKind(gvk)
	return u, nil
}

// trackUpdate records a non-apply update in managedFields for objects that already carry
// managedFields (i.e. objects managed with server-side apply). Objects without managedFields
// are left untouched to save memory (documented deviation).
func (r *Registry) trackUpdate(res *resources.Resource, cur, obj runtime.Object, manager string) runtime.Object {
	if r.ssa == nil {
		return obj
	}
	m, err := meta.Accessor(obj)
	if err != nil || len(m.GetManagedFields()) == 0 {
		return obj
	}
	fm, err := r.ssa.fieldManager(res)
	if err != nil {
		return obj
	}
	if manager == "" {
		manager = "unknown"
	}
	return fm.UpdateNoErrors(cur, obj, manager)
}

// ApplyOptions configure a server-side apply request.
type ApplyOptions struct {
	Manager string
	Force   bool
	DryRun  bool
}

// Apply performs server-side apply of an applied configuration, creating the object if it
// does not exist. It returns the stored object and whether it was created.
func (r *Registry) Apply(cs *memory.ClusterStore, res *resources.Resource, ns, name string, applied *unstructured.Unstructured, opts ApplyOptions) (*storage.Object, bool, error) {
	if r.ssa == nil {
		return nil, false, apierrors.NewBadRequest("server-side apply is not enabled")
	}
	if opts.Manager == "" {
		return nil, false, apierrors.NewBadRequest("fieldManager is required for apply requests")
	}
	fm, err := r.ssa.fieldManager(res)
	if err != nil {
		return nil, false, apierrors.NewInternalError(err)
	}
	if _, err := cs.Get(res.ID, ns, name); err != nil {
		// Create: apply onto an empty object.
		live := res.New()
		lm, _ := meta.Accessor(live)
		lm.SetName(name)
		lm.SetNamespace(ns)
		out, err := fm.Apply(live, applied, opts.Manager, opts.Force)
		if err != nil {
			return nil, false, applyErr(err)
		}
		o, err := r.Create(cs, res, out, WriteOptions{DryRun: opts.DryRun, KeepManagedFields: true})
		if apierrors.IsAlreadyExists(err) {
			return r.Apply(cs, res, ns, name, applied, opts) // raced with a create
		}
		return o, err == nil, err
	}
	o, err := r.GuaranteedUpdate(cs, res, ns, name, WriteOptions{DryRun: opts.DryRun, KeepManagedFields: true}, func(cur runtime.Object) (runtime.Object, error) {
		out, err := fm.Apply(cur, applied, opts.Manager, opts.Force)
		if err != nil {
			return nil, applyErr(err)
		}
		return out, nil
	})
	return o, false, err
}

func applyErr(err error) error {
	var se apierrors.APIStatus
	if ok := asStatus(err, &se); ok {
		return err
	}
	return apierrors.NewBadRequest(err.Error())
}

func asStatus(err error, target *apierrors.APIStatus) bool {
	s, ok := err.(apierrors.APIStatus)
	if ok {
		*target = s
	}
	return ok
}
