package simulation

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCompletedIndexes(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""}, {"0", "0"}, {"0,1", "0,1"}, {"0-2", "0-2"}, {"1,0", "0,1"}, {"0,2,3,4,7,8", "0,2-4,7,8"}, {"3-5,0", "0,3-5"},
	} {
		if got := formatIndexes(parseIndexes(tc.in)); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestJobBackoff(t *testing.T) {
	for failures, want := range map[int32]time.Duration{0: 0, 1: 10 * time.Second, 2: 20 * time.Second, 3: 40 * time.Second, 7: 10 * time.Minute, 40: 10 * time.Minute} {
		if got := jobBackoff(failures); got != want {
			t.Errorf("failures=%d: got %v, want %v", failures, got, want)
		}
	}
}

func TestJobPodTemplate(t *testing.T) {
	mode := batchv1.IndexedCompletion
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j", Namespace: "ns", UID: "u"}, Spec: batchv1.JobSpec{CompletionMode: &mode,
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"a": "b"}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c"}}}}}}
	e := &Engine{}
	p := e.jobPod(j, 2)
	if p.GenerateName != "j-2-" || p.Spec.Hostname != "j-2" || p.Labels["a"] != "b" || p.Labels[jobCompletionIndexKey] != "2" ||
		p.Annotations[jobCompletionIndexKey] != "2" || len(p.Spec.Containers[0].Env) != 1 || p.Finalizers[0] != jobTrackingFinalizer ||
		p.OwnerReferences[0].UID != "u" || !*p.OwnerReferences[0].Controller {
		t.Fatalf("%+v", p)
	}
	if len(j.Spec.Template.Spec.Containers[0].Env) != 0 {
		t.Fatal("template mutated")
	}
	if p := e.jobPod(j, -1); p.GenerateName != "j-" || p.Annotations != nil || p.Spec.Hostname != "" {
		t.Fatalf("non-indexed %+v", p)
	}
}

func TestSetJobCondition(t *testing.T) {
	var st batchv1.JobStatus
	t0 := metav1.NewTime(time.Unix(100, 0))
	t1 := metav1.NewTime(time.Unix(200, 0))
	setJobCondition(&st, batchv1.JobSuspended, corev1.ConditionTrue, "JobSuspended", "Job suspended", t0)
	setJobCondition(&st, batchv1.JobSuspended, corev1.ConditionTrue, "JobSuspended", "Job suspended", t1)
	if c := st.Conditions[0]; c.LastProbeTime != t0 {
		t.Fatalf("unchanged condition must keep its times: %+v", c)
	}
	setJobCondition(&st, batchv1.JobSuspended, corev1.ConditionFalse, "JobResumed", "Job resumed", t1)
	if c := st.Conditions[0]; len(st.Conditions) != 1 || c.LastTransitionTime != t1 || c.Status != corev1.ConditionFalse {
		t.Fatalf("%+v", st.Conditions)
	}
}
