package simulation

import (
	"bytes"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Node failures (task 17). A node listed in the cluster's WorkloadFaults.NotReadyNodes has a
// stopped kubelet. The simulated node lifecycle controller then does what
// kube-controller-manager does once node-monitor-grace-period has passed (here: at once):
//
//   - node conditions Ready/MemoryPressure/DiskPressure/PIDPressure -> Unknown
//     (NodeStatusUnknown, "Kubelet stopped posting node status."), heartbeat unchanged;
//   - taint node.kubernetes.io/unreachable:NoSchedule;
//   - pods on the node: Ready=False (ContainersReady and container statuses unchanged);
//   - taint unreachable:NoExecute and taint-based eviction after the pods' tolerationSeconds,
//     but only while the cluster (one zone) is not disrupted: with all nodes unreachable
//     (full disruption) or >= 55% of at most 50 nodes (partial disruption, small cluster)
//     evictions stop, as kube-controller-manager does;
//   - evicted pods get DisruptionTarget (DeletionByTaintManager) and are deleted gracefully;
//     without a kubelet they stay Terminating until the node is back.
//
// Recovery restores the kubelet conditions, removes the taints and lets the simulated kubelet
// continue (pods become Ready again, Terminating pods finish).

const (
	unhealthyZoneThreshold    = 0.55
	largeClusterSizeThreshold = 50
	nodeStatusUnknownMessage  = "Kubelet stopped posting node status."
)

// evictionsStopped reports whether the node lifecycle controller suspends taint-based
// eviction for a cluster with n nodes of which down are unreachable.
func evictionsStopped(n, down int) bool {
	if down <= 0 || n <= 0 {
		return false
	}
	if down >= n {
		return true // full disruption
	}
	// Partial disruption: more than 2 unhealthy nodes and >= 55%; small clusters stop evictions.
	return down > 2 && float64(down)/float64(n) >= unhealthyZoneThreshold && n <= largeClusterSizeThreshold
}

func hasTaint(n *corev1.Node, key string, effect corev1.TaintEffect) *corev1.Taint {
	for i := range n.Spec.Taints {
		if n.Spec.Taints[i].Key == key && n.Spec.Taints[i].Effect == effect {
			return &n.Spec.Taints[i]
		}
	}
	return nil
}

func removeTaint(n *corev1.Node, key string, effect corev1.TaintEffect) {
	out := n.Spec.Taints[:0]
	for _, t := range n.Spec.Taints {
		if t.Key != key || t.Effect != effect {
			out = append(out, t)
		}
	}
	n.Spec.Taints = out
	if len(n.Spec.Taints) == 0 {
		n.Spec.Taints = nil
	}
}

// applyNodeHealth brings the node object in line with its kubelet state; it reports whether
// anything changed. Only nodes with initialized status are touched.
func applyNodeHealth(n *corev1.Node, unreachable, evict bool, now metav1.Time) bool {
	if len(n.Status.Conditions) == 0 {
		return false
	}
	changed := false
	if unreachable {
		for i := range n.Status.Conditions {
			c := &n.Status.Conditions[i]
			switch c.Type {
			case corev1.NodeReady, corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure:
				if c.Status != corev1.ConditionUnknown {
					c.Status, c.Reason, c.Message, c.LastTransitionTime = corev1.ConditionUnknown, "NodeStatusUnknown", nodeStatusUnknownMessage, now
					changed = true
				}
			}
		}
		if hasTaint(n, corev1.TaintNodeUnreachable, corev1.TaintEffectNoSchedule) == nil {
			n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoSchedule, TimeAdded: &now})
			changed = true
		}
		hasNoExec := hasTaint(n, corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute) != nil
		switch {
		case evict && !hasNoExec:
			n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute, TimeAdded: &now})
			changed = true
		case !evict && hasNoExec:
			removeTaint(n, corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute)
			changed = true
		}
		return changed
	}
	for i := range n.Status.Conditions {
		c := &n.Status.Conditions[i]
		if c.Status != corev1.ConditionUnknown || c.Reason != "NodeStatusUnknown" {
			continue
		}
		healthy := kubeletConditions(now)
		for _, h := range healthy {
			if h.Type == c.Type {
				*c = h
				changed = true
			}
		}
	}
	for _, eff := range []corev1.TaintEffect{corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute} {
		if hasTaint(n, corev1.TaintNodeUnreachable, eff) != nil {
			removeTaint(n, corev1.TaintNodeUnreachable, eff)
			changed = true
		}
	}
	return changed
}

