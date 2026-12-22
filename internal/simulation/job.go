package simulation

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"kwoi.dev/kwoi/internal/registry"
)

// Job simulation (task 25), modelled on kube-controller-manager v1.37 as observed on kind:
// pods carry the batch.kubernetes.io/job-tracking finalizer; finished pods are first recorded
// in status.uncountedTerminatedPods, then their finalizer is removed, then they are counted.
// Pods owned by a Job finish after Config.JobPodDuration (simulated workload).

const (
	jobTrackingFinalizer   = "batch.kubernetes.io/job-tracking"
	jobCompletionIndexKey  = "batch.kubernetes.io/job-completion-index"
	jobCompletionIndexEnv  = "JOB_COMPLETION_INDEX"
	jobReasonCompletions   = "CompletionsReached"
	jobMsgCompletions      = "Reached expected number of succeeded pods"
	jobReasonBackoff       = "BackoffLimitExceeded"
	jobMsgBackoff          = "Job has reached the specified backoff limit"
	jobReasonDeadline      = "DeadlineExceeded"
	jobMsgDeadline         = "Job was active longer than specified deadline"
	jobInitialBackoff      = 10 * time.Second
	jobMaxBackoff          = 10 * time.Minute // MaxJobPodFailureBackOff
	jobConditionSuspended  = batchv1.JobSuspended
	jobReasonSuspended     = "JobSuspended"
	jobReasonResumed       = "JobResumed"
	jobConditionSuccessMet = batchv1.JobSuccessCriteriaMet
)

func jobOf(p *corev1.Pod) *metav1.OwnerReference {
	if ref := metav1.GetControllerOf(p); ref != nil && ref.Kind == "Job" && strings.HasPrefix(ref.APIVersion, "batch/") {
		return ref
	}
	return nil
}

func jobCondition(st *batchv1.JobStatus, t batchv1.JobConditionType) *batchv1.JobCondition {
	for i := range st.Conditions {
		if st.Conditions[i].Type == t {
			return &st.Conditions[i]
		}
	}
	return nil
}

func jobConditionTrue(st *batchv1.JobStatus, t batchv1.JobConditionType) bool {
	c := jobCondition(st, t)
	return c != nil && c.Status == corev1.ConditionTrue
}

// setJobCondition is the Job controller's ensureJobConditionStatus: a changed condition is
// replaced (both times now); an absent condition is only added when it is not False.
func setJobCondition(st *batchv1.JobStatus, t batchv1.JobConditionType, s corev1.ConditionStatus, reason, msg string, now metav1.Time) {
	if c := jobCondition(st, t); c != nil {
		if c.Status != s || c.Reason != reason || c.Message != msg {
			*c = batchv1.JobCondition{Type: t, Status: s, Reason: reason, Message: msg, LastProbeTime: now, LastTransitionTime: now}
		}
		return
	}
	if s == corev1.ConditionFalse {
		return
	}
	st.Conditions = append(st.Conditions, batchv1.JobCondition{Type: t, Status: s, Reason: reason, Message: msg, LastProbeTime: now, LastTransitionTime: now})
}

func jobFinished(st *batchv1.JobStatus) bool {
	return jobConditionTrue(st, batchv1.JobComplete) || jobConditionTrue(st, batchv1.JobFailed)
}

// podFinishedForJob reports whether a pod counts as succeeded or failed (deleted pods that did
// not succeed count as failed).
// With podReplacementPolicy Failed, deleted pods count only once they reach phase Failed.
func podFinishedForJob(p *corev1.Pod, onlyFailed bool) (finished, succeeded bool) {
	switch {
	case p.Status.Phase == corev1.PodSucceeded:
		return true, true
	case p.Status.Phase == corev1.PodFailed:
		return true, false
	case p.DeletionTimestamp != nil && !onlyFailed:
		return true, false
	}
	return false, false
}

func onlyReplaceFailed(job *batchv1.Job) bool {
	return job.Spec.PodReplacementPolicy != nil && *job.Spec.PodReplacementPolicy == batchv1.Failed
}

func completionIndex(p *corev1.Pod) int {
	v, ok := p.Annotations[jobCompletionIndexKey]
	if !ok {
		return -1
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		return -1
	}
	return i
}

