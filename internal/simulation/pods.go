package simulation

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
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
	stepImagePull // waiting on ErrImagePull / ImagePullBackOff (task 17)
)

// Image pull failure reasons, as reported by the kubelet.
const (
	reasonErrImagePull     = "ErrImagePull"
	reasonImagePullBackOff = "ImagePullBackOff"
)

func pullWaiting(p *corev1.Pod) string {
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && (w.Reason == reasonErrImagePull || w.Reason == reasonImagePullBackOff) {
			return w.Reason
		}
	}
	return ""
}

func podStep(p *corev1.Pod) int {
	switch {
	case p.DeletionTimestamp != nil:
		return stepTerminating
	case p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed:
		return stepDone
	case p.Spec.NodeName == "":
		return stepUnscheduled
	case pullWaiting(p) != "":
		return stepImagePull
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
	if k.c.ExternalNode(pod.Spec.NodeName) {
		// The node's kubelet is simulated by KWOK (task 29): it owns the pod from binding on.
		e.steps.forget(k)
		return nil
	}
	if step != stepUnscheduled && k.c.Rules().HasPodRules() {
		// Pod lifecycle rules replace the simulated kubelet; scheduling stays built in.
		e.steps.forget(k)
		return nil
	}
	if step != stepUnscheduled && step != stepDone && k.c.NodeUnreachable(e.cfg.NodeNamePrefix, pod.Spec.NodeName) {
		// The node's kubelet is stopped: nothing progresses until it is back (the node
		// lifecycle controller re-enqueues the pod).
		e.steps.forget(k)
		return nil
	}
	var delay time.Duration
	switch step {
	case stepImagePull:
		delay = pullBackoff(pod)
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
	case stepReady:
		if jobOf(pod) == nil {
			e.steps.forget(k)
			return nil
		}
		delay = e.cfg.JobPodDuration // the simulated workload of a Job finishes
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
		if !forDefaultScheduler(pod) {
			return nil // left to the scheduler it names; Pending as in a real cluster
		}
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

// pullBackoff is the wait before the next pull state change: ErrImagePull turns into
// ImagePullBackOff after a second; pulls are retried with a back-off that grows with the
// time since the pod started (10 s up to 5 min, like the kubelet's image back-off).
func pullBackoff(p *corev1.Pod) time.Duration {
	if pullWaiting(p) == reasonErrImagePull {
		return time.Second
	}
	since := time.Duration(0)
	if p.Status.StartTime != nil {
		since = time.Since(p.Status.StartTime.Time)
	}
	return min(max(10*time.Second, since/2), 5*time.Minute)
}

// pullFails decides whether the image pull of container c fails (pattern, .invalid registry
// or seeded rate). Deterministic per cluster, pod and container.
func (e *Engine) pullFails(k key, p *corev1.Pod, c corev1.Container) bool {
	w := k.c.Workload()
	if w.ImageFails(c.Image) {
		return true
	}
	if w == nil || w.ImagePullFailureRate <= 0 {
		return false
	}
	seed := w.Seed
	if seed == 0 {
		seed = e.cfg.Seed
	}
	h := registry.Hash64(seed, k.c.Name, p.Namespace, p.Name, "pull", c.Name)
	return float64(h%1_000_000)/1_000_000 < w.ImagePullFailureRate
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
	rate := e.cfg.PodFailureRate
	if w := k.c.Workload(); w != nil && w.PodFailureRate > rate {
		rate = w.PodFailureRate
	}
	if rate <= 0 {
		return false
	}
	h := registry.Hash64(e.cfg.Seed, k.c.Name, p.Namespace, p.Name, "start", strconv.Itoa(int(attempt)))
	return float64(h%1_000_000)/1_000_000 < rate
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
	if step == stepImagePull && pullWaiting(p) == reasonErrImagePull {
		for i := range p.Status.ContainerStatuses {
			cs := &p.Status.ContainerStatuses[i]
			if w := cs.State.Waiting; w != nil && w.Reason == reasonErrImagePull {
				w.Reason = reasonImagePullBackOff
				w.Message = fmt.Sprintf("Back-off pulling image %q: ErrImagePull: %s", cs.Image, pullErrorMessage(cs.Image))
			}
		}
		return
	}
	if (step == stepScheduled || step == stepImagePull) && e.failPulls(k, p, now) {
		return
	}
	switch step {
	case stepScheduled, stepCrashLoop, stepImagePull:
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
			terminalConditions(p, "PodFailed", now)
			for i := range p.Status.ContainerStatuses {
				f := false
				p.Status.ContainerStatuses[i].Started = &f
			}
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
	case stepReady:
		completeJobPod(p, now)
	case stepRunning:
		for i := range p.Status.ContainerStatuses {
			p.Status.ContainerStatuses[i].Ready = true
		}
		setCondition(p, corev1.ContainersReady, corev1.ConditionTrue, "", now)
		setCondition(p, corev1.PodReady, corev1.ConditionTrue, "", now)
	}
}

func pullErrorMessage(image string) string {
	return fmt.Sprintf("rpc error: code = NotFound desc = failed to pull and unpack image %q: simulated image pull failure (kwoi)", image)
}

// failPulls reports image pull failures at container start: failing containers wait with
// ErrImagePull, the others run; the pod stays Pending while no container runs.
func (e *Engine) failPulls(k key, p *corev1.Pod, now metav1.Time) bool {
	failing := map[string]bool{}
	for _, c := range p.Spec.Containers {
		if e.pullFails(k, p, c) {
			failing[c.Name] = true
		}
	}
	if len(failing) == 0 {
		return false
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
	var unready []string
	p.Status.ContainerStatuses = containerStatuses(p, func(c corev1.Container) corev1.ContainerState {
		if failing[c.Name] {
			return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reasonErrImagePull, Message: pullErrorMessage(c.Image)}}
		}
		return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: now}}
	}, false, 0)
	running := false
	for i := range p.Status.ContainerStatuses {
		cs := &p.Status.ContainerStatuses[i]
		if failing[cs.Name] {
			cs.ImageID, cs.ContainerID = "", ""
		} else {
			running = true
		}
		unready = append(unready, cs.Name)
	}
	p.Status.Phase = corev1.PodPending
	if running {
		p.Status.Phase = corev1.PodRunning
	}
	msg := fmt.Sprintf("containers with unready status: [%s]", strings.Join(unready, " "))
	setCondition(p, corev1.ContainersReady, corev1.ConditionFalse, "ContainersNotReady", now)
	setCondition(p, corev1.PodReady, corev1.ConditionFalse, "ContainersNotReady", now)
	for i := range p.Status.Conditions {
		if t := p.Status.Conditions[i].Type; t == corev1.ContainersReady || t == corev1.PodReady {
			p.Status.Conditions[i].Message = msg
		}
	}
	return true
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

// forDefaultScheduler reports whether the simulated scheduler is responsible for a pod: like
// kube-scheduler, it only binds pods whose spec.schedulerName names it (task 28, ADR 0019).
func forDefaultScheduler(p *corev1.Pod) bool {
	return p.Spec.SchedulerName == "" || p.Spec.SchedulerName == corev1.DefaultSchedulerName
}

func nodeFits(n *corev1.Node, p *corev1.Pod) bool {
	if n.DeletionTimestamp != nil || (n.Spec.Unschedulable && !toleratesTaint(p.Spec.Tolerations, &unschedulableTaint)) {
		return false
	}
	if !nodeAffinityMatches(n, p) {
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
		if !toleratesTaint(p.Spec.Tolerations, &t) {
			return false
		}
	}
	return true
}

// unschedulableTaint is how the scheduler treats spec.unschedulable (NodeUnschedulable plugin).
var unschedulableTaint = corev1.Taint{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}

func toleratesTaint(tols []corev1.Toleration, t *corev1.Taint) bool {
	for i := range tols {
		if tols[i].ToleratesTaint(klog.Background(), t, false) {
			return true
		}
	}
	return false
}

// nodeAffinityMatches evaluates requiredDuringSchedulingIgnoredDuringExecution: the terms are
// ORed, the expressions and fields of a term ANDed (fields: metadata.name only).
func nodeAffinityMatches(n *corev1.Node, p *corev1.Pod) bool {
	a := p.Spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return true
	}
	for _, term := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		if len(term.MatchExpressions) == 0 && len(term.MatchFields) == 0 {
			continue // an empty term matches nothing
		}
		if nodeSelectorTermMatches(term, n) {
			return true
		}
	}
	return false
}

