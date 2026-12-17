package registry

import (
	"encoding/json"
	"fmt"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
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
	load func() ([]byte, error) // OpenAPI v2 JSON

	once sync.Once
	tc   managedfields.TypeConverter
	err  error

	mu  sync.Mutex
	fms map[resources.ID]*managedfields.FieldManager
}

// EnableServerSideApply configures SSA with a loader for the OpenAPI v2 document.
func (r *Registry) EnableServerSideApply(loadOpenAPIV2 func() ([]byte, error)) {
	r.ssa = &ssa{load: loadOpenAPIV2, fms: map[resources.ID]*managedfields.FieldManager{}}
}

type defaulter struct{}

func (defaulter) Default(obj runtime.Object) { resources.Default(obj) }

func (s *ssa) fieldManager(res *resources.Resource) (*managedfields.FieldManager, error) {
	s.once.Do(func() {
		raw, err := s.load()
		if err != nil {
			s.err = err
			return
		}
		var doc spec.Swagger
		if err := json.Unmarshal(raw, &doc); err != nil {
			s.err = err
			return
		}
		defs := make(map[string]*spec.Schema, len(doc.Definitions))
		for k, v := range doc.Definitions {
			v := v
			defs[k] = &v
		}
		s.tc, s.err = managedfields.NewTypeConverter(defs, false)
	})
	if s.err != nil {
		return nil, fmt.Errorf("server-side apply unavailable: %w", s.err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fm, ok := s.fms[res.ID]; ok {
		return fm, nil
	}
	fm, err := managedfields.NewDefaultFieldManager(s.tc, runtime.UnsafeObjectConvertor(scheme.Scheme), defaulter{}, scheme.Scheme,
		res.GVK, res.GVK.GroupVersion(), "", nil)
	if err != nil {
		return nil, err
	}
	s.fms[res.ID] = fm
	return fm, nil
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
