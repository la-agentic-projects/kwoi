package registry

import (
	"errors"
	"fmt"
	certificatesv1 "k8s.io/api/certificates/v1"
	"reflect"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

var emptyGVK = schema.GroupVersionKind{}

// Finalizers used by deletion propagation.
const (
	FinalizerOrphan     = metav1.FinalizerOrphanDependents
	FinalizerForeground = metav1.FinalizerDeleteDependents
)

const maxRetries = 16

// Registry applies object semantics. It is stateless apart from configuration and shared by
// all clusters.
type Registry struct {
	Catalog *resources.Catalog
	// Now returns the current time (injectable for tests).
	Now func() time.Time
	// Seed makes generated names and synthetic addresses reproducible.
	Seed int64
	// NotReadyTolerationSeconds and UnreachableTolerationSeconds are added to new pods as
	// NoExecute tolerations, like kube-apiserver's DefaultTolerationSeconds admission plugin
	// (--default-not-ready-toleration-seconds, --default-unreachable-toleration-seconds).
	NotReadyTolerationSeconds, UnreachableTolerationSeconds int64

	ssa *ssa
}

// DefaultTolerationSeconds is kube-apiserver's default for both toleration flags.
const DefaultTolerationSeconds = 300

// New creates a registry.
func New(c *resources.Catalog) *Registry {
	return &Registry{Catalog: c, Now: time.Now, NotReadyTolerationSeconds: DefaultTolerationSeconds,
		UnreachableTolerationSeconds: DefaultTolerationSeconds}
}

// addDefaultTolerations mirrors the DefaultTolerationSeconds admission plugin: pods that do not
// tolerate the not-ready/unreachable NoExecute taints get tolerations with a time limit.
func (r *Registry) addDefaultTolerations(pod *corev1.Pod) {
	notReady, unreachable := false, false
	for _, t := range pod.Spec.Tolerations {
		noExec := t.Effect == corev1.TaintEffectNoExecute || t.Effect == ""
		notReady = notReady || (noExec && (t.Key == corev1.TaintNodeNotReady || t.Key == ""))
		unreachable = unreachable || (noExec && (t.Key == corev1.TaintNodeUnreachable || t.Key == ""))
	}
	if !notReady {
		s := r.NotReadyTolerationSeconds
		pod.Spec.Tolerations = append(pod.Spec.Tolerations, corev1.Toleration{Key: corev1.TaintNodeNotReady,
			Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &s})
	}
	if !unreachable {
		s := r.UnreachableTolerationSeconds
		pod.Spec.Tolerations = append(pod.Spec.Tolerations, corev1.Toleration{Key: corev1.TaintNodeUnreachable,
			Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &s})
	}
}

func (r *Registry) now() metav1.Time { return metav1.NewTime(r.Now().Truncate(time.Second)) }

// WriteOptions modify writes.
type WriteOptions struct {
	DryRun bool
	// Subresource is "" for the main resource, "status" or "finalize" (namespaces).
	Subresource string
	// AllFields lets internal controllers change spec and status in one write (like the
	// pods/binding subresource does for nodeName and the PodScheduled condition).
	AllFields bool
	// KeepManagedFields stores managedFields as provided (server-side apply results).
	KeepManagedFields bool
	// FieldManager names the writer for managedFields tracking of non-apply updates.
	FieldManager string
}

func qualifiedResource(res *resources.Resource) schema.GroupResource { return res.GVR.GroupResource() }

// MapError converts storage errors into Kubernetes API errors.
func MapError(res *resources.Resource, name string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrNotFound):
		return apierrors.NewNotFound(qualifiedResource(res), name)
	case errors.Is(err, storage.ErrExists):
		return apierrors.NewAlreadyExists(qualifiedResource(res), name)
	case errors.Is(err, storage.ErrConflict):
		return apierrors.NewConflict(qualifiedResource(res), name, errors.New(registryConflictMsg))
	case errors.Is(err, storage.ErrClusterDeleted):
		return apierrors.NewServiceUnavailable("cluster is being deleted")
	}
	var se apierrors.APIStatus
	if errors.As(err, &se) {
		return err
	}
	return apierrors.NewInternalError(err)
}

