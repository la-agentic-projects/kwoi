package simulation

import (
	"encoding/json"
	"fmt"
	"hash"
	"hash/fnv"
	"slices"
	"sort"
	"time"

	"github.com/davecgh/go-spew/spew"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/rand"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// DaemonSet simulation (task 26), following kube-controller-manager v1.37's daemon controller
// (pkg/controller/daemon) and compared with kind: one pod per eligible node pinned with a
// metadata.name node-affinity term, ControllerRevisions named by the same hash as the real
// controller, RollingUpdate (maxUnavailable, maxSurge) and OnDelete.

const podTemplateGenerationKey = "pod-template-generation"

var dsGVK = metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "DaemonSet"}

// computeHash is kube-controller-manager's controller.ComputeHash: FNV-32a over the spew dump
// of the template (hashutil.DeepHashObject) and the collision count.
func computeHash(t *corev1.PodTemplateSpec, collision *int32) string {
	h := fnv.New32a()
	deepHashObject(h, *t)
	if collision != nil {
		b := make([]byte, 8)
		v := uint32(*collision)
		b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
		_, _ = h.Write(b)
	}
	return rand.SafeEncodeString(fmt.Sprint(h.Sum32()))
}

var hashPrinter = spew.ConfigState{Indent: " ", SortKeys: true, DisableMethods: true, SpewKeys: true}

func deepHashObject(h hash.Hash, obj any) {
	h.Reset()
	hashPrinter.Fprintf(h, "%#v", obj)
}

// daemonPodTolerations adds the tolerations every daemon pod gets (AddOrUpdateDaemonPodTolerations).
func daemonPodTolerations(spec *corev1.PodSpec) []corev1.Toleration {
	tols := slices.Clone(spec.Tolerations)
	add := func(key string, effect corev1.TaintEffect) {
		t := corev1.Toleration{Key: key, Operator: corev1.TolerationOpExists, Effect: effect}
		for i := range tols {
			if tols[i].MatchToleration(&t) {
				tols[i] = t
				return
			}
		}
		tols = append(tols, t)
	}
	add(corev1.TaintNodeNotReady, corev1.TaintEffectNoExecute)
	add(corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute)
	add(corev1.TaintNodeDiskPressure, corev1.TaintEffectNoSchedule)
	add(corev1.TaintNodeMemoryPressure, corev1.TaintEffectNoSchedule)
	add(corev1.TaintNodePIDPressure, corev1.TaintEffectNoSchedule)
	add(corev1.TaintNodeUnschedulable, corev1.TaintEffectNoSchedule)
	if spec.HostNetwork {
		add(corev1.TaintNodeNetworkUnavailable, corev1.TaintEffectNoSchedule)
	}
	return tols
}

// nodeShouldRunDaemonPod returns whether a daemon pod should run on the node and whether an
// existing one may continue (it tolerates the node's NoExecute taints).
func nodeShouldRunDaemonPod(n *corev1.Node, ds *appsv1.DaemonSet, tols []corev1.Toleration) (shouldRun, shouldContinue bool) {
	spec := &ds.Spec.Template.Spec
	if spec.NodeName != "" && spec.NodeName != n.Name {
		return false, false
	}
	probe := &corev1.Pod{Spec: corev1.PodSpec{NodeSelector: spec.NodeSelector, Affinity: spec.Affinity}}
	if len(spec.NodeSelector) > 0 {
		for k, v := range spec.NodeSelector {
			if n.Labels[k] != v {
				return false, false
			}
		}
	}
	if !nodeAffinityMatches(n, probe) {
		return false, false
	}
	fits, cont := true, true
	for i := range n.Spec.Taints {
		t := &n.Spec.Taints[i]
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		if !toleratesTaint(tols, t) {
			fits = false
			if t.Effect == corev1.TaintEffectNoExecute {
				cont = false
			}
		}
	}
	return fits, cont
}

// daemonPodNode returns the node a daemon pod belongs to: spec.nodeName or its affinity target.
func daemonPodNode(p *corev1.Pod) string {
	if p.Spec.NodeName != "" {
		return p.Spec.NodeName
	}
	a := p.Spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return ""
	}
	for _, t := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, f := range t.MatchFields {
			if f.Key == "metadata.name" && f.Operator == corev1.NodeSelectorOpIn && len(f.Values) == 1 {
				return f.Values[0]
			}
		}
	}
	return ""
}