func nodeSelectorTermMatches(term corev1.NodeSelectorTerm, n *corev1.Node) bool {
	for _, r := range term.MatchExpressions {
		if !nodeRequirementMatches(r, n.Labels) {
			return false
		}
	}
	for _, r := range term.MatchFields {
		if r.Key != "metadata.name" || !nodeRequirementMatches(r, map[string]string{"metadata.name": n.Name}) {
			return false
		}
	}
	return true
}

func nodeRequirementMatches(r corev1.NodeSelectorRequirement, l map[string]string) bool {
	v, ok := l[r.Key]
	switch r.Operator {
	case corev1.NodeSelectorOpIn:
		return ok && slices.Contains(r.Values, v)
	case corev1.NodeSelectorOpNotIn:
		return !ok || !slices.Contains(r.Values, v)
	case corev1.NodeSelectorOpExists:
		return ok
	case corev1.NodeSelectorOpDoesNotExist:
		return !ok
	case corev1.NodeSelectorOpGt, corev1.NodeSelectorOpLt:
		if !ok || len(r.Values) != 1 {
			return false
		}
		have, err1 := strconv.ParseInt(v, 10, 64)
		want, err2 := strconv.ParseInt(r.Values[0], 10, 64)
		if err1 != nil || err2 != nil {
			return false
		}
		if r.Operator == corev1.NodeSelectorOpGt {
			return have > want
		}
		return have < want
	}
	return false
}