const registryConflictMsg = "the object has been modified; please apply your changes to the latest version and try again"

// Get returns the stored object.
func (r *Registry) Get(cs *memory.ClusterStore, res *resources.Resource, ns, name string) (*storage.Object, error) {
	o, err := cs.Get(res.ID, ns, name)
	return o, MapError(res, name, err)
}

// Create stores a new object after setting system metadata, defaulting and validation.
func (r *Registry) Create(cs *memory.ClusterStore, res *resources.Resource, obj runtime.Object, opts WriteOptions) (*storage.Object, error) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	if m.GetName() == "" && m.GetGenerateName() != "" {
		m.SetName(r.generateName(cs, res, m.GetNamespace(), m.GetGenerateName()))
	}
	if res.Namespaced {
		if err := r.admitNamespace(cs, m.GetNamespace()); err != nil {
			return nil, err
		}
	} else {
		m.SetNamespace("")
	}
	m.SetUID(uuid.NewUUID())
	m.SetCreationTimestamp(r.now())
	m.SetDeletionTimestamp(nil)
	m.SetDeletionGracePeriodSeconds(nil)
	if !opts.KeepManagedFields {
		m.SetManagedFields(nil)
	}
	if res.HasGeneration {
		m.SetGeneration(1)
	} else {
		m.SetGeneration(0)
	}
	if res.HasStatus && res.GVR.Resource != "nodes" && res.GVR.Resource != "persistentvolumes" {
		resetStatus(obj)
	}
	if ns, ok := obj.(*corev1.Namespace); ok {
		ns.Spec.Finalizers = []corev1.FinalizerName{corev1.FinalizerKubernetes}
	}
	if pod, ok := obj.(*corev1.Pod); ok {
		if pod.Spec.ServiceAccountName == "" {
			pod.Spec.ServiceAccountName = "default"
		}
		pod.Spec.DeprecatedServiceAccount = pod.Spec.ServiceAccountName
		r.addDefaultTolerations(pod)
	}
	if svc, ok := obj.(*corev1.Service); ok {
		allocateServiceIPs(svc, r.Seed, m.GetNamespace(), m.GetName())
	}
	if ds, ok := obj.(*appsv1.DaemonSet); ok {
		setTemplateGeneration(ds, 1)
	}
	resources.Default(obj)
	errs := Validate(res, obj, nil)
	if u, ok := obj.(*unstructured.Unstructured); ok && res.Custom {
		errs = append(errs, r.admitCustom(cs, res, u, nil, false)...)
	}
	if len(errs) > 0 {
		return nil, apierrors.NewInvalid(res.GVK.GroupKind(), m.GetName(), errs)
	}
	pending, err := encode(cs, res, obj)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if opts.DryRun {
		if _, err := cs.Get(res.ID, m.GetNamespace(), m.GetName()); err == nil {
			return nil, apierrors.NewAlreadyExists(qualifiedResource(res), m.GetName())
		}
		return pending.Finalize(0), nil
	}
	o, err := cs.Create(res.ID, pending)
	return o, MapError(res, m.GetName(), err)
}

func (r *Registry) admitNamespace(cs *memory.ClusterStore, ns string) error {
	if ns == "" {
		return apierrors.NewBadRequest("namespace is required for namespaced resources")
	}
	nsRes := r.Catalog.MustGVR("", "v1", "namespaces")
	o, err := cs.Get(nsRes.ID, "", ns)
	if err != nil {
		return MapError(nsRes, ns, err)
	}
	obj, err := DecodeStored(nsRes, o)
	if err != nil {
		return apierrors.NewInternalError(err)
	}
	if obj.(*corev1.Namespace).DeletionTimestamp != nil {
		return apierrors.NewForbidden(schema.GroupResource{}, "", fmt.Errorf("unable to create new content in namespace %s because it is being terminated", ns))
	}
	return nil
}

