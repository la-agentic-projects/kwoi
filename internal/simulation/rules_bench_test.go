package simulation

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/lifecycle"
)

// BenchmarkPodStartRule measures one pod-start transition of examples/lifecycle-rules.yaml:
// decode for matching, typed to map, template, map to typed.
func BenchmarkPodStartRule(b *testing.B) {
	data, err := os.ReadFile("../../examples/lifecycle-rules.yaml")
	if err != nil {
		b.Fatal(err)
	}
	rules, err := lifecycle.Parse(data)
	if err != nil {
		b.Fatal(err)
	}
	set, _ := lifecycle.Compile(rules)
	r := set.For(schema.GroupKind{Kind: "Pod"})[0]
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "u", Labels: map[string]string{"app": "a"}},
		Spec:   corev1.PodSpec{NodeName: "n", Containers: []corev1.Container{{Name: "c", Image: "nginx:1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}}}}
	raw, _ := json.Marshal(pod)
	f := lifecycle.Funcs{PodIP: func() string { return "10.0.0.1" }, NodeIP: func(string) string { return "172.18.0.2" }}
	b.ReportAllocs()
	for b.Loop() {
		var m0 map[string]any
		_ = json.Unmarshal(raw, &m0)
		if !r.Matches(m0) {
			b.Fatal("no match")
		}
		m, _ := toMap(pod)
		if err := r.Apply(m, f, time.Now()); err != nil {
			b.Fatal(err)
		}
		if _, err := fromMap(pod, m); err != nil {
			b.Fatal(err)
		}
	}
}