// kubeletConditions are the conditions a healthy simulated kubelet posts.
func kubeletConditions(now metav1.Time) []corev1.NodeCondition {
	return []corev1.NodeCondition{
		{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientMemory", Message: "kubelet has sufficient memory available", LastHeartbeatTime: now, LastTransitionTime: now},
		{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasNoDiskPressure", Message: "kubelet has no disk pressure", LastHeartbeatTime: now, LastTransitionTime: now},
		{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientPID", Message: "kubelet has sufficient PID available", LastHeartbeatTime: now, LastTransitionTime: now},
		{Type: corev1.NodeReady, Status: corev1.ConditionTrue, Reason: "KubeletReady", Message: "kubelet is posting ready status (simulated by kwoi)", LastHeartbeatTime: now, LastTransitionTime: now},
	}
}

// clusterEvicts reports whether taint-based eviction runs in the cluster right now.
func clusterEvicts(c *cluster.Cluster) bool {
	w := c.Workload()
	if w == nil {
		return true
	}
	n := c.Config().Nodes
	return !evictionsStopped(n, min(w.NotReadyNodes, n))
}

// reconcileManagedNodes updates every managed node whose object does not match its kubelet
// state and queues the node lifecycle work for it. Called by the node pool controller; with
// no workload faults it only decodes nodes that still carry an unreachable taint.
func (e *Engine) reconcileManagedNodes(k key, items []*storage.Object, want int) error {
	w := k.c.Workload()
	evict := clusterEvicts(k.c)
	for _, o := range items {
		idx, ok := cluster.NodeIndex(e.cfg.NodeNamePrefix, o.Name)
		if !ok || idx >= want {
			continue
		}
		if (w == nil || w.NotReadyNodes == 0) && !bytes.Contains(o.Bytes(), unreachableTaintKey) {
			continue
		}
		obj, err := registry.DecodeStored(e.nodes, o)
		if err != nil {
			return err
		}
		n := obj.(*corev1.Node)
		if !applyNodeHealth(n, k.c.NodeUnreachable(e.cfg.NodeNamePrefix, o.Name), evict, metav1.NewTime(time.Now().Truncate(time.Second))) {
			continue
		}
		if err := e.updateNodeHealth(k, o.Name, evict); err != nil {
			return err
		}
		e.add(key{c: k.c, kind: ctrlNodeLifecycle, name: o.Name})
	}
	return nil
}

var unreachableTaintKey = []byte(corev1.TaintNodeUnreachable)

func (e *Engine) updateNodeHealth(k key, name string, evict bool) error {
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.nodes, "", name, registry.WriteOptions{FieldManager: "kube-controller-manager", AllFields: true}, func(cur runtime.Object) (runtime.Object, error) {
		n := cur.(*corev1.Node)
		applyNodeHealth(n, k.c.NodeUnreachable(e.cfg.NodeNamePrefix, name), evict, metav1.NewTime(time.Now().Truncate(time.Second)))
		return n, nil
	})
	return err
}

// syncNodeLifecycle handles the pods of one node after its kubelet stopped or came back.
func (e *Engine) syncNodeLifecycle(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.nodes.ID, "", k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.nodes, o)
	if err != nil {
		return err
	}
	node := obj.(*corev1.Node)
	unreachable := k.c.NodeUnreachable(e.cfg.NodeNamePrefix, k.name)
	noExec := hasTaint(node, corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute)
	lr, err := cs.List(e.pods.ID, memory.ListOptions{})
	if err != nil {
		return err
	}
	now := time.Now()
	var next time.Duration
	for _, po := range lr.Items {
		pobj, err := registry.DecodeStored(e.pods, po)
		if err != nil {
			continue
		}
		pod := pobj.(*corev1.Pod)
		if pod.Spec.NodeName != k.name {
			continue
		}
		pk := key{c: k.c, kind: ctrlPod, ns: pod.Namespace, name: pod.Name}
		if !unreachable {
			e.add(pk) // the kubelet resumes: readiness, pending terminations
			continue
		}
		if podReady(pod) {
			if err := e.markPodNotReady(pk, pod.UID); err != nil {
				return err
			}
		}
		if noExec == nil || pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		wait, ok := evictionDelay(pod, noExec, now)
		if !ok {
			continue // tolerated forever
		}
		if wait > 0 {
			if next == 0 || wait < next {
				next = wait
			}
			continue
		}
		if err := e.evictPod(pk, pod.UID); err != nil {
			return err
		}
	}
	if next > 0 {
		e.addAfter(k, next)
	}
	return nil
}

// evictionDelay returns how long until the taint manager evicts the pod; ok is false when the
// pod tolerates the taint without a time limit.
func evictionDelay(pod *corev1.Pod, taint *corev1.Taint, now time.Time) (time.Duration, bool) {
	var limit *int64
	tolerated := false
	for _, tol := range pod.Spec.Tolerations {
		if !tol.ToleratesTaint(klog.Background(), taint, false) {
			continue
		}
		tolerated = true
		if tol.TolerationSeconds == nil {
			continue
		}
		if limit == nil || *tol.TolerationSeconds < *limit {
			s := *tol.TolerationSeconds
			limit = &s
		}
	}
	switch {
	case !tolerated:
		return 0, true
	case limit == nil:
		return 0, false
	}
	added := now
	if taint.TimeAdded != nil {
		added = taint.TimeAdded.Time
	}
	return max(0, added.Add(time.Duration(max(0, *limit))*time.Second).Sub(now)), true
}

// markPodNotReady sets Ready=False as the node lifecycle controller does (MarkPodsNotReady).
func (e *Engine) markPodNotReady(k key, uid types.UID) error {
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.pods, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		p := cur.(*corev1.Pod)
		if p.UID != uid {
			return p, nil
		}
		for i := range p.Status.Conditions {
			c := &p.Status.Conditions[i]
			if c.Type == corev1.PodReady && c.Status != corev1.ConditionFalse {
				c.Status, c.LastTransitionTime = corev1.ConditionFalse, now
			}
		}
		return p, nil
	})
	return err
}

// evictPod adds the DisruptionTarget condition and deletes the pod gracefully, as the taint
// eviction controller does.
func (e *Engine) evictPod(k key, uid types.UID) error {
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.pods, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		p := cur.(*corev1.Pod)
		if p.UID != uid {
			return p, nil
		}
		setCondition(p, corev1.DisruptionTarget, corev1.ConditionTrue, "DeletionByTaintManager", now)
		for i := range p.Status.Conditions {
			if p.Status.Conditions[i].Type == corev1.DisruptionTarget {
				p.Status.Conditions[i].Message = "Taint manager: deleting due to NoExecute taint"
			}
		}
		return p, nil
	})
	if err != nil {
		return err
	}
	_, _, err = e.reg.Delete(k.c.Store, e.pods, k.ns, k.name, registry.DeleteOptions{})
	return err
}
