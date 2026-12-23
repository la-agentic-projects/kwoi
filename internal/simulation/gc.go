package simulation

import (
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// syncDependents handles dependents of a deleted owner (background propagation): dependents
// whose remaining owners all vanished are deleted, others lose the reference.
func (e *Engine) syncDependents(k key) error {
	for _, ref := range k.c.Store.Dependents(k.uid) {
		res := k.c.Resources().Get(ref.Resource)
		if res == nil {
			continue
		}
		o, err := k.c.Store.Get(res.ID, ref.Namespace, ref.Name)
		if err != nil {
			continue
		}
		obj, err := registry.DecodeStored(res, o)
		if err != nil {
			return err
		}
		m, _ := meta.Accessor(obj)
		otherOwnerAlive := false
		for _, or := range m.GetOwnerReferences() {
			if or.UID != k.uid && e.ownerExists(k.c, ref.Namespace, or) {
				otherOwnerAlive = true
			}
		}
		if otherOwnerAlive {
			if err := e.removeOwnerRef(k.c, res, ref.Namespace, ref.Name, k.uid); err != nil {
				return err
			}
			continue
		}
		if m.GetDeletionTimestamp() != nil {
			continue
		}
		bg := metav1.DeletePropagationBackground
		uid := m.GetUID()
		if _, _, err := e.reg.Delete(k.c.Store, res, ref.Namespace, ref.Name, registry.DeleteOptions{PropagationPolicy: &bg, Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return err
		}
	}
	return nil
}

func (e *Engine) ownerExists(c *cluster.Cluster, ns string, or metav1.OwnerReference) bool {
	gv, err := schema.ParseGroupVersion(or.APIVersion)
	if err != nil {
		return false
	}
	res, ok := c.Resources().ByGroupKind(schema.GroupKind{Group: gv.Group, Kind: or.Kind})
	if !ok {
		return false
	}
	if !res.Namespaced {
		ns = ""
	}
	o, err := c.Store.Get(res.ID, ns, or.Name)
	return err == nil && o.UID == or.UID
}

func (e *Engine) removeOwnerRef(c *cluster.Cluster, res *resources.Resource, ns, name string, owner types.UID) error {
	_, err := e.reg.GuaranteedUpdate(c.Store, res, ns, name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
		m, _ := meta.Accessor(cur)
		refs := m.GetOwnerReferences()
		out := refs[:0]
		for _, r := range refs {
			if r.UID != owner {
				out = append(out, r)
			}
		}
		m.SetOwnerReferences(out)
		return cur, nil
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// syncOwnerFinalizers processes the orphan and foregroundDeletion finalizers of a
// terminating owner.
func (e *Engine) syncOwnerFinalizers(k key) error {
	res := k.c.Resources().Get(k.res)
	if res == nil {
		return nil
	}
	o, err := k.c.Store.Get(res.ID, k.ns, k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(res, o)
	if err != nil {
		return err
	}
	m, _ := meta.Accessor(obj)
	if m.GetDeletionTimestamp() == nil {
		return nil
	}
	has := func(f string) bool {
		for _, x := range m.GetFinalizers() {
			if x == f {
				return true
			}
		}
		return false
	}
	uid := m.GetUID()
	var done string
	switch {
	case has(registry.FinalizerOrphan):
		for _, ref := range k.c.Store.Dependents(uid) {
			dres := k.c.Resources().Get(ref.Resource)
			if dres == nil {
				continue
			}
			if err := e.removeOwnerRef(k.c, dres, ref.Namespace, ref.Name, uid); err != nil {
				return err
			}
		}
		done = registry.FinalizerOrphan
	case has(registry.FinalizerForeground):
		deps := k.c.Store.Dependents(uid)
		if len(deps) > 0 {
			fg := metav1.DeletePropagationForeground
			for _, ref := range deps {
				dres := k.c.Resources().Get(ref.Resource)
				if dres == nil {
					continue
				}
				if _, _, err := e.reg.Delete(k.c.Store, dres, ref.Namespace, ref.Name, registry.DeleteOptions{PropagationPolicy: &fg}); err != nil && !apierrors.IsNotFound(err) {
					return err
				}
			}
			e.addAfter(k, 200*time.Millisecond)
			return nil
		}
		done = registry.FinalizerForeground
	default:
		return nil
	}
	_, err = e.reg.GuaranteedUpdate(k.c.Store, res, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
		cm, _ := meta.Accessor(cur)
		if cm.GetUID() != uid {
			return cur, nil
		}
		var fs []string
		for _, f := range cm.GetFinalizers() {
			if f != done {
				fs = append(fs, f)
			}
		}
		cm.SetFinalizers(fs)
		return cur, nil
	})
	return err
}

// syncOrphanedPods is the pod GC's gcOrphaned: after the quarantine, pods bound to a node that
// no longer exists are marked Failed (DisruptionTarget DeletionByPodGC) and force-deleted.
func (e *Engine) syncOrphanedPods(k key) error {
	cs := k.c.Store
	if _, err := cs.Get(e.nodes.ID, "", k.name); err == nil {
		return nil // the node came back
	}
	lr, err := cs.List(e.pods.ID, memory.ListOptions{})
	if err != nil {
		return err
	}
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	zero := int64(0)
	for _, o := range lr.Items {
		obj, err := registry.DecodeStored(e.pods, o)
		if err != nil {
			continue
		}
		p := obj.(*corev1.Pod)
		if p.Spec.NodeName != k.name {
			continue
		}
		if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			if _, err := e.reg.GuaranteedUpdate(cs, e.pods, p.Namespace, p.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
				cp := cur.(*corev1.Pod)
				if cp.UID != p.UID {
					return cp, nil
				}
				cp.Status.Phase = corev1.PodFailed
				setCondition(cp, corev1.DisruptionTarget, corev1.ConditionTrue, "DeletionByPodGC", now)
				for i := range cp.Status.Conditions {
					if cp.Status.Conditions[i].Type == corev1.DisruptionTarget {
						cp.Status.Conditions[i].Message = "PodGC: node no longer exists"
					}
				}
				return cp, nil
			}); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
		if _, _, err := e.reg.Delete(cs, e.pods, p.Namespace, p.Name, registry.DeleteOptions{GracePeriod: &zero, Preconditions: &metav1.Preconditions{UID: &p.UID}}); err != nil &&
			!apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return err
		}
	}
	return nil
}
