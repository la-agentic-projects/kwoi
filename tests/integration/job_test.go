package integration

import (
	"fmt"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/cluster"
)

func newJob(name string, mutate func(*batchv1.Job)) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "c", Image: "busybox:1"}}}}}}
	if mutate != nil {
		mutate(j)
	}
	return j
}

func jobCond(j *batchv1.Job, t batchv1.JobConditionType) *batchv1.JobCondition {
	for i := range j.Status.Conditions {
		if j.Status.Conditions[i].Type == t {
			return &j.Status.Conditions[i]
		}
	}
	return nil
}

func waitJob(t *testing.T, cs *kubernetes.Clientset, name string, timeout time.Duration, what string, pred func(*batchv1.Job) bool) *batchv1.Job {
	t.Helper()
	var j *batchv1.Job
	eventually(t, timeout, what, func() (bool, error) {
		var err error
		j, err = cs.BatchV1().Jobs("default").Get(ctx, name, metav1.GetOptions{})
		return err == nil && pred(j), err
	})
	return j
}

func jobPods(t *testing.T, cs *kubernetes.Clientset, job string) []corev1.Pod {
	t.Helper()
	l, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "batch.kubernetes.io/job-name=" + job})
	if err != nil {
		t.Fatal(err)
	}
	return l.Items
}