// Update replaces an object (PUT). The object's resourceVersion, if set, is a precondition.
func (r *Registry) Update(cs *memory.ClusterStore, res *resources.Resource, obj runtime.Object, opts WriteOptions) (*storage.Object, error) {
	m, err := meta.Accessor(obj)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	return r.GuaranteedUpdate(cs, res, m.GetNamespace(), m.GetName(), opts, func(runtime.Object) (runtime.Object, error) {
		return obj.DeepCopyObject(), nil
	})
}

// UpdateFunc computes the desired object from the current one. The current object passed in
// may be modified and returned.
type UpdateFunc func(cur runtime.Object) (runtime.Object, error)

// GuaranteedUpdate retries fn on storage conflicts. If the object returned by fn carries a
// resourceVersion different from the current one, a Conflict error is returned (precondition).
func (r *Registry) GuaranteedUpdate(cs *memory.ClusterStore, res *resources.Resource, ns, name string, opts WriteOptions, fn UpdateFunc) (*storage.Object, error) {
	for i := 0; i < maxRetries; i++ {
		cur, err := cs.Get(res.ID, ns, name)
		if err != nil {
			return nil, MapError(res, name, err)
		}
		var o *storage.Object
		// The stored JSON is decoded once for decoding and for the no-op check.
		err = cur.ReadTemp(func(curData []byte) error {
			curObj, _, err := Decode(res, curData, false)
			if err != nil {
				return apierrors.NewInternalError(err)
			}
			newObj, err := fn(curObj.DeepCopyObject())
			if err != nil {
				return err
			}
			o, err = r.updateFrom(cs, res, cur, curData, curObj, newObj, opts)
			return err
		})
		if errors.Is(err, storage.ErrConflict) {
			continue
		}
		return o, err
	}
	return nil, apierrors.NewConflict(qualifiedResource(res), name, errors.New("too many conflicts"))
}

