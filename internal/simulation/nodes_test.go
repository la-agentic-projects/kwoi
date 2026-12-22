package simulation

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/cluster"
)

func TestEvictionsStopped(t *testing.T) {
	for _, tc := range []struct {
		n, down int
		stopped bool
	}{
		{1, 1, true},     // single node down: full disruption (seen on kind)
		{3, 3, true},     // all down
		{3, 1, false},    // normal
		{3, 2, false},    // 67% but only 2 unhealthy nodes: still normal
		{5, 3, true},     // 60% of a small cluster: partial disruption, no evictions
		{5, 2, false},    // 40%
		{100, 60, false}, // large cluster: evictions continue (rate-limited in kube-controller-manager)
		{3, 0, false},
	} {
		if got := evictionsStopped(tc.n, tc.down); got != tc.stopped {
			t.Errorf("n=%d down=%d: got %v", tc.n, tc.down, got)
		}
	}
}

func healthyNode() *corev1.Node {
	now := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	return &corev1.Node{Status: corev1.NodeStatus{Conditions: kubeletConditions(now)}}
}

func TestApplyNodeHealth(t *testing.T) {
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	n := healthyNode()
	hb := n.Status.Conditions[0].LastHeartbeatTime
	if !applyNodeHealth(n, true, false, now) {
		t.Fatal("no change when kubelet stops")
	}
	for _, c := range n.Status.Conditions {
		if c.Status != corev1.ConditionUnknown || c.Reason != "NodeStatusUnknown" || c.Message != "Kubelet stopped posting node status." ||
			!c.LastTransitionTime.Equal(&now) || !c.LastHeartbeatTime.Equal(&hb) {
			t.Fatalf("condition %+v", c)
		}
	}
	if len(n.Spec.Taints) != 1 || n.Spec.Taints[0].Key != corev1.TaintNodeUnreachable || n.Spec.Taints[0].Effect != corev1.TaintEffectNoSchedule {
		t.Fatalf("disrupted cluster: only NoSchedule expected, got %+v", n.Spec.Taints)
	}
	if applyNodeHealth(n, true, false, now) {
		t.Fatal("second apply changed something")
	}
	// The cluster leaves disruption: NoExecute is added; back in disruption it is removed.
	if !applyNodeHealth(n, true, true, now) || hasTaint(n, corev1.TaintNodeUnreachable, corev1.TaintEffectNoExecute) == nil {
		t.Fatalf("NoExecute not added: %+v", n.Spec.Taints)
	}
	n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: "user", Effect: corev1.TaintEffectNoSchedule})
	if !applyNodeHealth(n, false, true, now) {
		t.Fatal("no change on recovery")
	}
	if len(n.Spec.Taints) != 1 || n.Spec.Taints[0].Key != "user" {
		t.Fatalf("recovery must keep foreign taints only: %+v", n.Spec.Taints)
	}
	for _, c := range n.Status.Conditions {
		if c.Status == corev1.ConditionUnknown || !c.LastHeartbeatTime.Equal(&now) {
			t.Fatalf("recovered condition %+v", c)
		}
	}
}

func TestEvictionDelay(t *testing.T) {
	added := metav1.NewTime(time.Now().Add(-10 * time.Second).Truncate(time.Second))
	taint := &corev1.Taint{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute, TimeAdded: &added}
	now := added.Add(10 * time.Second)
	sec := func(s int64) *int64 { return &s }
	tol := func(s *int64) corev1.Toleration {
		return corev1.Toleration{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: s}
	}
	for name, tc := range map[string]struct {
		tols []corev1.Toleration
		wait time.Duration
		ok   bool
	}{
		"no toleration: now":          {nil, 0, true},
		"300s default":                {[]corev1.Toleration{tol(sec(300))}, 290 * time.Second, true},
		"expired":                     {[]corev1.Toleration{tol(sec(5))}, 0, true},
		"forever":                     {[]corev1.Toleration{tol(nil)}, 0, false},
		"minimum of several":          {[]corev1.Toleration{tol(sec(300)), tol(sec(30))}, 20 * time.Second, true},
		"other key does not tolerate": {[]corev1.Toleration{{Key: "x", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute}}, 0, true},
	} {
		wait, ok := evictionDelay(&corev1.Pod{Spec: corev1.PodSpec{Tolerations: tc.tols}}, taint, now)
		if wait != tc.wait || ok != tc.ok {
			t.Errorf("%s: got %v %v, want %v %v", name, wait, ok, tc.wait, tc.ok)
		}
	}
}

func TestImageFails(t *testing.T) {
	var none *cluster.WorkloadFaults
	if !none.ImageFails("kwoi.invalid/app:1") || !none.ImageFails("registry.invalid:5000/x") || none.ImageFails("nginx") ||
		none.ImageFails("docker.io/library/nginx:1.27") || none.ImageFails("invalid/app") {
		t.Fatal(".invalid registry detection")
	}
	w := &cluster.WorkloadFaults{FailingImages: []string{"nginx:1.99", "*/broken:*"}}
	if !w.ImageFails("nginx:1.99") || !w.ImageFails("ghcr.io/broken:v1") || w.ImageFails("nginx:1.27") {
		t.Fatal("patterns")
	}
	if (&cluster.WorkloadFaults{FailingImages: []string{"["}}).Validate() == nil {
		t.Fatal("bad pattern accepted")
	}
}

func TestPullBackoff(t *testing.T) {
	start := metav1.NewTime(time.Now().Add(-4 * time.Minute))
	p := &corev1.Pod{Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{StartTime: &start, ContainerStatuses: []corev1.ContainerStatus{{
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reasonErrImagePull}}}}}}
	if podStep(p) != stepImagePull {
		t.Fatal("ErrImagePull pod is not in stepImagePull")
	}
	if d := pullBackoff(p); d != time.Second {
		t.Fatalf("ErrImagePull -> back-off after %v", d)
	}
	p.Status.ContainerStatuses[0].State.Waiting.Reason = reasonImagePullBackOff
	if d := pullBackoff(p); d < 110*time.Second || d > 130*time.Second {
		t.Fatalf("retry after 4 min: %v", d)
	}
}
