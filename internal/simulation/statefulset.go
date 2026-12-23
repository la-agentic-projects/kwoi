package simulation

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/rand"

	"kwoi.dev/kwoi/internal/registry"
)

// StatefulSet simulation (task 27), following kube-controller-manager v1.37
// (pkg/controller/statefulset, with MaxUnavailableStatefulSet as on kind) and compared with
// kind: pods <set>-<ordinal> created and deleted in order (OrderedReady) or at once
// (Parallel), PVCs from volumeClaimTemplates, ControllerRevisions with the controller's
// hash, RollingUpdate (reverse ordinal, partition, maxUnavailable) and OnDelete.

var stsGVK = metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "StatefulSet"}

const (
	stsPodNameLabel  = appsv1.StatefulSetPodNameLabel // statefulset.kubernetes.io/pod-name
	stsPodIndexLabel = appsv1.PodIndexLabel           // apps.kubernetes.io/pod-index
	revisionHashKey  = "controller.kubernetes.io/hash"
)

// hashControllerRevision is history.HashControllerRevision: FNV-32 of the revision data and
// the collision count.
func hashControllerRevision(data []byte, collision int32) string {
	h := fnv.New32()
	_, _ = h.Write(data)
	_, _ = h.Write([]byte(strconv.FormatInt(int64(collision), 10)))
	return rand.SafeEncodeString(fmt.Sprint(h.Sum32()))
}