// updateFrom writes newObj replacing cur. It returns storage.ErrConflict (unwrapped) when the
// store changed concurrently so callers can retry.
func (r *Registry) updateFrom(cs *memory.ClusterStore, res *resources.Resource, cur *storage.Object, curData []byte, curObj, newObj runtime.Object, opts WriteOptions) (*storage.Object, error) {
	nm, err := meta.Accessor(newObj)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	om, _ := meta.Accessor(curObj)
	if rv := nm.GetResourceVersion(); rv != "" && rv != fmt.Sprint(cur.RV) {
		return nil, apierrors.NewConflict(qualifiedResource(res), om.GetName(), errors.New(registryConflictMsg))
	}
	if uid := nm.GetUID(); uid != "" && uid != om.GetUID() {
		return nil, apierrors.NewConflict(qualifiedResource(res), om.GetName(),
			fmt.Errorf("Precondition failed: UID in precondition: %s, UID in object meta: %s", uid, om.GetUID()))
	}
	if opts.Subresource == "finalize" {
		fin := newObj.(*corev1.Namespace).Spec.Finalizers
		newObj = curObj.DeepCopyObject()
		newObj.(*corev1.Namespace).Spec.Finalizers = fin
		nm, _ = meta.Accessor(newObj)
	} else if opts.Subresource == "approval" {
		// certificatesigningrequests/approval only changes the approval conditions.
		conds := newObj.(*certificatesv1.CertificateSigningRequest).Status.Conditions
		newObj = curObj.DeepCopyObject()
		newObj.(*certificatesv1.CertificateSigningRequest).Status.Conditions = conds
		nm, _ = meta.Accessor(newObj)
	} else if opts.Subresource == "status" {
		// Status updates only change status (metav1.ResetObjectMetaForStatus semantics).
		st := statusField(newObj)
		newObj = curObj.DeepCopyObject()
		setStatusField(newObj, st)
		nm, _ = meta.Accessor(newObj)
		if u, ok := newObj.(*unstructured.Unstructured); ok && res.Custom {
			if errs := r.admitCustom(cs, res, u, curObj.(*unstructured.Unstructured), true); len(errs) > 0 {
				return nil, apierrors.NewInvalid(res.GVK.GroupKind(), om.GetName(), errs)
			}
		}
	} else {
		// System-managed metadata is preserved from the current object.
		nm.SetNamespace(om.GetNamespace())
		nm.SetUID(om.GetUID())
		nm.SetCreationTimestamp(om.GetCreationTimestamp())
		nm.SetDeletionTimestamp(om.GetDeletionTimestamp())
		nm.SetDeletionGracePeriodSeconds(om.GetDeletionGracePeriodSeconds())
		nm.SetGeneration(om.GetGeneration())
		if !opts.KeepManagedFields && nm.GetManagedFields() == nil {
			nm.SetManagedFields(om.GetManagedFields())
		}
		if res.HasStatus && !opts.AllFields {
			setStatusField(newObj, statusField(curObj))
		}
		if csr, ok := newObj.(*certificatesv1.CertificateSigningRequest); ok && !opts.AllFields {
			// kube-apiserver silently keeps the spec of a CSR (and its status, see above).
			csr.Spec = curObj.(*certificatesv1.CertificateSigningRequest).Spec
		}
		if ns, ok := newObj.(*corev1.Namespace); ok && !opts.AllFields {
			// spec.finalizers are only changed through the finalize subresource.
			ns.Spec.Finalizers = curObj.(*corev1.Namespace).Spec.Finalizers
		}
		resources.Default(newObj)
		var customErrs field.ErrorList
		if u, ok := newObj.(*unstructured.Unstructured); ok && res.Custom {
			// Prune and default before managedFields and generation are computed.
			customErrs = r.admitCustom(cs, res, u, curObj.(*unstructured.Unstructured), false)
		}
		if !opts.KeepManagedFields {
			newObj = r.trackUpdate(res, curObj, newObj, opts.FieldManager)
			nm, _ = meta.Accessor(newObj)
		}
		if res.HasGeneration && !apiequality.Semantic.DeepEqual(specField(newObj), specField(curObj)) {
			nm.SetGeneration(om.GetGeneration() + 1)
		}
		if ds, ok := newObj.(*appsv1.DaemonSet); ok {
			old := curObj.(*appsv1.DaemonSet)
			gen := templateGeneration(old)
			if !apiequality.Semantic.DeepEqual(ds.Spec.Template, old.Spec.Template) {
				gen++
			}
			setTemplateGeneration(ds, gen)
		}
		if errs := append(Validate(res, newObj, curObj), customErrs...); len(errs) > 0 {
			return nil, apierrors.NewInvalid(res.GVK.GroupKind(), om.GetName(), errs)
		}
	}
	// A terminating object whose finalizers are all removed is deleted.
	if nm.GetDeletionTimestamp() != nil && len(nm.GetFinalizers()) == 0 && !namespaceFinalizing(newObj) && !podTerminating(newObj) {
		if opts.DryRun {
			return cur, nil
		}
		final, err := encode(cs, res, newObj)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		o, err := cs.Delete(res.ID, cur.Namespace, cur.Name, cur.RV, final)
		if errors.Is(err, storage.ErrConflict) {
			return nil, err
		}
		return o, MapError(res, cur.Name, err)
	}
	pending, err := encode(cs, res, newObj)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	if sameExceptRV(pending, cur, curData) {
		return cur, nil // no-op update: no new resourceVersion, no watch event
	}
	if opts.DryRun {
		return pending.Finalize(cur.RV), nil
	}
	pending.Compress() // outside the store lock
	o, err := cs.Update(res.ID, pending, cur.RV)
	if errors.Is(err, storage.ErrConflict) {
		return nil, err
	}
	return o, MapError(res, cur.Name, err)
}

func namespaceFinalizing(obj runtime.Object) bool {
	ns, ok := obj.(*corev1.Namespace)
	return ok && len(ns.Spec.Finalizers) > 0
}

// podTerminating is true for a pod in graceful deletion: it is removed by the simulated
// kubelet, not by finalizer removal.
func podTerminating(obj runtime.Object) bool {
	p, ok := obj.(*corev1.Pod)
	return ok && p.DeletionGracePeriodSeconds != nil && *p.DeletionGracePeriodSeconds > 0
}