// replaceNodeNameAffinity pins a pod to a node (ReplaceDaemonSetPodNodeNameNodeAffinity).
func replaceNodeNameAffinity(a *corev1.Affinity, node string) *corev1.Affinity {
	field := corev1.NodeSelectorRequirement{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node}}
	if a == nil {
		a = &corev1.Affinity{}
	}
	if a.NodeAffinity == nil {
		a.NodeAffinity = &corev1.NodeAffinity{}
	}
	req := a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if req == nil || len(req.NodeSelectorTerms) == 0 {
		a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution = &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{field}}}}
		return a
	}
	for i := range req.NodeSelectorTerms {
		t := &req.NodeSelectorTerms[i]
		t.MatchFields = slices.DeleteFunc(t.MatchFields, func(r corev1.NodeSelectorRequirement) bool { return r.Key == "metadata.name" })
		t.MatchFields = append(t.MatchFields, field)
	}
	return a
}

// podByCreation orders daemon pods: scheduled first, then oldest, then by name.
func podByCreation(a, b *corev1.Pod) int {
	if (a.Spec.NodeName != "") != (b.Spec.NodeName != "") {
		if a.Spec.NodeName != "" {
			return -1
		}
		return 1
	}
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		if a.CreationTimestamp.Before(&b.CreationTimestamp) {
			return -1
		}
		return 1
	}
	if a.Name < b.Name {
		return -1
	}
	if a.Name > b.Name {
		return 1
	}
	return 0
}

func podUpdated(p *corev1.Pod, hash, generation string) bool {
	return (generation != "" && p.Labels[podTemplateGenerationKey] == generation) || p.Labels[appsv1.ControllerRevisionHashLabelKey] == hash
}

// syncDaemonSet reconciles revisions, pods per node, the rolling update and the status.
func (e *Engine) syncDaemonSet(k key) error {
	if k.name == "" {
		return e.enqueueDaemonSets(k.c) // marker queued by a node event
	}
	cs := k.c.Store
	o, err := cs.Get(e.daemonsets.ID, k.ns, k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.daemonsets, o)
	if err != nil {
		return err
	}
	ds := obj.(*appsv1.DaemonSet)
	if ds.DeletionTimestamp != nil {
		return nil
	}
	hash, err := e.dsHistory(k, ds)
	if err != nil {
		return err
	}
	generation := ds.Annotations[registry.DaemonSetTemplateGenerationKey]
	nodes, err := e.listNodes(k)
	if err != nil {
		return err
	}
	podObjs, err := e.owned(k.c, e.pods, ds.UID)
	if err != nil {
		return err
	}
	byNode := map[string][]*corev1.Pod{}
	for _, po := range podObjs {
		p := po.(*corev1.Pod)
		if n := daemonPodNode(p); n != "" {
			byNode[n] = append(byNode[n], p)
		}
	}
	tols := daemonPodTolerations(&ds.Spec.Template.Spec)
	surge := ds.Spec.UpdateStrategy.Type == appsv1.RollingUpdateDaemonSetStrategyType &&
		ds.Spec.UpdateStrategy.RollingUpdate != nil && ds.Spec.UpdateStrategy.RollingUpdate.MaxSurge != nil &&
		intOrPercentPositive(ds.Spec.UpdateStrategy.RollingUpdate.MaxSurge)
	now := time.Now()
	var recheck time.Duration
	available := func(p *corev1.Pod) bool {
		ok, left := podAvailable(p, ds.Spec.MinReadySeconds, now)
		if !ok && left > 0 && (recheck == 0 || left < recheck) {
			recheck = left
		}
		return ok
	}

	// manage: create missing daemon pods, delete failed, excess and misscheduled ones.
	var create []string
	var del []*corev1.Pod
	should := map[string]bool{}
	for _, n := range nodes {
		shouldRun, shouldContinue := nodeShouldRunDaemonPod(n, ds, tols)
		should[n.Name] = shouldRun
		pods, exists := byNode[n.Name]
		switch {
		case shouldRun && !exists:
			create = append(create, n.Name)
		case shouldContinue:
			var running []*corev1.Pod
			for _, p := range pods {
				switch {
				case p.DeletionTimestamp != nil:
				case p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded:
					del = append(del, p)
				default:
					running = append(running, p)
				}
			}
			slices.SortFunc(running, podByCreation)
			if !surge {
				if len(running) > 1 {
					del = append(del, running[1:]...)
				}
				break
			}
			if len(running) == 0 && shouldRun {
				create = append(create, n.Name)
				break
			}
			var oldestNew, oldestOld *corev1.Pod
			for _, p := range running {
				if p.Labels[appsv1.ControllerRevisionHashLabelKey] == hash {
					if oldestNew == nil {
						oldestNew = p
						continue
					}
				} else if oldestOld == nil {
					oldestOld = p
					continue
				}
				del = append(del, p)
			}
			if oldestNew != nil && oldestOld != nil && (!podReady(oldestOld) || available(oldestNew)) {
				del = append(del, oldestOld)
			}
		case exists:
			for _, p := range pods {
				if p.DeletionTimestamp == nil {
					del = append(del, p)
				}
			}
		}
	}
	// rolling update of out-of-date pods
	if ds.Spec.UpdateStrategy.Type == appsv1.RollingUpdateDaemonSetStrategyType {
		c, d := e.dsRollingUpdate(ds, nodes, byNode, should, hash, generation, available)
		create = append(create, c...)
		del = append(del, d...)
	}
	for _, p := range uniquePods(del) {
		if _, _, err := e.reg.Delete(cs, e.pods, p.Namespace, p.Name, registry.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &p.UID}}); err != nil &&
			!apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return err
		}
	}
	slices.Sort(create)
	for _, n := range slices.Compact(create) {
		if err := e.createDaemonPod(k, ds, n, hash, generation); err != nil {
			return err
		}
	}

	// status, from the pods as they were at the start of this sync (like the controller,
	// which reads its informer cache); the pod events of the changes requeue the DaemonSet.
	st := appsv1.DaemonSetStatus{ObservedGeneration: ds.Generation, CollisionCount: ds.Status.CollisionCount, Conditions: ds.Status.Conditions}
	for _, n := range nodes {
		pods := byNode[n.Name]
		if !should[n.Name] {
			if len(pods) > 0 {
				st.NumberMisscheduled++
			}
			continue
		}
		st.DesiredNumberScheduled++
		if len(pods) == 0 {
			continue
		}
		st.CurrentNumberScheduled++
		pods = slices.Clone(pods)
		slices.SortFunc(pods, podByCreation)
		p := pods[0]
		if podReady(p) {
			st.NumberReady++
			if available(p) {
				st.NumberAvailable++
			}
		}
		if podUpdated(p, hash, generation) {
			st.UpdatedNumberScheduled++
		}
	}
	st.NumberUnavailable = st.DesiredNumberScheduled - st.NumberAvailable
	if recheck > 0 {
		e.addAfter(k, recheck)
	}
	if apiequality.Semantic.DeepEqual(st, ds.Status) {
		return nil
	}
	_, err = e.reg.GuaranteedUpdate(cs, e.daemonsets, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		d := cur.(*appsv1.DaemonSet)
		if d.UID != ds.UID {
			return d, nil
		}
		st.Conditions = d.Status.Conditions
		d.Status = st
		return d, nil
	})
	return err
}

