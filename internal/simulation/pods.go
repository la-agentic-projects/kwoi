package simulation

import (
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"

	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Pod lifecycle steps (Pending -> Scheduled -> Running -> Ready), plus restart/termination.
const (
	stepUnscheduled = iota
	stepScheduled
	stepRunning
	stepReady
	stepCrashLoop
	stepTerminating
	stepDone
)

func podStep(p *corev1.Pod) int {
	switch {
	case p.DeletionTimestamp != nil:
		return stepTerminating
	case p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed:
		return stepDone
	case p.Spec.NodeName == "":
		return stepUnscheduled
	case p.Status.Phase == corev1.PodPending:
		return stepScheduled
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
			return stepCrashLoop
		}
	}
	if podReady(p) {
		return stepReady
	}
	return stepRunning
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// syncPod advances a pod through its lifecycle after the configured delays.
func (e *Engine) syncPod(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.pods.ID, k.ns, k.name)
	if err != nil {
		e.steps.forget(k)
		return nil
	}
	obj, err := registry.DecodeStored(e.pods, o)
	if err != nil {
		return err
	}
	pod := obj.(*corev1.Pod)
	step := podStep(pod)
	var delay time.Duration
	switch step {
	case stepUnscheduled:
		delay = e.cfg.SchedulingDelay
	case stepScheduled:
		delay = e.cfg.PodStartupDelay
	case stepRunning:
		delay = e.cfg.ReadinessDelay
	case stepCrashLoop:
		delay = crashBackoff(pod)
	case stepTerminating:
		delay = e.cfg.TerminationDelay
	default:
		e.steps.forget(k)
		return nil
	}
	if wait := e.steps.due(k, pod.UID, step, delay, time.Now()); wait > 0 {
		e.addAfter(k, wait)
		return nil
	}
	e.steps.forget(k)
	switch step {
	case stepUnscheduled:
		return e.schedule(k, pod)
	case stepTerminating:
		zero := int64(0)
		_, _, err := e.reg.Delete(cs, e.pods, k.ns, k.name, registry.DeleteOptions{GracePeriod: &zero, Preconditions: &metav1.Preconditions{UID: &pod.UID}})
		if apierrors.IsConflict(err) {
			return nil // replaced by a new pod with the same name
		}
		return err
	}
	_, err = e.reg.GuaranteedUpdate(cs, e.pods, k.ns, k.name, registry.WriteOptions{FieldManager: "kubelet", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		p := cur.(*corev1.Pod)
		if p.UID != pod.UID || podStep(p) != step {
			return p, nil // changed meanwhile; the resulting event re-enqueues the pod
		}
		e.advance(k, p, step)
		return p, nil
	})
	return err
}

func crashBackoff(p *corev1.Pod) time.Duration {
	restarts := int32(0)
	for _, cs := range p.Status.ContainerStatuses {
		restarts = max(restarts, cs.RestartCount)
	}
	d := 10 * time.Second << min(restarts, 5)
	return min(d, 5*time.Minute)
}

func setCondition(p *corev1.Pod, t corev1.PodConditionType, s corev1.ConditionStatus, reason string, now metav1.Time) {
	for i := range p.Status.Conditions {
		c := &p.Status.Conditions[i]
		if c.Type == t {
			if c.Status != s {
				c.Status, c.LastTransitionTime = s, now
			}
			c.Reason = reason
			return
		}
	}
	p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: t, Status: s, Reason: reason, LastTransitionTime: now})
}

// failStart decides deterministically whether a container start attempt fails.
func (e *Engine) failStart(k key, p *corev1.Pod, attempt int32) bool {
	if e.cfg.PodFailureRate <= 0 {
		return false
	}
	h := registry.Hash64(e.cfg.Seed, k.c.Name, p.Namespace, p.Name, "start", strconv.Itoa(int(attempt)))
	return float64(h%1_000_000)/1_000_000 < e.cfg.PodFailureRate
}