// DeleteOptions configure deletion.
type DeleteOptions struct {
	DryRun            bool
	Preconditions     *metav1.Preconditions
	PropagationPolicy *metav1.DeletionPropagation
	GracePeriod       *int64
}

// Delete deletes an object or starts graceful/finalizer-driven deletion. It returns the
// resulting object and whether it was removed from storage.
func (r *Registry) Delete(cs *memory.ClusterStore, res *resources.Resource, ns, name string, opts DeleteOptions) (*storage.Object, bool, error) {
	for i := 0; i < maxRetries; i++ {
		cur, err := cs.Get(res.ID, ns, name)
		if err != nil {
			return nil, false, MapError(res, name, err)
		}
		if p := opts.Preconditions; p != nil {
			if p.ResourceVersion != nil && *p.ResourceVersion != fmt.Sprint(cur.RV) {
				return nil, false, apierrors.NewConflict(qualifiedResource(res), name,
					fmt.Errorf("Precondition failed: ResourceVersion in precondition: %s, ResourceVersion in object meta: %d", *p.ResourceVersion, cur.RV))
			}
			if p.UID != nil && *p.UID != cur.UID {
				return nil, false, apierrors.NewConflict(qualifiedResource(res), name,
					fmt.Errorf("Precondition failed: UID in precondition: %s, UID in object meta: %s", *p.UID, cur.UID))
			}
		}
		obj, err := DecodeStored(res, cur)
		if err != nil {
			return nil, false, apierrors.NewInternalError(err)
		}
		m, _ := meta.Accessor(obj)
		changed := false
		finalizers := m.GetFinalizers()
		if pp := opts.PropagationPolicy; pp != nil && m.GetDeletionTimestamp() == nil {
			switch *pp {
			case metav1.DeletePropagationOrphan:
				finalizers, changed = addFinalizer(finalizers, FinalizerOrphan)
			case metav1.DeletePropagationForeground:
				finalizers, changed = addFinalizer(finalizers, FinalizerForeground)
			}
		}
		if isCRD(res) && m.GetDeletionTimestamp() == nil {
			// Like apiextensions-apiserver: deleting a CRD adds the cleanup finalizer; the CRD
			// controller removes it after all instances are deleted.
			finalizers, changed = addFinalizer(finalizers, CRDCleanupFinalizer)
		}
		graceful := false
		if pod, ok := obj.(*corev1.Pod); ok {
			grace := int64(0)
			if pod.Spec.TerminationGracePeriodSeconds != nil {
				grace = *pod.Spec.TerminationGracePeriodSeconds
			}
			if opts.GracePeriod != nil {
				grace = *opts.GracePeriod
			}
			terminal := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
			if grace > 0 && pod.Spec.NodeName != "" && !terminal {
				graceful = true
				if pod.DeletionTimestamp == nil || (pod.DeletionGracePeriodSeconds != nil && grace < *pod.DeletionGracePeriodSeconds) {
					ts := metav1.NewTime(r.Now().Add(time.Duration(grace) * time.Second).Truncate(time.Second))
					m.SetDeletionTimestamp(&ts)
					m.SetDeletionGracePeriodSeconds(&grace)
					changed = true
				}
			} else if pod.DeletionGracePeriodSeconds != nil && *pod.DeletionGracePeriodSeconds > 0 {
				// Force deletion of a terminating pod.
				zero := int64(0)
				m.SetDeletionGracePeriodSeconds(&zero)
				changed = true
			}
		}
		if !graceful && (len(finalizers) > 0 || namespaceFinalizing(obj)) {
			if m.GetDeletionTimestamp() == nil {
				ts := r.now()
				zero := int64(0)
				m.SetDeletionTimestamp(&ts)
				m.SetDeletionGracePeriodSeconds(&zero)
				changed = true
			}
			if ns, ok := obj.(*corev1.Namespace); ok && ns.Status.Phase != corev1.NamespaceTerminating {
				ns.Status.Phase = corev1.NamespaceTerminating
				changed = true
			}
			graceful = true
		}
		if graceful {
			m.SetFinalizers(finalizers)
			if !changed {
				return cur, false, nil
			}
			pending, err := encode(cs, res, obj)
			if err != nil {
				return nil, false, apierrors.NewInternalError(err)
			}
			if opts.DryRun {
				return pending.Finalize(cur.RV), false, nil
			}
			pending.Compress() // outside the store lock
			o, err := cs.Update(res.ID, pending, cur.RV)
			if errors.Is(err, storage.ErrConflict) {
				continue
			}
			return o, false, MapError(res, name, err)
		}
		if opts.DryRun {
			return cur, true, nil
		}
		final, err := encode(cs, res, obj)
		if err != nil {
			return nil, false, apierrors.NewInternalError(err)
		}
		o, err := cs.Delete(res.ID, ns, name, cur.RV, final)
		if errors.Is(err, storage.ErrConflict) {
			continue
		}
		return o, err == nil, MapError(res, name, err)
	}
	return nil, false, apierrors.NewConflict(qualifiedResource(res), name, errors.New("too many conflicts"))
}