func intOrPercentPositive(v *intstr.IntOrString) bool {
	if v.Type == intstr.Int {
		return v.IntVal > 0
	}
	n, err := intstr.GetScaledValueFromIntOrPercent(v, 100, true)
	return err == nil && n > 0
}

func uniquePods(ps []*corev1.Pod) []*corev1.Pod {
	seen := map[string]bool{}
	out := ps[:0:0]
	for _, p := range ps {
		if !seen[p.Name] {
			seen[p.Name] = true
			out = append(out, p)
		}
	}
	return out
}

// dsRollingUpdate is the daemon controller's rollingUpdate: it returns nodes that get a new
// pod (surge) and out-of-date pods to delete.
func (e *Engine) dsRollingUpdate(ds *appsv1.DaemonSet, nodes []*corev1.Node, byNode map[string][]*corev1.Pod, should map[string]bool,
	hash, generation string, available func(*corev1.Pod) bool) (create []string, del []*corev1.Pod) {
	desired := 0
	names := map[string]bool{}
	for _, n := range nodes {
		if should[n.Name] {
			desired++
			names[n.Name] = true
		}
	}
	for n := range byNode {
		names[n] = true
	}
	ordered := make([]string, 0, len(names))
	for n := range names {
		ordered = append(ordered, n)
	}
	sort.Strings(ordered) // deterministic choice of the nodes to update first
	maxUnavailable, maxSurge := 1, 0
	if ru := ds.Spec.UpdateStrategy.RollingUpdate; ru != nil {
		if ru.MaxUnavailable != nil {
			maxUnavailable, _ = intstr.GetScaledValueFromIntOrPercent(ru.MaxUnavailable, desired, true)
		}
		if ru.MaxSurge != nil {
			maxSurge, _ = intstr.GetScaledValueFromIntOrPercent(ru.MaxSurge, desired, true)
		} else {
			maxSurge = 0
		}
	}
	if desired > 0 && maxUnavailable == 0 && maxSurge == 0 {
		maxUnavailable = 1
	}
	find := func(pods []*corev1.Pod) (newPod, oldPod *corev1.Pod, ok bool) {
		for _, p := range pods {
			if p.DeletionTimestamp != nil {
				continue
			}
			if podUpdated(p, hash, generation) {
				if newPod != nil {
					return nil, nil, false
				}
				newPod = p
			} else {
				if oldPod != nil {
					return nil, nil, false
				}
				oldPod = p
			}
		}
		return newPod, oldPod, true
	}
	if maxSurge == 0 {
		numUnavailable := 0
		var allowed, candidates []*corev1.Pod
		for _, n := range ordered {
			newPod, oldPod, ok := find(byNode[n])
			switch {
			case !ok:
				numUnavailable++
			case oldPod == nil && newPod == nil, oldPod != nil && newPod != nil:
				numUnavailable++
			case newPod != nil:
				if !available(newPod) {
					numUnavailable++
				}
			case !available(oldPod):
				allowed = append(allowed, oldPod)
				numUnavailable++
			case numUnavailable >= maxUnavailable:
			default:
				candidates = append(candidates, oldPod)
			}
		}
		remaining := max(0, min(maxUnavailable-numUnavailable, len(candidates)))
		return nil, append(allowed, candidates[:remaining]...)
	}
	numSurge, numAvailable := 0, 0
	var shouldNotRun []*corev1.Pod
	var candidates []string
	for _, n := range ordered {
		newPod, oldPod, ok := find(byNode[n])
		if !ok {
			numSurge++
			continue
		}
		if oldPod != nil && available(oldPod) || oldPod == nil && newPod != nil && available(newPod) {
			numAvailable++
		}
		switch {
		case oldPod == nil:
		case newPod == nil:
			switch {
			case !should[n] && !available(oldPod):
				del = append(del, oldPod)
			case !available(oldPod):
				create = append(create, n)
			case !should[n]:
				shouldNotRun = append(shouldNotRun, oldPod)
			case numSurge >= maxSurge:
			default:
				candidates = append(candidates, n)
			}
		default:
			if !available(newPod) {
				numSurge++
				continue
			}
			del = append(del, oldPod)
		}
	}
	if deletable := min(numAvailable-desired, len(shouldNotRun)); deletable > 0 {
		del = append(del, shouldNotRun[:deletable]...)
	}
	remaining := max(0, min(maxSurge-numSurge, len(candidates)))
	return append(create, candidates[:remaining]...), del
}