// parseIndexes parses "0,2-4" into a sorted set.
func parseIndexes(s string) map[int]bool {
	out := map[int]bool{}
	for _, part := range strings.Split(s, ",") {
		if part == "" {
			continue
		}
		a, b, isRange := strings.Cut(part, "-")
		lo, err1 := strconv.Atoi(a)
		hi := lo
		var err2 error
		if isRange {
			hi, err2 = strconv.Atoi(b)
		}
		if err1 != nil || err2 != nil {
			continue
		}
		for i := lo; i <= hi; i++ {
			out[i] = true
		}
	}
	return out
}

// formatIndexes renders a set as "0,2-4" like the Job controller.
func formatIndexes(set map[int]bool) string {
	idx := make([]int, 0, len(set))
	for i := range set {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	var parts []string
	for i := 0; i < len(idx); {
		j := i
		for j+1 < len(idx) && idx[j+1] == idx[j]+1 {
			j++
		}
		switch j - i {
		case 0:
			parts = append(parts, strconv.Itoa(idx[i]))
		case 1: // like the Job controller: two adjacent indexes are not a range
			parts = append(parts, strconv.Itoa(idx[i]), strconv.Itoa(idx[j]))
		default:
			parts = append(parts, fmt.Sprintf("%d-%d", idx[i], idx[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

func jobBackoff(failures int32) time.Duration {
	if failures <= 0 {
		return 0
	}
	d := jobInitialBackoff << min(failures-1, 10)
	return min(d, jobMaxBackoff)
}

type jobPods struct {
	active, terminating, finished []*corev1.Pod
	ready                         int32
	lastFailure                   time.Time
}

func (e *Engine) listJobPods(k key, uid types.UID, onlyFailed bool) (*jobPods, error) {
	out := &jobPods{}
	for _, ref := range k.c.Store.Dependents(uid) {
		if ref.Resource != e.pods.ID {
			continue
		}
		o, err := k.c.Store.Get(e.pods.ID, ref.Namespace, ref.Name)
		if err != nil {
			continue
		}
		obj, err := registry.DecodeStored(e.pods, o)
		if err != nil {
			return nil, err
		}
		p := obj.(*corev1.Pod)
		if r := jobOf(p); r == nil || r.UID != uid {
			continue
		}
		finished, succeeded := podFinishedForJob(p, onlyFailed)
		switch {
		case p.DeletionTimestamp != nil && onlyFailed && !finished:
			out.terminating = append(out.terminating, p)
		case finished:
			out.finished = append(out.finished, p)
			if !succeeded {
				t := failureTime(p)
				if t.After(out.lastFailure) {
					out.lastFailure = t
				}
			}
			if p.DeletionTimestamp != nil && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
				out.terminating = append(out.terminating, p)
			}
		default:
			out.active = append(out.active, p)
			if podReady(p) {
				out.ready++
			}
		}
	}
	return out, nil
}

func failureTime(p *corev1.Pod) time.Time {
	var t time.Time
	for _, cs := range p.Status.ContainerStatuses {
		if term := cs.State.Terminated; term != nil && term.FinishedAt.After(t) {
			t = term.FinishedAt.Time
		}
	}
	if t.IsZero() && p.DeletionTimestamp != nil {
		t = p.DeletionTimestamp.Time
	}
	return t
}

// syncJob reconciles one Job: pod accounting, failure/success conditions, pod creation, TTL.
func (e *Engine) syncJob(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.jobs.ID, k.ns, k.name)
	var job *batchv1.Job
	if err == nil {
		obj, err := registry.DecodeStored(e.jobs, o)
		if err != nil {
			return err
		}
		job = obj.(*batchv1.Job)
	}
	if job == nil || (k.uid != "" && job.UID != k.uid) || job.DeletionTimestamp != nil {
		// Job gone or being deleted: release the pods' tracking finalizers.
		uid := k.uid
		if job != nil && uid == "" {
			uid = job.UID
		}
		if uid == "" {
			return nil
		}
		pods, err := e.listJobPods(k, uid, false)
		if err != nil {
			return err
		}
		for _, p := range slices.Concat(pods.active, pods.finished) {
			if err := e.removeJobFinalizer(k, p); err != nil {
				return err
			}
		}
		return nil
	}
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	st := *job.Status.DeepCopy()
	if st.UncountedTerminatedPods == nil {
		st.UncountedTerminatedPods = &batchv1.UncountedTerminatedPods{}
	}
	pods, err := e.listJobPods(k, job.UID, onlyReplaceFailed(job))
	if err != nil {
		return err
	}
	indexed := job.Spec.CompletionMode != nil && *job.Spec.CompletionMode == batchv1.IndexedCompletion

	// 1. Record finished pods that still carry the tracking finalizer as uncounted.
	unc := st.UncountedTerminatedPods
	var release []*corev1.Pod
	for _, p := range pods.finished {
		if !slices.Contains(p.Finalizers, jobTrackingFinalizer) {
			continue
		}
		if !slices.Contains(unc.Succeeded, p.UID) && !slices.Contains(unc.Failed, p.UID) {
			if _, succeeded := podFinishedForJob(p, onlyReplaceFailed(job)); succeeded {
				unc.Succeeded = append(unc.Succeeded, p.UID)
			} else {
				unc.Failed = append(unc.Failed, p.UID)
			}
		}
		release = append(release, p)
	}
	if len(release) > 0 {
		if err := e.writeJobStatus(k, job, st); err != nil {
			return err
		}
		// 2. Remove their finalizers; 3. the next sync moves them into the counts.
		for _, p := range release {
			if err := e.removeJobFinalizer(k, p); err != nil {
				return err
			}
		}
		e.add(key{c: k.c, kind: ctrlJob, ns: k.ns, name: k.name})
		return nil
	}
	// 3. Count uncounted pods whose finalizer is gone.
	byUID := map[types.UID]*corev1.Pod{}
	for _, p := range pods.finished {
		byUID[p.UID] = p
	}
	completed := parseIndexes(st.CompletedIndexes)
	for _, uid := range unc.Succeeded {
		st.Succeeded++
		if p := byUID[uid]; p != nil && indexed {
			if i := completionIndex(p); i >= 0 {
				completed[i] = true
			}
		}
	}
	st.Failed += int32(len(unc.Failed))
	unc.Succeeded, unc.Failed = nil, nil
	if indexed {
		st.CompletedIndexes = formatIndexes(completed)
	}

	finished := jobFinished(&st)
	suspended := job.Spec.Suspend != nil && *job.Spec.Suspend
	var wait time.Duration
	after := func(d time.Duration) {
		if d > 0 && (wait == 0 || d < wait) {
			wait = d
		}
	}
	if !finished {
		// Suspend / resume.
		switch {
		case suspended && !jobConditionTrue(&st, jobConditionSuspended):
			setJobCondition(&st, jobConditionSuspended, corev1.ConditionTrue, jobReasonSuspended, "Job suspended", now)
			st.StartTime = nil
		case !suspended && jobConditionTrue(&st, jobConditionSuspended):
			setJobCondition(&st, jobConditionSuspended, corev1.ConditionFalse, jobReasonResumed, "Job resumed", now)
			st.StartTime = &now // the active deadline counts from the resume
		}
		if !suspended && st.StartTime == nil {
			st.StartTime = &now
		}
		// Failure: backoff limit or active deadline.
		if !jobConditionTrue(&st, batchv1.JobFailureTarget) && !jobConditionTrue(&st, jobConditionSuccessMet) {
			switch {
			case job.Spec.BackoffLimit != nil && st.Failed > *job.Spec.BackoffLimit:
				setJobCondition(&st, batchv1.JobFailureTarget, corev1.ConditionTrue, jobReasonBackoff, jobMsgBackoff, now)
			case job.Spec.ActiveDeadlineSeconds != nil && st.StartTime != nil && !suspended:
				deadline := st.StartTime.Add(time.Duration(*job.Spec.ActiveDeadlineSeconds) * time.Second)
				if !now.Time.Before(deadline) {
					setJobCondition(&st, batchv1.JobFailureTarget, corev1.ConditionTrue, jobReasonDeadline, jobMsgDeadline, now)
				} else {
					after(time.Until(deadline))
				}
			}
		}
		// Success.
		if !jobConditionTrue(&st, batchv1.JobFailureTarget) && !jobConditionTrue(&st, jobConditionSuccessMet) {
			success := false
			switch {
			case indexed && job.Spec.Completions != nil:
				success = int32(len(completed)) >= *job.Spec.Completions
			case job.Spec.Completions != nil:
				success = st.Succeeded >= *job.Spec.Completions
			default:
				success = st.Succeeded > 0 && len(pods.active) == 0
			}
			if success {
				setJobCondition(&st, jobConditionSuccessMet, corev1.ConditionTrue, jobReasonCompletions, jobMsgCompletions, now)
			}
		}
		target := jobCondition(&st, batchv1.JobFailureTarget)
		success := jobConditionTrue(&st, jobConditionSuccessMet)
		ending := (target != nil && target.Status == corev1.ConditionTrue) || success
		if ending || suspended {
			for _, p := range pods.active {
				if _, _, err := e.reg.Delete(cs, e.pods, p.Namespace, p.Name, registry.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &p.UID}}); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
					return err
				}
			}
			if ending && len(pods.active) == 0 && len(pods.terminating) == 0 {
				if success {
					setJobCondition(&st, batchv1.JobComplete, corev1.ConditionTrue, jobReasonCompletions, jobMsgCompletions, now)
					st.CompletionTime = &now
				} else {
					setJobCondition(&st, batchv1.JobFailed, corev1.ConditionTrue, target.Reason, target.Message, now)
				}
			}
		} else if err := e.createJobPods(k, job, pods, &st, completed, indexed, after); err != nil {
			return err
		}
	}
	st.Active = int32(len(pods.active))
	st.Ready = &pods.ready
	terminating := int32(len(pods.terminating))
	st.Terminating = &terminating
	if jobFinished(&st) {
		st.Active, *st.Ready = 0, 0
		after(e.jobTTL(k, job, &st))
	}
	if err := e.writeJobStatus(k, job, st); err != nil {
		return err
	}
	if wait > 0 {
		e.addAfter(key{c: k.c, kind: ctrlJob, ns: k.ns, name: k.name}, wait)
	}
	return nil
}

// createJobPods starts pods up to parallelism, after the failure back-off.
func (e *Engine) createJobPods(k key, job *batchv1.Job, pods *jobPods, st *batchv1.JobStatus, completed map[int]bool, indexed bool, after func(time.Duration)) error {
	parallelism := int32(1)
	if job.Spec.Parallelism != nil {
		parallelism = *job.Spec.Parallelism
	}
	want := parallelism
	if job.Spec.Completions != nil && !indexed {
		want = min(want, *job.Spec.Completions-st.Succeeded)
	}
	active := int32(len(pods.active))
	if onlyReplaceFailed(job) {
		active += int32(len(pods.terminating))
	}
	need := want - active
	if need <= 0 {
		return nil
	}
	if b := jobBackoff(st.Failed); b > 0 && !pods.lastFailure.IsZero() {
		if until := time.Until(pods.lastFailure.Add(b)); until > 0 {
			after(until)
			return nil
		}
	}
	var indexes []int
	if indexed {
		busy := map[int]bool{}
		for _, p := range pods.active {
			busy[completionIndex(p)] = true
		}
		total := int(parallelism)
		if job.Spec.Completions != nil {
			total = int(*job.Spec.Completions)
		}
		for i := 0; i < total && int32(len(indexes)) < need; i++ {
			if !completed[i] && !busy[i] {
				indexes = append(indexes, i)
			}
		}
	} else {
		for range need {
			indexes = append(indexes, -1)
		}
	}
	for _, idx := range indexes {
		if _, err := e.reg.Create(k.c.Store, e.pods, e.jobPod(job, idx), registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil {
			return err
		}
	}
	return nil
}

// jobPod builds a pod from the Job template, like the Job controller.
func (e *Engine) jobPod(job *batchv1.Job, idx int) *corev1.Pod {
	t := true
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       job.Namespace,
			GenerateName:    job.Name + "-",
			Labels:          map[string]string{},
			Annotations:     map[string]string{},
			Finalizers:      []string{jobTrackingFinalizer},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID, Controller: &t, BlockOwnerDeletion: &t}},
		},
		Spec: *job.Spec.Template.Spec.DeepCopy(),
	}
	for k, v := range job.Spec.Template.Labels {
		p.Labels[k] = v
	}
	for k, v := range job.Spec.Template.Annotations {
		p.Annotations[k] = v
	}
	if idx >= 0 {
		s := strconv.Itoa(idx)
		p.GenerateName = fmt.Sprintf("%s-%d-", job.Name, idx)
		p.Labels[jobCompletionIndexKey] = s
		p.Annotations[jobCompletionIndexKey] = s
		if p.Spec.Hostname == "" {
			p.Spec.Hostname = fmt.Sprintf("%s-%d", job.Name, idx)
		}
		env := corev1.EnvVar{Name: jobCompletionIndexEnv, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
			APIVersion: "v1", FieldPath: fmt.Sprintf("metadata.labels['%s']", jobCompletionIndexKey)}}}
		for i := range p.Spec.InitContainers {
			p.Spec.InitContainers[i].Env = append(p.Spec.InitContainers[i].Env, env)
		}
		for i := range p.Spec.Containers {
			p.Spec.Containers[i].Env = append(p.Spec.Containers[i].Env, env)
		}
	}
	if len(p.Annotations) == 0 {
		p.Annotations = nil
	}
	return p
}

