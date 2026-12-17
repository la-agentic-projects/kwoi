package simulation

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	utilrand "k8s.io/apimachinery/pkg/util/rand"

	"kwoi.dev/kwoi/internal/registry"
)

const (
	revisionAnnotation        = "deployment.kubernetes.io/revision"
	desiredReplicasAnnotation = "deployment.kubernetes.io/desired-replicas"
	maxReplicasAnnotation     = "deployment.kubernetes.io/max-replicas"
	podTemplateHashLabel      = appsv1.DefaultDeploymentUniqueLabelKey
)

// templateHash computes a pod-template-hash (FNV-32a of the JSON template and collision
// count; the value differs from kube-controller-manager's spew-based hash).
func templateHash(t *corev1.PodTemplateSpec, collision *int32) string {
	h := fnv.New32a()
	b, _ := json.Marshal(t)
	h.Write(b)
	if collision != nil {
		fmt.Fprintf(h, "%d", *collision)
	}
	return utilrand.SafeEncodeString(fmt.Sprint(h.Sum32()))
}

func equalIgnoreHash(a, b *corev1.PodTemplateSpec) bool {
	a, b = a.DeepCopy(), b.DeepCopy()
	delete(a.Labels, podTemplateHashLabel)
	delete(b.Labels, podTemplateHashLabel)
	return apiequality.Semantic.DeepEqual(a, b)
}

func revision(o metav1.Object) int64 {
	v, _ := strconv.ParseInt(o.GetAnnotations()[revisionAnnotation], 10, 64)
	return v
}

func resolveFenceposts(d *appsv1.Deployment) (surge, unavailable int32) {
	replicas := int(*d.Spec.Replicas)
	ru := d.Spec.Strategy.RollingUpdate
	if ru == nil {
		return 0, 1
	}
	s, _ := intstr.GetScaledValueFromIntOrPercent(intstr.ValueOrDefault(ru.MaxSurge, intstr.FromInt32(0)), replicas, true)
	u, _ := intstr.GetScaledValueFromIntOrPercent(intstr.ValueOrDefault(ru.MaxUnavailable, intstr.FromInt32(0)), replicas, false)
	if s == 0 && u == 0 {
		u = 1
	}
	return int32(s), int32(u)
}

func rsReplicas(rs *appsv1.ReplicaSet) int32 {
	if rs.Spec.Replicas == nil {
		return 0
	}
	return *rs.Spec.Replicas
}