func (e *Engine) listNodes(k key) ([]*corev1.Node, error) {
	lr, err := k.c.Store.List(e.nodes.ID, memory.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]*corev1.Node, 0, len(lr.Items))
	for _, o := range lr.Items {
		obj, err := registry.DecodeStored(e.nodes, o)
		if err != nil {
			continue
		}
		out = append(out, obj.(*corev1.Node))
	}
	return out, nil
}

func (e *Engine) createDaemonPod(k key, ds *appsv1.DaemonSet, node, hash, generation string) error {
	t := ds.Spec.Template
	l := copyStrMap(t.Labels)
	if l == nil {
		l = map[string]string{}
	}
	l[appsv1.ControllerRevisionHashLabelKey] = hash
	if generation != "" {
		l[podTemplateGenerationKey] = generation
	}
	spec := *t.Spec.DeepCopy()
	spec.Affinity = replaceNodeNameAffinity(spec.Affinity, node)
	spec.Tolerations = daemonPodTolerations(&spec)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: ds.Name + "-", Namespace: ds.Namespace,
			Labels: l, Annotations: copyStrMap(t.Annotations), Finalizers: t.Finalizers,
			OwnerReferences: []metav1.OwnerReference{controllerRef(ds, dsGVK)},
		},
		Spec: spec,
	}
	_, err := e.reg.Create(k.c.Store, e.pods, pod, registry.WriteOptions{FieldManager: "kube-controller-manager"})
	if apierrors.IsForbidden(err) { // namespace terminating
		return nil
	}
	return err
}