// podIP allocates a cluster-unique synthetic address from 10.244.0.0/16 (unique for the first
// 64,516 pod starts of a cluster; allocation order depends on processing order).
func (e *Engine) podIP(k key, _ *corev1.Pod) string {
	n := k.c.PodIPs.Add(1) - 1
	return fmt.Sprintf("10.244.%d.%d", (n/254)%256, n%254+1)
}

// advance mutates the pod status for the transition out of step.
func (e *Engine) advance(k key, p *corev1.Pod, step int) {
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	switch step {
	case stepScheduled, stepCrashLoop:
		restarts := int32(0)
		for _, cs := range p.Status.ContainerStatuses {
			restarts = max(restarts, cs.RestartCount)
		}
		if step == stepCrashLoop {
			restarts++
		}
		if p.Status.StartTime == nil {
			p.Status.StartTime = &now
		}
		p.Status.HostIP = e.nodeIP(k, p.Spec.NodeName)
		p.Status.HostIPs = []corev1.HostIP{{IP: p.Status.HostIP}}
		if p.Status.PodIP == "" {
			p.Status.PodIP = e.podIP(k, p)
			p.Status.PodIPs = []corev1.PodIP{{IP: p.Status.PodIP}}
		}
		setCondition(p, corev1.PodReadyToStartContainers, corev1.ConditionTrue, "", now)
		setCondition(p, corev1.PodInitialized, corev1.ConditionTrue, "", now)
		failed := e.failStart(k, p, restarts)
		if failed && p.Spec.RestartPolicy == corev1.RestartPolicyNever {
			p.Status.Phase = corev1.PodFailed
			p.Status.ContainerStatuses = containerStatuses(p, func(c corev1.Container) corev1.ContainerState {
				return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", StartedAt: now, FinishedAt: now}}
			}, false, restarts)
			setCondition(p, corev1.ContainersReady, corev1.ConditionFalse, "PodFailed", now)
			setCondition(p, corev1.PodReady, corev1.ConditionFalse, "PodFailed", now)
			return
		}
		p.Status.Phase = corev1.PodRunning
		if failed {
			p.Status.ContainerStatuses = containerStatuses(p, func(c corev1.Container) corev1.ContainerState {
				return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff",
					Message: fmt.Sprintf("back-off restarting failed container %s (simulated failure)", c.Name)}}
			}, false, restarts)
			for i := range p.Status.ContainerStatuses {
				p.Status.ContainerStatuses[i].LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", StartedAt: now, FinishedAt: now}}
			}
			setCondition(p, corev1.ContainersReady, corev1.ConditionFalse, "ContainersNotReady", now)
			setCondition(p, corev1.PodReady, corev1.ConditionFalse, "ContainersNotReady", now)
			return
		}
		p.Status.ContainerStatuses = containerStatuses(p, func(c corev1.Container) corev1.ContainerState {
			return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: now}}
		}, false, restarts)
		setCondition(p, corev1.ContainersReady, corev1.ConditionFalse, "ContainersNotReady", now)
		setCondition(p, corev1.PodReady, corev1.ConditionFalse, "ContainersNotReady", now)
	case stepRunning:
		for i := range p.Status.ContainerStatuses {
			p.Status.ContainerStatuses[i].Ready = true
		}
		setCondition(p, corev1.ContainersReady, corev1.ConditionTrue, "", now)
		setCondition(p, corev1.PodReady, corev1.ConditionTrue, "", now)
	}
}

func containerStatuses(p *corev1.Pod, state func(corev1.Container) corev1.ContainerState, ready bool, restarts int32) []corev1.ContainerStatus {
	out := make([]corev1.ContainerStatus, 0, len(p.Spec.Containers))
	for _, c := range p.Spec.Containers {
		st := state(c)
		started := st.Running != nil
		out = append(out, corev1.ContainerStatus{
			Name: c.Name, Image: c.Image, ImageID: "kwoi://sha256:" + fmt.Sprintf("%016x", registry.Hash64(0, c.Image)),
			ContainerID: "kwoi://" + fmt.Sprintf("%016x", registry.Hash64(0, string(p.UID), c.Name, strconv.Itoa(int(restarts)))),
			State:       st, Ready: ready, Started: &started, RestartCount: restarts,
		})
	}
	return out
}