// stsOrdinal parses <set>-<ordinal>; -1 if the name does not match.
func stsOrdinal(set, pod string) int {
	rest, ok := strings.CutPrefix(pod, set+"-")
	if !ok {
		return -1
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 || strconv.Itoa(n) != rest {
		return -1
	}
	return n
}

func stsStartOrdinal(set *appsv1.StatefulSet) int {
	if set.Spec.Ordinals != nil {
		return int(set.Spec.Ordinals.Start)
	}
	return 0
}

func podRunningAndReady(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodRunning && podReady(p)
}

func podTerminal(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// stsRevision is one ControllerRevision with its decoded template.
type stsRevision struct {
	name     string
	template corev1.PodTemplateSpec
}

// syncStatefulSet reconciles revisions, pods, claims, the rolling update and the status.
func (e *Engine) syncStatefulSet(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.statefulsets.ID, k.ns, k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.statefulsets, o)
	if err != nil {
		return err
	}
	set := obj.(*appsv1.StatefulSet)
	podObjs, err := e.owned(k.c, e.pods, set.UID)
	if err != nil {
		return err
	}
	var pods []*corev1.Pod
	for _, po := range podObjs {
		p := po.(*corev1.Pod)
		if stsOrdinal(set.Name, p.Name) >= 0 {
			pods = append(pods, p)
		}
	}
	cur, upd, err := e.stsRevisions(k, set, pods)
	if err != nil {
		return err
	}
	now := time.Now()
	var recheck time.Duration
	available := func(p *corev1.Pod) bool {
		if !podRunningAndReady(p) {
			return false
		}
		ok, left := podAvailable(p, set.Spec.MinReadySeconds, now)
		if !ok && left > 0 && (recheck == 0 || left < recheck) {
			recheck = left
		}
		return ok
	}
	unavailable := func(p *corev1.Pod) bool { return p == nil || p.DeletionTimestamp != nil || !available(p) }

	collision := int32(0)
	if set.Status.CollisionCount != nil {
		collision = *set.Status.CollisionCount
	}
	st := appsv1.StatefulSetStatus{ObservedGeneration: set.Generation, CurrentRevision: cur.name, UpdateRevision: upd.name,
		CollisionCount: &collision, Conditions: set.Status.Conditions}

	replicaCount := 1
	if set.Spec.Replicas != nil {
		replicaCount = int(*set.Spec.Replicas)
	}
	start := stsStartOrdinal(set)
	replicas := make([]*corev1.Pod, replicaCount)
	var condemned []*corev1.Pod
	for _, p := range pods {
		ord := stsOrdinal(set.Name, p.Name)
		if ord >= start && ord < start+replicaCount {
			replicas[ord-start] = p
		} else {
			condemned = append(condemned, p)
		}
	}
	sort.Slice(condemned, func(i, j int) bool {
		return stsOrdinal(set.Name, condemned[i].Name) > stsOrdinal(set.Name, condemned[j].Name)
	})
	var firstUnhealthy *corev1.Pod
	for _, p := range replicas {
		if p != nil && unavailable(p) && firstUnhealthy == nil {
			firstUnhealthy = p
		}
	}
	for i := len(condemned) - 1; i >= 0; i-- {
		if unavailable(condemned[i]) && firstUnhealthy == nil {
			firstUnhealthy = condemned[i]
		}
	}
	finish := func() error {
		stsCountStatus(&st, slices.Concat(replicas, condemned), cur.name, upd.name, available)
		if set.Spec.UpdateStrategy.Type == appsv1.RollingUpdateStatefulSetStrategyType &&
			st.UpdatedReplicas == st.Replicas && st.ReadyReplicas == st.Replicas {
			st.CurrentReplicas, st.CurrentRevision = st.UpdatedReplicas, st.UpdateRevision
		}
		if recheck > 0 {
			e.addAfter(k, recheck)
		}
		return e.writeStatefulSetStatus(k, set, st)
	}
	if set.DeletionTimestamp != nil {
		return finish()
	}
	monotonic := set.Spec.PodManagementPolicy != appsv1.ParallelPodManagement
	partition := 0
	if ru := set.Spec.UpdateStrategy.RollingUpdate; ru != nil && ru.Partition != nil {
		partition = int(*ru.Partition)
	}

	// Replicas in ordinal order: replace terminal pods, create missing ones (with claims).
	for i := range replicas {
		ord := start + i
		p := replicas[i]
		switch {
		case p != nil && podTerminal(p):
			if p.DeletionTimestamp == nil {
				if err := e.deletePod(k, p); err != nil {
					return err
				}
			}
			if monotonic {
				return finish()
			}
			continue
		case p == nil:
			rev := upd
			if set.Spec.UpdateStrategy.Type == appsv1.RollingUpdateStatefulSetStrategyType && ord < start+partition {
				rev = cur
			}
			if err := e.createStatefulPod(k, set, rev, ord); err != nil {
				return err
			}
			if monotonic {
				return finish()
			}
			continue
		}
		if monotonic && (p.DeletionTimestamp != nil || !available(p)) {
			return finish()
		}
	}
	// Condemned pods (scale down) from the highest ordinal.
	for _, p := range condemned {
		if p.DeletionTimestamp != nil {
			if monotonic {
				return finish()
			}
			continue
		}
		if monotonic && !available(p) && p != firstUnhealthy {
			return finish()
		}
		if err := e.stsReleaseClaims(k, set, p); err != nil {
			return err
		}
		if err := e.deletePod(k, p); err != nil {
			return err
		}
		if monotonic {
			return finish()
		}
	}
	if set.Spec.UpdateStrategy.Type != appsv1.RollingUpdateStatefulSetStrategyType {
		return finish() // OnDelete
	}
	// RollingUpdate (updateStatefulSetAfterInvariantEstablished): reverse ordinal order,
	// above the partition, at most maxUnavailable pods unavailable.
	maxUnavailable := 1
	if ru := set.Spec.UpdateStrategy.RollingUpdate; ru != nil && ru.MaxUnavailable != nil {
		if v, err := intstr.GetScaledValueFromIntOrPercent(ru.MaxUnavailable, replicaCount, true); err == nil {
			maxUnavailable = max(v, 1)
		}
	}
	unavailablePods, needUpdate := 0, 0
	for _, p := range replicas {
		if unavailable(p) {
			unavailablePods++
			if !monotonic && p != nil && p.Labels[appsv1.ControllerRevisionHashLabelKey] != upd.name && p.DeletionTimestamp == nil {
				needUpdate++
			}
		}
	}
	if unavailablePods >= maxUnavailable && needUpdate == 0 {
		return finish()
	}
	outdated := func(p *corev1.Pod) bool {
		return p != nil && p.Labels[appsv1.ControllerRevisionHashLabelKey] != upd.name && p.DeletionTimestamp == nil
	}
	if !monotonic {
		for t := len(replicas) - 1; t >= partition; t-- {
			if p := replicas[t]; outdated(p) && !available(p) {
				if err := e.deletePod(k, p); err != nil {
					return err
				}
			}
		}
		budget := maxUnavailable - unavailablePods
		for t := len(replicas) - 1; t >= partition && budget > 0; t-- {
			if p := replicas[t]; outdated(p) && !unavailable(p) {
				if err := e.deletePod(k, p); err != nil {
					return err
				}
				budget--
			}
		}
		return finish()
	}
	toDelete := maxUnavailable - unavailablePods
	for t := len(replicas) - 1; t >= partition && toDelete > 0; t-- {
		if outdated(replicas[t]) {
			if err := e.deletePod(k, replicas[t]); err != nil {
				return err
			}
			toDelete--
		}
	}
	return finish()
}

// stsCountStatus is computeReplicaStatus over the pods as read at the start of the sync.
func stsCountStatus(st *appsv1.StatefulSetStatus, pods []*corev1.Pod, cur, upd string, available func(*corev1.Pod) bool) {
	st.Replicas, st.ReadyReplicas, st.AvailableReplicas, st.CurrentReplicas, st.UpdatedReplicas = 0, 0, 0, 0, 0
	for _, p := range pods {
		if p == nil {
			continue
		}
		created := p.Status.Phase != ""
		if created {
			st.Replicas++
		}
		if podRunningAndReady(p) {
			st.ReadyReplicas++
			if available(p) {
				st.AvailableReplicas++
			}
		}
		if created && p.DeletionTimestamp == nil {
			switch rev := p.Labels[appsv1.ControllerRevisionHashLabelKey]; {
			case rev == cur && rev == upd:
				st.CurrentReplicas++
				st.UpdatedReplicas++
			case rev == cur:
				st.CurrentReplicas++
			case rev == upd:
				st.UpdatedReplicas++
			}
		}
	}
}

func (e *Engine) deletePod(k key, p *corev1.Pod) error {
	_, _, err := e.reg.Delete(k.c.Store, e.pods, p.Namespace, p.Name, registry.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &p.UID}})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