// dsHistory maintains the DaemonSet's ControllerRevisions (constructHistory, cleanupHistory)
// and returns the current revision hash.
func (e *Engine) dsHistory(k key, ds *appsv1.DaemonSet) (string, error) {
	cs := k.c.Store
	hash := computeHash(&ds.Spec.Template, ds.Status.CollisionCount)
	objs, err := e.owned(k.c, e.revisions, ds.UID)
	if err != nil {
		return "", err
	}
	var cur *appsv1.ControllerRevision
	var maxRev int64
	revs := make([]*appsv1.ControllerRevision, 0, len(objs))
	for _, o := range objs {
		r := o.(*appsv1.ControllerRevision)
		revs = append(revs, r)
		maxRev = max(maxRev, r.Revision)
		if r.Name == ds.Name+"-"+hash {
			cur = r
		}
	}
	switch {
	case cur == nil:
		data, err := dsRevisionData(ds)
		if err != nil {
			return "", err
		}
		l := copyStrMap(ds.Spec.Template.Labels)
		if l == nil {
			l = map[string]string{}
		}
		l[appsv1.ControllerRevisionHashLabelKey] = hash
		cr := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{Name: ds.Name + "-" + hash, Namespace: ds.Namespace, Labels: l, Annotations: copyStrMap(ds.Annotations),
				OwnerReferences: []metav1.OwnerReference{controllerRef(ds, dsGVK)}},
			Data:     runtime.RawExtension{Raw: data},
			Revision: maxRev + 1,
		}
		created, err := e.reg.Create(cs, e.revisions, cr, registry.WriteOptions{FieldManager: "kube-controller-manager"})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return "", err
		}
		if err == nil {
			obj, err := registry.DecodeStored(e.revisions, created)
			if err != nil {
				return "", err
			}
			revs = append(revs, obj.(*appsv1.ControllerRevision))
		}
	case cur.Revision < maxRev:
		// Rollback to an earlier template: the revision becomes the newest.
		if _, err := e.reg.GuaranteedUpdate(cs, e.revisions, cur.Namespace, cur.Name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(o runtime.Object) (runtime.Object, error) {
			r := o.(*appsv1.ControllerRevision)
			r.Revision = maxRev + 1
			return r, nil
		}); err != nil && !apierrors.IsNotFound(err) {
			return "", err
		}
	}
	return hash, e.dsCleanupHistory(k, ds, revs, hash)
}

// dsRevisionData is the controller's getPatch: the template as a strategic-merge replace patch.
func dsRevisionData(ds *appsv1.DaemonSet) ([]byte, error) {
	b, err := json.Marshal(ds.Spec.Template)
	if err != nil {
		return nil, err
	}
	var tmpl map[string]any
	if err := json.Unmarshal(b, &tmpl); err != nil {
		return nil, err
	}
	tmpl["$patch"] = "replace"
	return json.Marshal(map[string]any{"spec": map[string]any{"template": tmpl}})
}

// dsCleanupHistory deletes the oldest revisions beyond revisionHistoryLimit that no pod uses.
func (e *Engine) dsCleanupHistory(k key, ds *appsv1.DaemonSet, revs []*appsv1.ControllerRevision, hash string) error {
	limit := 10
	if ds.Spec.RevisionHistoryLimit != nil {
		limit = int(*ds.Spec.RevisionHistoryLimit)
	}
	if len(revs)-1 <= limit {
		return nil
	}
	podObjs, err := e.owned(k.c, e.pods, ds.UID)
	if err != nil {
		return err
	}
	live := map[string]bool{hash: true}
	for _, po := range podObjs {
		live[po.(*corev1.Pod).Labels[appsv1.ControllerRevisionHashLabelKey]] = true
	}
	var old []*appsv1.ControllerRevision
	for _, r := range revs {
		if r.Name != ds.Name+"-"+hash {
			old = append(old, r)
		}
	}
	sort.Slice(old, func(i, j int) bool { return old[i].Revision < old[j].Revision })
	toKill := len(old) - limit
	for _, r := range old {
		if toKill <= 0 {
			break
		}
		if live[r.Labels[appsv1.ControllerRevisionHashLabelKey]] {
			continue
		}
		if _, _, err := e.reg.Delete(k.c.Store, e.revisions, r.Namespace, r.Name, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		toKill--
	}
	return nil
}

// enqueueDaemonSets queues every DaemonSet of a cluster (after a node change).
func (e *Engine) enqueueDaemonSets(c *cluster.Cluster) error {
	lr, err := c.Store.List(e.daemonsets.ID, memory.ListOptions{})
	if err != nil {
		return err
	}
	for _, o := range lr.Items {
		e.add(key{c: c, kind: ctrlDaemonSet, ns: o.Namespace, name: o.Name})
	}
	return nil
}