func (e *Engine) nodeIP(k key, node string) string {
	o, err := k.c.Store.Get(e.nodes.ID, "", node)
	if err != nil {
		return ""
	}
	obj, err := registry.DecodeStored(e.nodes, o)
	if err != nil {
		return ""
	}
	for _, a := range obj.(*corev1.Node).Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
}

// schedule binds a pod to an eligible node. Eligible: Ready, schedulable, matching
// nodeSelector and tolerating NoSchedule/NoExecute taints. Choice is deterministic
// (hash of seed and pod name). Resource requests and affinity are not evaluated.
func (e *Engine) schedule(k key, pod *corev1.Pod) error {
	cs := k.c.Store
	lr, err := cs.List(e.nodes.ID, memory.ListOptions{})
	if err != nil {
		return err
	}
	var eligible []string
	for _, o := range lr.Items {
		obj, err := registry.DecodeStored(e.nodes, o)
		if err != nil {
			continue
		}
		if nodeFits(obj.(*corev1.Node), pod) {
			eligible = append(eligible, o.Name)
		}
	}
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	if len(eligible) == 0 {
		_, err := e.reg.GuaranteedUpdate(cs, e.pods, k.ns, k.name, registry.WriteOptions{FieldManager: "kubelet", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
			p := cur.(*corev1.Pod)
			setCondition(p, corev1.PodScheduled, corev1.ConditionFalse, "Unschedulable", now)
			for i := range p.Status.Conditions {
				if p.Status.Conditions[i].Type == corev1.PodScheduled {
					p.Status.Conditions[i].Message = fmt.Sprintf("0/%d nodes are available (simulated scheduler)", len(lr.Items))
				}
			}
			return p, nil
		})
		if err == nil {
			e.addAfter(k, 5*time.Second)
		}
		return err
	}
	node := eligible[registry.Hash64(e.cfg.Seed, k.c.Name, pod.Namespace, pod.Name)%uint64(len(eligible))]
	_, err = e.reg.GuaranteedUpdate(cs, e.pods, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-scheduler", AllFields: true}, func(cur runtime.Object) (runtime.Object, error) {
		p := cur.(*corev1.Pod)
		if p.UID != pod.UID || p.Spec.NodeName != "" || p.DeletionTimestamp != nil {
			return p, nil
		}
		p.Spec.NodeName = node
		setCondition(p, corev1.PodScheduled, corev1.ConditionTrue, "", now)
		for i := range p.Status.Conditions {
			if p.Status.Conditions[i].Type == corev1.PodScheduled {
				p.Status.Conditions[i].Message = ""
			}
		}
		return p, nil
	})
	return err
}

func nodeFits(n *corev1.Node, p *corev1.Pod) bool {
	if n.Spec.Unschedulable || n.DeletionTimestamp != nil {
		return false
	}
	ready := false
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			ready = true
		}
	}
	if !ready {
		return false
	}
	if len(p.Spec.NodeSelector) > 0 && !labels.SelectorFromSet(p.Spec.NodeSelector).Matches(labels.Set(n.Labels)) {
		return false
	}
	for _, t := range n.Spec.Taints {
		if t.Effect != corev1.TaintEffectNoSchedule && t.Effect != corev1.TaintEffectNoExecute {
			continue
		}
		tolerated := false
		for _, tol := range p.Spec.Tolerations {
			if tol.ToleratesTaint(klog.Background(), &t, false) {
				tolerated = true
				break
			}
		}
		if !tolerated {
			return false
		}
	}
	return true
}