func (e *Engine) writeStatefulSetStatus(k key, set *appsv1.StatefulSet, st appsv1.StatefulSetStatus) error {
	if apiequality.Semantic.DeepEqual(st, set.Status) {
		return nil
	}
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.statefulsets, set.Namespace, set.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		s := cur.(*appsv1.StatefulSet)
		if s.UID != set.UID {
			return s, nil
		}
		st.Conditions = s.Status.Conditions
		s.Status = st
		return s, nil
	})
	return err
}

// createStatefulPod creates the pod of an ordinal from a revision, after its claims.
func (e *Engine) createStatefulPod(k key, set *appsv1.StatefulSet, rev stsRevision, ord int) error {
	name := fmt.Sprintf("%s-%d", set.Name, ord)
	if err := e.createStatefulClaims(k, set, ord); err != nil {
		return err
	}
	t := rev.template
	l := copyStrMap(t.Labels)
	if l == nil {
		l = map[string]string{}
	}
	l[appsv1.ControllerRevisionHashLabelKey] = rev.name
	l[stsPodNameLabel] = name
	l[stsPodIndexLabel] = strconv.Itoa(ord)
	spec := *t.Spec.DeepCopy()
	spec.Hostname = name
	spec.Subdomain = set.Spec.ServiceName
	// updateStorage: one volume per claim template, replacing local volumes of that name.
	claims := map[string]bool{}
	var vols []corev1.Volume
	for _, ct := range set.Spec.VolumeClaimTemplates {
		claims[ct.Name] = true
		vols = append(vols, corev1.Volume{Name: ct.Name, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: stsClaimName(set, ct.Name, ord)}}})
	}
	for _, v := range spec.Volumes {
		if !claims[v.Name] {
			vols = append(vols, v)
		}
	}
	spec.Volumes = vols
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, GenerateName: set.Name + "-", Namespace: set.Namespace,
			Labels: l, Annotations: copyStrMap(t.Annotations), Finalizers: t.Finalizers,
			OwnerReferences: []metav1.OwnerReference{controllerRef(set, stsGVK)},
		},
		Spec: spec,
	}
	_, err := e.reg.Create(k.c.Store, e.pods, pod, registry.WriteOptions{FieldManager: "kube-controller-manager"})
	if apierrors.IsForbidden(err) || apierrors.IsAlreadyExists(err) { // namespace terminating, or created meanwhile
		return nil
	}
	return err
}

