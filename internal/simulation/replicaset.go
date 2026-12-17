package simulation

import (
	"sort"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
)

func controllerRef(owner metav1.Object, gvk metav1.GroupVersionKind) metav1.OwnerReference {
	t := true
	return metav1.OwnerReference{APIVersion: gvk.Group + "/" + gvk.Version, Kind: gvk.Kind, Name: owner.GetName(), UID: owner.GetUID(), Controller: &t, BlockOwnerDeletion: &t}
}

// owned returns the decoded objects of resource res that list uid as an owner.
func (e *Engine) owned(c *cluster.Cluster, res *resources.Resource, uid types.UID) ([]runtime.Object, error) {
	var out []runtime.Object
	for _, ref := range c.Store.Dependents(uid) {
		if ref.Resource != res.ID {
			continue
		}
		o, err := c.Store.Get(res.ID, ref.Namespace, ref.Name)
		if err != nil {
			continue
		}
		obj, err := registry.DecodeStored(res, o)
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

func podActive(p *corev1.Pod) bool {
	return p.DeletionTimestamp == nil && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed
}

// podAvailable reports readiness for at least minReadySeconds; wait is the remaining time.
func podAvailable(p *corev1.Pod, minReady int32, now time.Time) (bool, time.Duration) {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			if minReady == 0 {
				return true, 0
			}
			left := c.LastTransitionTime.Add(time.Duration(minReady) * time.Second).Sub(now)
			return left <= 0, left
		}
	}
	return false, 0
}

// syncReplicaSet maintains spec.replicas pods and the ReplicaSet status.
func (e *Engine) syncReplicaSet(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.replicasets.ID, k.ns, k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.replicasets, o)
	if err != nil {
		return err
	}
	rs := obj.(*appsv1.ReplicaSet)
	if rs.DeletionTimestamp != nil {
		return nil
	}
	podObjs, err := e.owned(k.c, e.pods, rs.UID)
	if err != nil {
		return err
	}
	var active []*corev1.Pod
	for _, po := range podObjs {
		if p := po.(*corev1.Pod); podActive(p) {
			active = append(active, p)
		}
	}
	want := int32(1)
	if rs.Spec.Replicas != nil {
		want = *rs.Spec.Replicas
	}
	diff := int(want) - len(active)
	switch {
	case diff > 0:
		for i := 0; i < diff; i++ {
			if err := e.createPod(k, rs); err != nil {
				return err
			}
		}
	case diff < 0:
		sort.Slice(active, func(i, j int) bool { return deletionRank(active[i], active[j]) })
		for _, p := range active[:-diff] {
			if _, _, err := e.reg.Delete(cs, e.pods, p.Namespace, p.Name, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
	}
	now := time.Now()
	st := appsv1.ReplicaSetStatus{Replicas: int32(len(active)), FullyLabeledReplicas: int32(len(active)), ObservedGeneration: rs.Generation}
	var recheck time.Duration
	for _, p := range active {
		if podReady(p) {
			st.ReadyReplicas++
		}
		if ok, left := podAvailable(p, rs.Spec.MinReadySeconds, now); ok {
			st.AvailableReplicas++
		} else if left > 0 && (recheck == 0 || left < recheck) {
			recheck = left
		}
	}
	if recheck > 0 {
		e.addAfter(k, recheck)
	}
	st.Conditions = rs.Status.Conditions
	if apiequality.Semantic.DeepEqual(st, rs.Status) {
		return nil
	}
	_, err = e.reg.GuaranteedUpdate(cs, e.replicasets, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		r := cur.(*appsv1.ReplicaSet)
		if r.UID != rs.UID {
			return r, nil
		}
		st.Conditions = r.Status.Conditions
		r.Status = st
		return r, nil
	})
	return err
}

// deletionRank orders pods for scale-down: unscheduled, then not ready, then newest first.
func deletionRank(a, b *corev1.Pod) bool {
	if (a.Spec.NodeName == "") != (b.Spec.NodeName == "") {
		return a.Spec.NodeName == ""
	}
	if podReady(a) != podReady(b) {
		return !podReady(a)
	}
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return b.CreationTimestamp.Before(&a.CreationTimestamp)
	}
	return a.Name > b.Name
}

func (e *Engine) createPod(k key, rs *appsv1.ReplicaSet) error {
	t := rs.Spec.Template
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: rs.Name + "-", Namespace: rs.Namespace,
			Labels: copyStrMap(t.Labels), Annotations: copyStrMap(t.Annotations), Finalizers: t.Finalizers,
			OwnerReferences: []metav1.OwnerReference{controllerRef(rs, metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "ReplicaSet"})},
		},
		Spec: *t.Spec.DeepCopy(),
	}
	_, err := e.reg.Create(k.c.Store, e.pods, pod, registry.WriteOptions{FieldManager: "kube-controller-manager"})
	if apierrors.IsForbidden(err) { // namespace terminating
		return nil
	}
	return err
}

func copyStrMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
