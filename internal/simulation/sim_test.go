package simulation

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"kwoi.dev/kwoi/internal/cluster"
)

func readyNode(labels map[string]string, taints ...corev1.Taint) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.NodeSpec{Taints: taints},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
}

func TestNodeFits(t *testing.T) {
	pod := &corev1.Pod{}
	if !nodeFits(readyNode(nil), pod) {
		t.Fatal("ready node rejected")
	}
	nr := readyNode(nil)
	nr.Status.Conditions[0].Status = corev1.ConditionFalse
	if nodeFits(nr, pod) {
		t.Fatal("not-ready node accepted")
	}
	pod.Spec.NodeSelector = map[string]string{"zone": "a"}
	if nodeFits(readyNode(map[string]string{"zone": "b"}), pod) || !nodeFits(readyNode(map[string]string{"zone": "a"}), pod) {
		t.Fatal("nodeSelector")
	}
	taint := corev1.Taint{Key: "dedicated", Value: "x", Effect: corev1.TaintEffectNoSchedule}
	pod.Spec.NodeSelector = nil
	if nodeFits(readyNode(nil, taint), pod) {
		t.Fatal("taint ignored")
	}
	pod.Spec.Tolerations = []corev1.Toleration{{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "x", Effect: corev1.TaintEffectNoSchedule}}
	if !nodeFits(readyNode(nil, taint), pod) {
		t.Fatal("toleration ignored")
	}
	if !nodeFits(readyNode(nil, corev1.Taint{Key: "soft", Effect: corev1.TaintEffectPreferNoSchedule}), &corev1.Pod{}) {
		t.Fatal("PreferNoSchedule must not block")
	}
}

func TestPodSteps(t *testing.T) {
	p := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending}}
	if podStep(p) != stepUnscheduled {
		t.Fatal("unscheduled")
	}
	p.Spec.NodeName = "n"
	if podStep(p) != stepScheduled {
		t.Fatal("scheduled")
	}
	p.Status.Phase = corev1.PodRunning
	if podStep(p) != stepRunning {
		t.Fatal("running")
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if podStep(p) != stepReady {
		t.Fatal("ready")
	}
	now := metav1.Now()
	p.DeletionTimestamp = &now
	if podStep(p) != stepTerminating {
		t.Fatal("terminating")
	}
}

func TestFenceposts(t *testing.T) {
	r := int32(4)
	d := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &r, Strategy: appsv1.DeploymentStrategy{RollingUpdate: &appsv1.RollingUpdateDeployment{
		MaxSurge: ptrIS(intstr.FromString("25%")), MaxUnavailable: ptrIS(intstr.FromString("25%"))}}}}
	if s, u := resolveFenceposts(d); s != 1 || u != 1 {
		t.Fatalf("25%%/25%% of 4: %d %d", s, u)
	}
	d.Spec.Strategy.RollingUpdate = &appsv1.RollingUpdateDeployment{MaxSurge: ptrIS(intstr.FromInt32(0)), MaxUnavailable: ptrIS(intstr.FromInt32(0))}
	if s, u := resolveFenceposts(d); s != 0 || u != 1 {
		t.Fatalf("0/0 must allow 1 unavailable: %d %d", s, u)
	}
}

func ptrIS(v intstr.IntOrString) *intstr.IntOrString { return &v }

func TestTemplateHashStable(t *testing.T) {
	tmpl := &corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a", Image: "b"}}}}
	h1, h2 := templateHash(tmpl, nil), templateHash(tmpl.DeepCopy(), nil)
	one := int32(1)
	if h1 != h2 || h1 == templateHash(tmpl, &one) {
		t.Fatal("hash must be stable and depend on collisionCount")
	}
}

func TestStepTracker(t *testing.T) {
	tr := stepTracker{m: map[*cluster.Cluster]map[key]stepEntry{}}
	c := &cluster.Cluster{Name: "c"}
	k := key{c: c, name: "p"}
	now := time.Now()
	if d := tr.due(k, "u", 1, time.Second, now); d != time.Second {
		t.Fatalf("first sight: %v", d)
	}
	if d := tr.due(k, "u", 1, time.Second, now.Add(400*time.Millisecond)); d != 600*time.Millisecond {
		t.Fatalf("partial: %v", d)
	}
	if d := tr.due(k, "u", 2, time.Second, now.Add(time.Second)); d != time.Second {
		t.Fatalf("new step restarts timer: %v", d)
	}
	tr.forget(k)
	if tr.Len() != 0 {
		t.Fatal("forget")
	}
	tr.due(k, "u", 1, time.Second, now)
	tr.due(key{c: c, name: "q"}, "v", 1, time.Second, now)
	tr.dropCluster(c)
	if tr.Len() != 0 || len(tr.m) != 0 {
		t.Fatal("dropCluster")
	}
}

func TestDeletionRank(t *testing.T) {
	ready := &corev1.Pod{Spec: corev1.PodSpec{NodeName: "n"}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	notReady := &corev1.Pod{Spec: corev1.PodSpec{NodeName: "n"}}
	unscheduled := &corev1.Pod{}
	if !deletionRank(unscheduled, notReady) || !deletionRank(notReady, ready) || deletionRank(ready, notReady) {
		t.Fatal("ranking")
	}
}
