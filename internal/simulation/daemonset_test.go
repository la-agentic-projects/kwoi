package simulation

import (
	"encoding/json"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The template of a DaemonSet created on kind v1.37 and the controller-revision-hash
// kube-controller-manager gave it.
const kindTemplate = `{"metadata": {"labels": {"app": "agent"}}, "spec": {"containers": [{"image": "nginx:latest", "imagePullPolicy": "IfNotPresent", "name": "c", "resources": {}, "terminationMessagePath": "/dev/termination-log", "terminationMessagePolicy": "File"}], "dnsPolicy": "ClusterFirst", "restartPolicy": "Always", "schedulerName": "default-scheduler", "securityContext": {}, "terminationGracePeriodSeconds": 30}}`

func TestComputeHashMatchesControllerManager(t *testing.T) {
	var tmpl corev1.PodTemplateSpec
	if err := json.Unmarshal([]byte(kindTemplate), &tmpl); err != nil {
		t.Fatal(err)
	}
	if h := computeHash(&tmpl, nil); h != "58865d69ff" {
		t.Fatalf("hash %s, kube-controller-manager: 58865d69ff", h)
	}
	one := int32(1)
	if computeHash(&tmpl, &one) == "58865d69ff" {
		t.Fatal("collision count must change the hash")
	}
}

func TestDaemonPodTolerations(t *testing.T) {
	spec := &corev1.PodSpec{Tolerations: []corev1.Toleration{{Key: corev1.TaintNodeNotReady, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: ptrTo(int64(5))}}}
	tols := daemonPodTolerations(spec)
	if len(tols) != 6 || tols[0].TolerationSeconds != nil {
		t.Fatalf("existing toleration must be replaced without seconds: %+v", tols)
	}
	if len(spec.Tolerations) != 1 || spec.Tolerations[0].TolerationSeconds == nil {
		t.Fatal("template mutated")
	}
	spec.HostNetwork = true
	if tols := daemonPodTolerations(spec); len(tols) != 7 || tols[6].Key != corev1.TaintNodeNetworkUnavailable {
		t.Fatalf("hostNetwork: %+v", tols)
	}
}

func ptrTo[T any](v T) *T { return &v }

func TestNodeShouldRunDaemonPod(t *testing.T) {
	ds := &appsv1.DaemonSet{}
	tols := daemonPodTolerations(&ds.Spec.Template.Spec)
	node := func(labels map[string]string, taints ...corev1.Taint) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n", Labels: labels}, Spec: corev1.NodeSpec{Taints: taints}}
	}
	for name, tc := range map[string]struct {
		n            *corev1.Node
		ds           func(*appsv1.DaemonSet)
		run, proceed bool
	}{
		"plain":            {node(nil), nil, true, true},
		"unschedulable":    {&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}, Spec: corev1.NodeSpec{Unschedulable: true}}, nil, true, true},
		"noschedule taint": {node(nil, corev1.Taint{Key: "x", Effect: corev1.TaintEffectNoSchedule}), nil, false, true},
		"noexecute taint":  {node(nil, corev1.Taint{Key: "x", Effect: corev1.TaintEffectNoExecute}), nil, false, false},
		"unreachable":      {node(nil, corev1.Taint{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoSchedule}, corev1.Taint{Key: corev1.TaintNodeUnreachable, Effect: corev1.TaintEffectNoExecute}), nil, false, true},
		"selector miss":    {node(map[string]string{"a": "b"}), func(d *appsv1.DaemonSet) { d.Spec.Template.Spec.NodeSelector = map[string]string{"a": "c"} }, false, false},
		"selector hit":     {node(map[string]string{"a": "b"}), func(d *appsv1.DaemonSet) { d.Spec.Template.Spec.NodeSelector = map[string]string{"a": "b"} }, true, true},
		"nodeName other":   {node(nil), func(d *appsv1.DaemonSet) { d.Spec.Template.Spec.NodeName = "m" }, false, false},
		"affinity NotIn": {node(map[string]string{"zone": "z1"}), func(d *appsv1.DaemonSet) {
			d.Spec.Template.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "zone", Operator: corev1.NodeSelectorOpNotIn, Values: []string{"z1"}}}}}}}}
		}, false, false},
	} {
		d := ds.DeepCopy()
		if tc.ds != nil {
			tc.ds(d)
		}
		run, proceed := nodeShouldRunDaemonPod(tc.n, d, tols)
		if run != tc.run || proceed != tc.proceed {
			t.Errorf("%s: shouldRun=%v shouldContinue=%v, want %v %v", name, run, proceed, tc.run, tc.proceed)
		}
	}
}

func TestReplaceNodeNameAffinity(t *testing.T) {
	a := replaceNodeNameAffinity(nil, "n1")
	p := &corev1.Pod{Spec: corev1.PodSpec{Affinity: a}}
	if daemonPodNode(p) != "n1" {
		t.Fatalf("%+v", a)
	}
	// Existing terms keep their expressions and get the field; an old node field is replaced.
	a = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{
		{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "os", Operator: corev1.NodeSelectorOpIn, Values: []string{"linux"}}},
			MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{"old"}}}},
	}}}}
	a = replaceNodeNameAffinity(a, "n2")
	term := a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0]
	if len(term.MatchExpressions) != 1 || len(term.MatchFields) != 1 || term.MatchFields[0].Values[0] != "n2" {
		t.Fatalf("%+v", term)
	}
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2", Labels: map[string]string{"os": "linux"}}}
	if !nodeAffinityMatches(n, &corev1.Pod{Spec: corev1.PodSpec{Affinity: a}}) {
		t.Fatal("pinned pod must match its node")
	}
	n.Name = "n3"
	if nodeAffinityMatches(n, &corev1.Pod{Spec: corev1.PodSpec{Affinity: a}}) {
		t.Fatal("pinned pod must not match another node")
	}
}

func TestNodeRequirementGtLt(t *testing.T) {
	l := map[string]string{"cpus": "8"}
	gt := corev1.NodeSelectorRequirement{Key: "cpus", Operator: corev1.NodeSelectorOpGt, Values: []string{"4"}}
	lt := corev1.NodeSelectorRequirement{Key: "cpus", Operator: corev1.NodeSelectorOpLt, Values: []string{"4"}}
	if !nodeRequirementMatches(gt, l) || nodeRequirementMatches(lt, l) || nodeRequirementMatches(gt, map[string]string{"cpus": "x"}) {
		t.Fatal("Gt/Lt")
	}
}