func TestJobs(t *testing.T) {
	c, rc := newCluster(t, 2)
	cs, _ := clients(t, rc)
	i32 := func(v int32) *int32 { return &v }

	t.Run("completes", func(t *testing.T) {
		created, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("ok", func(j *batchv1.Job) { j.Spec.Completions, j.Spec.Parallelism = i32(2), i32(1) }), metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		uid := string(created.UID)
		if created.Spec.Selector.MatchLabels["batch.kubernetes.io/controller-uid"] != uid || created.Labels["job-name"] != "ok" ||
			created.Spec.Template.Labels["controller-uid"] != uid || *created.Spec.BackoffLimit != 6 || *created.Spec.CompletionMode != batchv1.NonIndexedCompletion ||
			*created.Spec.PodReplacementPolicy != batchv1.TerminatingOrFailed || *created.Spec.ManualSelector || *created.Spec.Suspend {
			t.Fatalf("defaulting: %+v %+v", created.Labels, created.Spec)
		}
		j := waitJob(t, cs, "ok", 15*time.Second, "job complete", func(j *batchv1.Job) bool { return jobCond(j, batchv1.JobComplete) != nil })
		sm, done := jobCond(j, batchv1.JobSuccessCriteriaMet), jobCond(j, batchv1.JobComplete)
		if j.Status.Succeeded != 2 || j.Status.Active != 0 || j.Status.Failed != 0 || j.Status.CompletionTime == nil || j.Status.StartTime == nil ||
			sm == nil || sm.Reason != "CompletionsReached" || done.Message != "Reached expected number of succeeded pods" ||
			j.Status.UncountedTerminatedPods == nil || len(j.Status.UncountedTerminatedPods.Succeeded) != 0 || *j.Status.Ready != 0 || *j.Status.Terminating != 0 {
			t.Fatalf("status %+v", j.Status)
		}
		pods := jobPods(t, cs, "ok")
		if len(pods) != 2 {
			t.Fatalf("%d pods", len(pods))
		}
		for _, p := range pods {
			term := p.Status.ContainerStatuses[0].State.Terminated
			if p.Status.Phase != corev1.PodSucceeded || len(p.Finalizers) != 0 || term == nil || term.Reason != "Completed" || term.ExitCode != 0 ||
				podCondition(&p, corev1.PodReady).Reason != "PodCompleted" || p.GenerateName != "ok-" {
				t.Fatalf("pod %s: %+v %+v", p.Name, p.Finalizers, p.Status)
			}
		}
	})

	t.Run("indexed", func(t *testing.T) {
		mode := batchv1.IndexedCompletion
		if _, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("idx", func(j *batchv1.Job) {
			j.Spec.Completions, j.Spec.Parallelism, j.Spec.CompletionMode = i32(3), i32(3), &mode
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		j := waitJob(t, cs, "idx", 15*time.Second, "indexed job complete", func(j *batchv1.Job) bool { return jobCond(j, batchv1.JobComplete) != nil })
		if j.Status.CompletedIndexes != "0-2" || j.Status.Succeeded != 3 {
			t.Fatalf("status %+v", j.Status)
		}
		for _, p := range jobPods(t, cs, "idx") {
			i := p.Annotations["batch.kubernetes.io/job-completion-index"]
			env := p.Spec.Containers[0].Env
			if p.Labels["batch.kubernetes.io/job-completion-index"] != i || p.Spec.Hostname != "idx-"+i || p.GenerateName != "idx-"+i+"-" ||
				len(env) != 1 || env[0].Name != "JOB_COMPLETION_INDEX" {
				t.Fatalf("indexed pod %s: %+v %+v", p.Name, p.Labels, p.Spec)
			}
		}
	})

	t.Run("backoff-limit", func(t *testing.T) {
		setWorkload(t, c, &cluster.WorkloadFaults{PodFailureRate: 1})
		defer setWorkload(t, c, nil)
		if _, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("fail", func(j *batchv1.Job) { j.Spec.BackoffLimit = i32(1) }), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		// Second attempt after the 10 s failure back-off.
		j := waitJob(t, cs, "fail", 30*time.Second, "job failed", func(j *batchv1.Job) bool { return jobCond(j, batchv1.JobFailed) != nil })
		ft, f := jobCond(j, batchv1.JobFailureTarget), jobCond(j, batchv1.JobFailed)
		if j.Status.Failed != 2 || ft == nil || ft.Reason != "BackoffLimitExceeded" || f.Message != "Job has reached the specified backoff limit" || j.Status.CompletionTime != nil {
			t.Fatalf("status %+v", j.Status)
		}
		pods := jobPods(t, cs, "fail")
		if len(pods) != 2 {
			t.Fatalf("%d pods", len(pods))
		}
		for _, p := range pods {
			if p.Status.Phase != corev1.PodFailed || p.Status.ContainerStatuses[0].State.Terminated.Reason != "Error" {
				t.Fatalf("pod %+v", p.Status)
			}
		}
	})

	t.Run("active-deadline", func(t *testing.T) {
		if _, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("deadline", func(j *batchv1.Job) {
			j.Spec.ActiveDeadlineSeconds = func(v int64) *int64 { return &v }(2)
			j.Spec.Template.Spec.Containers[0].Image = "kwoi.invalid/never:1" // never starts
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		j := waitJob(t, cs, "deadline", 15*time.Second, "deadline exceeded", func(j *batchv1.Job) bool { return jobCond(j, batchv1.JobFailed) != nil })
		if c := jobCond(j, batchv1.JobFailed); c.Reason != "DeadlineExceeded" || c.Message != "Job was active longer than specified deadline" || j.Status.Failed != 1 || j.Status.Active != 0 {
			t.Fatalf("status %+v", j.Status)
		}
	})

	t.Run("suspend-resume", func(t *testing.T) {
		tr := true
		if _, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("susp", func(j *batchv1.Job) { j.Spec.Suspend = &tr }), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		j := waitJob(t, cs, "susp", 10*time.Second, "suspended", func(j *batchv1.Job) bool {
			c := jobCond(j, batchv1.JobSuspended)
			return c != nil && c.Status == corev1.ConditionTrue
		})
		if j.Status.StartTime != nil || len(jobPods(t, cs, "susp")) != 0 {
			t.Fatalf("suspended job started: %+v", j.Status)
		}
		if _, err := cs.BatchV1().Jobs("default").Patch(ctx, "susp", "application/merge-patch+json", []byte(`{"spec":{"suspend":false}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		j = waitJob(t, cs, "susp", 15*time.Second, "resumed and complete", func(j *batchv1.Job) bool { return jobCond(j, batchv1.JobComplete) != nil })
		if c := jobCond(j, batchv1.JobSuspended); c.Status != corev1.ConditionFalse || c.Reason != "JobResumed" {
			t.Fatalf("suspended condition %+v", c)
		}
	})

	t.Run("ttl-and-deletion", func(t *testing.T) {
		one := int32(1)
		if _, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("ttl", func(j *batchv1.Job) { j.Spec.TTLSecondsAfterFinished = &one }), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, "job deleted after TTL with its pods", func() (bool, error) {
			_, err := cs.BatchV1().Jobs("default").Get(ctx, "ttl", metav1.GetOptions{})
			return apierrors.IsNotFound(err) && len(jobPods(t, cs, "ttl")) == 0, nil
		})
		// Deleting an active Job releases the tracking finalizers, so GC removes its pods.
		if _, err := cs.BatchV1().Jobs("default").Create(ctx, newJob("del", func(j *batchv1.Job) {
			j.Spec.Template.Spec.Containers[0].Image = "kwoi.invalid/never:1"
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 10*time.Second, "pod created", func() (bool, error) { return len(jobPods(t, cs, "del")) == 1, nil })
		bg := metav1.DeletePropagationBackground
		if err := cs.BatchV1().Jobs("default").Delete(ctx, "del", metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 10*time.Second, "pods gone", func() (bool, error) {
			pods := jobPods(t, cs, "del")
			if len(pods) > 0 {
				return false, fmt.Errorf("left: %s finalizers=%v", pods[0].Name, pods[0].Finalizers)
			}
			return true, nil
		})
	})
}