// syncDeployment implements a simplified deployment controller: it creates the ReplicaSet for
// the current template, performs Recreate or RollingUpdate (maxSurge/maxUnavailable) scaling,
// cleans up old ReplicaSets and maintains status and conditions.
func (e *Engine) syncDeployment(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.deployments.ID, k.ns, k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.deployments, o)
	if err != nil {
		return err
	}
	d := obj.(*appsv1.Deployment)
	if d.DeletionTimestamp != nil {
		return nil
	}
	rsObjs, err := e.owned(k.c, e.replicasets, d.UID)
	if err != nil {
		return err
	}
	var newRS *appsv1.ReplicaSet
	var oldRSs []*appsv1.ReplicaSet
	maxRev := int64(0)
	for _, ro := range rsObjs {
		rs := ro.(*appsv1.ReplicaSet)
		if rs.DeletionTimestamp != nil {
			continue
		}
		if r := revision(rs); r > maxRev {
			maxRev = r
		}
		if newRS == nil && equalIgnoreHash(&rs.Spec.Template, &d.Spec.Template) {
			newRS = rs
		} else {
			oldRSs = append(oldRSs, rs)
		}
	}
	sort.Slice(oldRSs, func(i, j int) bool { return revision(oldRSs[i]) < revision(oldRSs[j]) })
	replicas := *d.Spec.Replicas
	surge, unavailable := resolveFenceposts(d)
	createdNew := false

	if !d.Spec.Paused {
		oldTotal := int32(0)
		for _, rs := range oldRSs {
			oldTotal += rsReplicas(rs)
		}
		if newRS == nil {
			start := replicas
			switch {
			case d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType && oldTotal > 0:
				start = 0
			case d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType && oldTotal > 0:
				start = max(0, min(replicas, replicas+surge-oldTotal))
			}
			if newRS, err = e.createReplicaSet(k, d, start, maxRev+1); err != nil {
				return err
			}
			createdNew = true
		} else if revision(newRS) < maxRev || newRS.Annotations[revisionAnnotation] == "" {
			// Rollback to an older template: it becomes the newest revision.
			rev := strconv.FormatInt(maxRev+1, 10)
			if newRS, err = e.updateRS(k, newRS, func(r *appsv1.ReplicaSet) { setAnn(r, revisionAnnotation, rev) }); err != nil {
				return err
			}
		}
		if d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType {
			running := int32(0)
			for _, rs := range oldRSs {
				if rsReplicas(rs) > 0 {
					if _, err := e.scaleRS(k, rs, 0, d); err != nil {
						return err
					}
				}
				running += rs.Status.Replicas
			}
			if running == 0 && rsReplicas(newRS) != replicas {
				if newRS, err = e.scaleRS(k, newRS, replicas, d); err != nil {
					return err
				}
			}
		} else if !createdNew {
			// Scale up the new ReplicaSet within maxSurge.
			total := rsReplicas(newRS) + oldTotal
			target := rsReplicas(newRS)
			switch {
			case target > replicas:
				target = replicas
			case target < replicas:
				if room := replicas + surge - total; room > 0 {
					target = min(replicas, target+room)
				}
			}
			if target != rsReplicas(newRS) {
				if newRS, err = e.scaleRS(k, newRS, target, d); err != nil {
					return err
				}
			}
			// Scale down old ReplicaSets within maxUnavailable.
			available := newRS.Status.AvailableReplicas
			for _, rs := range oldRSs {
				available += rs.Status.AvailableReplicas
			}
			canDown := available - (replicas - unavailable)
			for _, rs := range oldRSs {
				cur := rsReplicas(rs)
				if cur == 0 {
					continue
				}
				unhealthy := max(0, cur-rs.Status.AvailableReplicas)
				down := min(cur, unhealthy+max(0, canDown))
				if down <= 0 {
					continue
				}
				if unhealthy < down {
					canDown -= down - unhealthy
				}
				if _, err := e.scaleRS(k, rs, cur-down, d); err != nil {
					return err
				}
			}
		}
		if err := e.cleanupOldRSs(k, d, oldRSs); err != nil {
			return err
		}
	}
	return e.updateDeploymentStatus(k, d, newRS, oldRSs, createdNew, unavailable)
}

func setAnn(o metav1.Object, k, v string) {
	a := o.GetAnnotations()
	if a == nil {
		a = map[string]string{}
	}
	a[k] = v
	o.SetAnnotations(a)
}

func (e *Engine) createReplicaSet(k key, d *appsv1.Deployment, replicas int32, rev int64) (*appsv1.ReplicaSet, error) {
	tmpl := d.Spec.Template.DeepCopy()
	hash := templateHash(tmpl, d.Status.CollisionCount)
	if tmpl.Labels == nil {
		tmpl.Labels = map[string]string{}
	}
	tmpl.Labels[podTemplateHashLabel] = hash
	sel := d.Spec.Selector.DeepCopy()
	if sel.MatchLabels == nil {
		sel.MatchLabels = map[string]string{}
	}
	sel.MatchLabels[podTemplateHashLabel] = hash
	surge, _ := resolveFenceposts(d)
	ann := copyStrMap(d.Annotations)
	if ann == nil {
		ann = map[string]string{}
	}
	delete(ann, "kubectl.kubernetes.io/last-applied-configuration")
	ann[revisionAnnotation] = strconv.FormatInt(rev, 10)
	ann[desiredReplicasAnnotation] = strconv.Itoa(int(*d.Spec.Replicas))
	ann[maxReplicasAnnotation] = strconv.Itoa(int(*d.Spec.Replicas + surge))
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: d.Name + "-" + hash, Namespace: d.Namespace, Labels: copyStrMap(tmpl.Labels), Annotations: ann,
			OwnerReferences: []metav1.OwnerReference{controllerRef(d, metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"})}},
		Spec: appsv1.ReplicaSetSpec{Replicas: &replicas, MinReadySeconds: d.Spec.MinReadySeconds, Selector: sel, Template: *tmpl},
	}
	o, err := e.reg.Create(k.c.Store, e.replicasets, rs, registry.WriteOptions{FieldManager: "kube-controller-manager"})
	if apierrors.IsAlreadyExists(err) {
		// Hash collision with a ReplicaSet of a different template: bump collisionCount.
		_, uerr := e.reg.GuaranteedUpdate(k.c.Store, e.deployments, d.Namespace, d.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
			dd := cur.(*appsv1.Deployment)
			n := int32(0)
			if dd.Status.CollisionCount != nil {
				n = *dd.Status.CollisionCount
			}
			n++
			dd.Status.CollisionCount = &n
			return dd, nil
		})
		if uerr != nil {
			return nil, uerr
		}
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	obj, err := registry.DecodeStored(e.replicasets, o)
	if err != nil {
		return nil, err
	}
	return obj.(*appsv1.ReplicaSet), nil
}

func (e *Engine) updateRS(k key, rs *appsv1.ReplicaSet, mut func(*appsv1.ReplicaSet)) (*appsv1.ReplicaSet, error) {
	o, err := e.reg.GuaranteedUpdate(k.c.Store, e.replicasets, rs.Namespace, rs.Name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
		r := cur.(*appsv1.ReplicaSet)
		if r.UID != rs.UID {
			return nil, apierrors.NewConflict(e.replicasets.GVR.GroupResource(), rs.Name, fmt.Errorf("uid changed"))
		}
		mut(r)
		return r, nil
	})
	if err != nil {
		return nil, err
	}
	obj, err := registry.DecodeStored(e.replicasets, o)
	if err != nil {
		return nil, err
	}
	return obj.(*appsv1.ReplicaSet), nil
}