func (e *Engine) removeJobFinalizer(k key, p *corev1.Pod) error {
	if !slices.Contains(p.Finalizers, jobTrackingFinalizer) {
		return nil
	}
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.pods, p.Namespace, p.Name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
		cp := cur.(*corev1.Pod)
		if cp.UID != p.UID {
			return cp, nil
		}
		cp.Finalizers = slices.DeleteFunc(cp.Finalizers, func(f string) bool { return f == jobTrackingFinalizer })
		if len(cp.Finalizers) == 0 {
			cp.Finalizers = nil
		}
		return cp, nil
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// jobTTL deletes a finished Job after ttlSecondsAfterFinished; it returns the remaining wait.
func (e *Engine) jobTTL(k key, job *batchv1.Job, st *batchv1.JobStatus) time.Duration {
	if job.Spec.TTLSecondsAfterFinished == nil {
		return 0
	}
	var finishedAt time.Time
	if c := jobCondition(st, batchv1.JobComplete); c != nil && c.Status == corev1.ConditionTrue {
		finishedAt = c.LastTransitionTime.Time
	}
	if c := jobCondition(st, batchv1.JobFailed); c != nil && c.Status == corev1.ConditionTrue {
		finishedAt = c.LastTransitionTime.Time
	}
	if st.CompletionTime != nil && st.CompletionTime.After(finishedAt) {
		finishedAt = st.CompletionTime.Time
	}
	left := time.Until(finishedAt.Add(time.Duration(*job.Spec.TTLSecondsAfterFinished) * time.Second))
	if left > 0 {
		return left
	}
	bg := metav1.DeletePropagationBackground
	_, _, _ = e.reg.Delete(k.c.Store, e.jobs, job.Namespace, job.Name, registry.DeleteOptions{PropagationPolicy: &bg, Preconditions: &metav1.Preconditions{UID: &job.UID}})
	return 0
}

func (e *Engine) writeJobStatus(k key, job *batchv1.Job, st batchv1.JobStatus) error {
	if equalJobStatus(&st, &job.Status) {
		return nil
	}
	_, err := e.reg.GuaranteedUpdate(k.c.Store, e.jobs, job.Namespace, job.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		j := cur.(*batchv1.Job)
		if j.UID != job.UID {
			return j, nil
		}
		j.Status = st
		return j, nil
	})
	if err == nil {
		job.Status = st
	}
	return err
}