func stsClaimName(set *appsv1.StatefulSet, template string, ord int) string {
	return fmt.Sprintf("%s-%s-%d", template, set.Name, ord)
}

// createStatefulClaims creates missing PVCs of an ordinal (getPersistentVolumeClaims).
func (e *Engine) createStatefulClaims(k key, set *appsv1.StatefulSet, ord int) error {
	policy := set.Spec.PersistentVolumeClaimRetentionPolicy
	for _, ct := range set.Spec.VolumeClaimTemplates {
		name := stsClaimName(set, ct.Name, ord)
		if _, err := k.c.Store.Get(e.pvcs.ID, set.Namespace, name); err == nil {
			continue
		}
		claim := &corev1.PersistentVolumeClaim{ObjectMeta: *ct.ObjectMeta.DeepCopy(), Spec: *ct.Spec.DeepCopy()}
		claim.Name, claim.Namespace = name, set.Namespace
		claim.ResourceVersion, claim.UID = "", ""
		if claim.Labels == nil {
			claim.Labels = map[string]string{}
		}
		if set.Spec.Selector != nil {
			for lk, lv := range set.Spec.Selector.MatchLabels {
				claim.Labels[lk] = lv
			}
		}
		if policy != nil && policy.WhenDeleted == appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
			claim.OwnerReferences = []metav1.OwnerReference{controllerRef(set, stsGVK)}
		}
		if _, err := e.reg.Create(k.c.Store, e.pvcs, claim, registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil &&
			!apierrors.IsAlreadyExists(err) && !apierrors.IsForbidden(err) {
			return err
		}
	}
	return nil
}