func (e *Engine) scaleRS(k key, rs *appsv1.ReplicaSet, n int32, d *appsv1.Deployment) (*appsv1.ReplicaSet, error) {
	surge, _ := resolveFenceposts(d)
	return e.updateRS(k, rs, func(r *appsv1.ReplicaSet) {
		r.Spec.Replicas = &n
		setAnn(r, desiredReplicasAnnotation, strconv.Itoa(int(*d.Spec.Replicas)))
		setAnn(r, maxReplicasAnnotation, strconv.Itoa(int(*d.Spec.Replicas+surge)))
	})
}

func (e *Engine) cleanupOldRSs(k key, d *appsv1.Deployment, oldRSs []*appsv1.ReplicaSet) error {
	limit := int32(10)
	if d.Spec.RevisionHistoryLimit != nil {
		limit = *d.Spec.RevisionHistoryLimit
	}
	var idle []*appsv1.ReplicaSet
	for _, rs := range oldRSs {
		if rsReplicas(rs) == 0 && rs.Status.Replicas == 0 {
			idle = append(idle, rs)
		}
	}
	for i := 0; i < len(idle)-int(limit); i++ {
		uid := idle[i].UID
		if _, _, err := e.reg.Delete(k.c.Store, e.replicasets, idle[i].Namespace, idle[i].Name, registry.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func setDeployCondition(st *appsv1.DeploymentStatus, c appsv1.DeploymentCondition) {
	for i := range st.Conditions {
		cur := &st.Conditions[i]
		if cur.Type != c.Type {
			continue
		}
		if cur.Status == c.Status && cur.Reason == c.Reason && cur.Message == c.Message {
			return
		}
		if cur.Status == c.Status {
			c.LastTransitionTime = cur.LastTransitionTime
		}
		*cur = c
		return
	}
	st.Conditions = append(st.Conditions, c)
}

func getDeployCondition(st *appsv1.DeploymentStatus, t appsv1.DeploymentConditionType) *appsv1.DeploymentCondition {
	for i := range st.Conditions {
		if st.Conditions[i].Type == t {
			return &st.Conditions[i]
		}
	}
	return nil
}

func (e *Engine) updateDeploymentStatus(k key, d *appsv1.Deployment, newRS *appsv1.ReplicaSet, oldRSs []*appsv1.ReplicaSet, createdNew bool, maxUnavailable int32) error {
	replicas := *d.Spec.Replicas
	st := *d.Status.DeepCopy()
	st.ObservedGeneration = d.Generation
	st.Replicas, st.ReadyReplicas, st.AvailableReplicas, st.UpdatedReplicas = 0, 0, 0, 0
	specTotal := int32(0)
	all := oldRSs
	if newRS != nil {
		all = append([]*appsv1.ReplicaSet{newRS}, oldRSs...)
		st.UpdatedReplicas = newRS.Status.Replicas
	}
	for _, rs := range all {
		st.Replicas += rs.Status.Replicas
		st.ReadyReplicas += rs.Status.ReadyReplicas
		st.AvailableReplicas += rs.Status.AvailableReplicas
		specTotal += rsReplicas(rs)
	}
	st.UnavailableReplicas = max(0, specTotal-st.AvailableReplicas)
	if newRS != nil && st.UpdatedReplicas == 0 && rsReplicas(newRS) == 0 && replicas == 0 {
		st.UpdatedReplicas = 0
	}
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	if st.AvailableReplicas >= replicas-maxUnavailable {
		setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue, Reason: "MinimumReplicasAvailable",
			Message: "Deployment has minimum availability.", LastUpdateTime: now, LastTransitionTime: now})
	} else {
		setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, Reason: "MinimumReplicasUnavailable",
			Message: "Deployment does not have minimum availability.", LastUpdateTime: now, LastTransitionTime: now})
	}
	complete := newRS != nil && st.UpdatedReplicas == replicas && st.Replicas == replicas && st.AvailableReplicas == replicas
	rsName := ""
	if newRS != nil {
		rsName = newRS.Name
	}
	prog := getDeployCondition(&st, appsv1.DeploymentProgressing)
	switch {
	case d.Spec.Paused:
		setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionUnknown, Reason: "DeploymentPaused",
			Message: "Deployment is paused", LastUpdateTime: now, LastTransitionTime: now})
	case complete:
		setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable",
			Message: fmt.Sprintf("ReplicaSet %q has successfully progressed.", rsName), LastUpdateTime: now, LastTransitionTime: now})
	case createdNew:
		setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetCreated",
			Message: fmt.Sprintf("Created new replica set %q", rsName), LastUpdateTime: now, LastTransitionTime: now})
	default:
		deadline := time.Duration(600) * time.Second
		if d.Spec.ProgressDeadlineSeconds != nil {
			deadline = time.Duration(*d.Spec.ProgressDeadlineSeconds) * time.Second
		}
		progressed := !apiequality.Semantic.DeepEqual(statusCounts(st), statusCounts(d.Status))
		switch {
		case progressed || prog == nil:
			setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated",
				Message: fmt.Sprintf("ReplicaSet %q is progressing.", rsName), LastUpdateTime: now, LastTransitionTime: now})
			if c := getDeployCondition(&st, appsv1.DeploymentProgressing); c != nil {
				c.LastUpdateTime = now
			}
			e.addAfter(k, deadline)
		case prog.Reason != "ProgressDeadlineExceeded" && now.Sub(prog.LastUpdateTime.Time) >= deadline:
			setDeployCondition(&st, appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
				Message: fmt.Sprintf("ReplicaSet %q has timed out progressing.", rsName), LastUpdateTime: now, LastTransitionTime: now})
		case prog.Reason != "ProgressDeadlineExceeded":
			e.addAfter(k, deadline-now.Sub(prog.LastUpdateTime.Time))
		}
	}
	if newRS != nil && d.Annotations[revisionAnnotation] != newRS.Annotations[revisionAnnotation] {
		rev := newRS.Annotations[revisionAnnotation]
		if _, err := e.reg.GuaranteedUpdate(k.c.Store, e.deployments, d.Namespace, d.Name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
			dd := cur.(*appsv1.Deployment)
			setAnn(dd, revisionAnnotation, rev)
			return dd, nil
		}); err != nil {
			return err
		}
	}
	if apiequality.Semantic.DeepEqual(st, d.Status) {
		return nil
	}
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.deployments, d.Namespace, d.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		dd := cur.(*appsv1.Deployment)
		if dd.UID != d.UID {
			return dd, nil
		}
		if dd.Generation != d.Generation {
			return nil, apierrors.NewConflict(e.deployments.GVR.GroupResource(), d.Name, fmt.Errorf("generation changed"))
		}
		dd.Status = st
		return dd, nil
	})
	return err
}

func statusCounts(s appsv1.DeploymentStatus) [5]int32 {
	return [5]int32{s.Replicas, s.UpdatedReplicas, s.ReadyReplicas, s.AvailableReplicas, s.UnavailableReplicas}
}