func equalJobStatus(a, b *batchv1.JobStatus) bool {
	return apiequality.Semantic.DeepEqual(a, b)
}

// completeJobPod finishes a running pod of a Job: phase Succeeded, container Completed.
func completeJobPod(p *corev1.Pod, now metav1.Time) {
	p.Status.Phase = corev1.PodSucceeded
	for i := range p.Status.ContainerStatuses {
		c := &p.Status.ContainerStatuses[i]
		started := now
		if c.State.Running != nil {
			started = c.State.Running.StartedAt
		}
		f := false
		c.State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed", StartedAt: started, FinishedAt: now, ContainerID: c.ContainerID}}
		c.Ready, c.Started = false, &f
	}
	terminalConditions(p, "PodCompleted", now)
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == corev1.PodInitialized {
			p.Status.Conditions[i].Reason = "PodCompleted"
		}
	}
}

// terminalConditions sets the conditions of a pod whose containers have all terminated.
func terminalConditions(p *corev1.Pod, reason string, now metav1.Time) {
	setCondition(p, corev1.PodReadyToStartContainers, corev1.ConditionFalse, "PodSandboxNotReady", now)
	setCondition(p, corev1.ContainersReady, corev1.ConditionFalse, reason, now)
	setCondition(p, corev1.PodReady, corev1.ConditionFalse, reason, now)
	for i := range p.Status.Conditions {
		c := &p.Status.Conditions[i]
		switch c.Type {
		case corev1.PodReadyToStartContainers:
			c.Message = "pod sandbox is not ready"
		case corev1.ContainersReady, corev1.PodReady:
			c.Message = ""
		}
	}
}