func addFinalizer(fs []string, f string) ([]string, bool) {
	for _, x := range fs {
		if x == f {
			return fs, false
		}
	}
	return append(fs, f), true
}

// UID returns the UID of a typed object.
func UID(obj runtime.Object) types.UID {
	m, err := meta.Accessor(obj)
	if err != nil {
		return ""
	}
	return m.GetUID()
}

func structField(obj runtime.Object, name string) reflect.Value {
	v := reflect.ValueOf(obj)
	if v.Kind() != reflect.Pointer {
		return reflect.Value{}
	}
	return v.Elem().FieldByName(name)
}

func specField(obj runtime.Object) any {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		// For custom resources everything except metadata and status is "spec".
		m := make(map[string]any, len(u.Object))
		for k, v := range u.Object {
			switch k {
			case "metadata", "status", "apiVersion", "kind":
			default:
				m[k] = v
			}
		}
		return m
	}
	f := structField(obj, "Spec")
	if !f.IsValid() {
		return nil
	}
	return f.Interface()
}

func statusField(obj runtime.Object) reflect.Value {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		st, ok := u.Object["status"]
		if !ok {
			return reflect.ValueOf(statusAbsent{})
		}
		return reflect.ValueOf(runtime.DeepCopyJSONValue(st))
	}
	f := structField(obj, "Status")
	if !f.IsValid() {
		return reflect.Value{}
	}
	cp := reflect.New(f.Type()).Elem()
	cp.Set(f)
	return cp
}

// statusAbsent marks a missing status of an unstructured object.
type statusAbsent struct{}

func setStatusField(obj runtime.Object, v reflect.Value) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		if !v.IsValid() {
			return
		}
		if _, absent := v.Interface().(statusAbsent); absent {
			delete(u.Object, "status")
		} else {
			u.Object["status"] = v.Interface()
		}
		return
	}
	f := structField(obj, "Status")
	if f.IsValid() && v.IsValid() && f.CanSet() {
		f.Set(v)
	}
}

func resetStatus(obj runtime.Object) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		delete(u.Object, "status")
		return
	}
	f := structField(obj, "Status")
	if f.IsValid() && f.CanSet() {
		f.Set(reflect.Zero(f.Type()))
	}
}

// DaemonSetTemplateGenerationKey stores the DaemonSet's template generation (apps/v1 keeps
// the internal spec.templateGeneration in this annotation).
const DaemonSetTemplateGenerationKey = "deprecated.daemonset.template.generation"

func templateGeneration(ds *appsv1.DaemonSet) int64 {
	g, err := strconv.ParseInt(ds.Annotations[DaemonSetTemplateGenerationKey], 10, 64)
	if err != nil || g < 1 {
		return 1
	}
	return g
}

func setTemplateGeneration(ds *appsv1.DaemonSet, g int64) {
	if ds.Annotations == nil {
		ds.Annotations = map[string]string{}
	}
	ds.Annotations[DaemonSetTemplateGenerationKey] = strconv.FormatInt(g, 10)
}