// stsReleaseClaims applies whenScaled: Delete to a condemned pod's claims: they are owned by
// the pod, so garbage collection removes them with it.
func (e *Engine) stsReleaseClaims(k key, set *appsv1.StatefulSet, p *corev1.Pod) error {
	policy := set.Spec.PersistentVolumeClaimRetentionPolicy
	if policy == nil || policy.WhenScaled != appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
		return nil
	}
	ord := stsOrdinal(set.Name, p.Name)
	for _, ct := range set.Spec.VolumeClaimTemplates {
		_, err := e.reg.GuaranteedUpdate(k.c.Store, e.pvcs, set.Namespace, stsClaimName(set, ct.Name, ord), registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
			c := cur.(*corev1.PersistentVolumeClaim)
			c.OwnerReferences = []metav1.OwnerReference{controllerRef(p, metav1.GroupVersionKind{Version: "v1", Kind: "Pod"})}
			return c, nil
		})
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// stsRevisions maintains the ControllerRevisions (getStatefulSetRevisions, truncateHistory)
// and returns the current and the update revision.
func (e *Engine) stsRevisions(k key, set *appsv1.StatefulSet, pods []*corev1.Pod) (cur, upd stsRevision, err error) {
	cs := k.c.Store
	ds := &appsv1.DaemonSet{Spec: appsv1.DaemonSetSpec{Template: set.Spec.Template}}
	data, err := dsRevisionData(ds) // the same getPatch format
	if err != nil {
		return cur, upd, err
	}
	collision := int32(0)
	if set.Status.CollisionCount != nil {
		collision = *set.Status.CollisionCount
	}
	hash := hashControllerRevision(data, collision)
	objs, err := e.owned(k.c, e.revisions, set.UID)
	if err != nil {
		return cur, upd, err
	}
	var revs []*appsv1.ControllerRevision
	var maxRev int64
	var updRev *appsv1.ControllerRevision
	for _, o := range objs {
		r := o.(*appsv1.ControllerRevision)
		revs = append(revs, r)
		maxRev = max(maxRev, r.Revision)
		if r.Name == set.Name+"-"+hash {
			updRev = r
		}
	}
	switch {
	case updRev == nil:
		l := copyStrMap(set.Spec.Template.Labels)
		if l == nil {
			l = map[string]string{}
		}
		l[revisionHashKey] = hash
		cr := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: set.Name + "-" + hash, Namespace: set.Namespace, Labels: l, Annotations: copyStrMap(set.Annotations),
				OwnerReferences: []metav1.OwnerReference{controllerRef(set, stsGVK)}},
			Data: runtime.RawExtension{Raw: data}, Revision: maxRev + 1,
		}
		created, err := e.reg.Create(cs, e.revisions, cr, registry.WriteOptions{FieldManager: "kube-controller-manager"})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return cur, upd, err
		}
		if err == nil {
			o, err := registry.DecodeStored(e.revisions, created)
			if err != nil {
				return cur, upd, err
			}
			updRev = o.(*appsv1.ControllerRevision)
			revs = append(revs, updRev)
		} else {
			updRev = cr
		}
	case updRev.Revision < maxRev:
		if _, err := e.reg.GuaranteedUpdate(cs, e.revisions, updRev.Namespace, updRev.Name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(o runtime.Object) (runtime.Object, error) {
			r := o.(*appsv1.ControllerRevision)
			r.Revision = maxRev + 1
			return r, nil
		}); err != nil && !apierrors.IsNotFound(err) {
			return cur, upd, err
		}
	}
	upd = stsRevision{name: updRev.Name, template: set.Spec.Template}
	cur = upd
	for _, r := range revs {
		if r.Name == set.Status.CurrentRevision && r.Name != upd.name {
			t, err := revisionTemplate(r)
			if err != nil {
				return cur, upd, err
			}
			cur = stsRevision{name: r.Name, template: t}
		}
	}
	return cur, upd, e.stsTruncateHistory(k, set, revs, pods, cur.name, upd.name)
}

// revisionTemplate decodes the pod template stored in a ControllerRevision.
func revisionTemplate(r *appsv1.ControllerRevision) (corev1.PodTemplateSpec, error) {
	var patch struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	err := json.Unmarshal(r.Data.Raw, &patch)
	return patch.Spec.Template, err
}

// stsTruncateHistory deletes the oldest revisions beyond revisionHistoryLimit that are neither
// current, update nor used by a pod.
func (e *Engine) stsTruncateHistory(k key, set *appsv1.StatefulSet, revs []*appsv1.ControllerRevision, pods []*corev1.Pod, cur, upd string) error {
	live := map[string]bool{cur: true, upd: true}
	for _, p := range pods {
		live[p.Labels[appsv1.ControllerRevisionHashLabelKey]] = true
	}
	var hist []*appsv1.ControllerRevision
	for _, r := range revs {
		if !live[r.Name] {
			hist = append(hist, r)
		}
	}
	limit := 10
	if set.Spec.RevisionHistoryLimit != nil {
		limit = int(*set.Spec.RevisionHistoryLimit)
	}
	if len(hist) <= limit {
		return nil
	}
	sort.Slice(hist, func(i, j int) bool { return hist[i].Revision < hist[j].Revision })
	for _, r := range hist[:len(hist)-limit] {
		if _, _, err := e.reg.Delete(k.c.Store, e.revisions, r.Namespace, r.Name, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
