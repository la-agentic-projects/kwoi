package integration

import (
	"fmt"
	"os"
	"sort"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/lifecycle"
)

func loadRules(t *testing.T, file string) []lifecycle.Rule {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := lifecycle.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// podShape is the observable pod status without times, addresses and per-pod IDs.
func podShape(p *corev1.Pod) string {
	s := fmt.Sprintf("phase=%s hostIP=%v podIP=%v podIPs=%d startTime=%v", p.Status.Phase, p.Status.HostIP != "", p.Status.PodIP != "",
		len(p.Status.PodIPs), p.Status.StartTime != nil)
	for _, c := range p.Status.Conditions {
		s += fmt.Sprintf(" cond(%s=%s %q %q time=%v)", c.Type, c.Status, c.Reason, c.Message, !c.LastTransitionTime.IsZero())
	}
	for _, c := range p.Status.ContainerStatuses {
		state := ""
		switch {
		case c.State.Running != nil:
			state = fmt.Sprintf("running(%v)", !c.State.Running.StartedAt.IsZero())
		case c.State.Terminated != nil:
			t := c.State.Terminated
			state = fmt.Sprintf("terminated(%d %s %v %v)", t.ExitCode, t.Reason, t.ContainerID == c.ContainerID, !t.FinishedAt.IsZero())
		case c.State.Waiting != nil:
			state = "waiting(" + c.State.Waiting.Reason + ")"
		}
		s += fmt.Sprintf(" container(%s image=%s imageID=%s id=%v ready=%v started=%v restarts=%d %s)", c.Name, c.Image, c.ImageID,
			c.ContainerID != "", c.Ready, c.Started != nil && *c.Started, c.RestartCount, state)
	}
	return s
}

func podsOf(t *testing.T, cs *kubernetes.Clientset, selector string) []corev1.Pod {
	t.Helper()
	l, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(l.Items, func(i, j int) bool { return l.Items[i].Name < l.Items[j].Name })
	return l.Items
}

// runWorkloads creates a Deployment and a Job, waits until both finished their rollout,
// scales the Deployment down and returns the observable pod states.
func runWorkloads(t *testing.T, rc *rest.Config) (deploy, job []string, dstatus appsv1.DeploymentStatus) {
	t.Helper()
	cs, _ := clients(t, rc)
	d := newDeployment("web", 3)
	d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers, corev1.Container{Name: "sidecar", Image: "busybox:1.36"})
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "deployment available", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		dstatus = d.Status
		return d.Status.AvailableReplicas == 3 && d.Status.UpdatedReplicas == 3 && d.Status.ObservedGeneration == d.Generation, fmt.Errorf("%+v", d.Status)
	})
	for _, p := range podsOf(t, cs, "app=web") {
		deploy = append(deploy, podShape(&p))
	}
	one := int32(1)
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "once"}, Spec: batchv1.JobSpec{Completions: &one, Template: corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "c", Image: "busybox:1.36"}}}}}}
	if _, err := cs.BatchV1().Jobs("default").Create(ctx, j, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "job complete", func() (bool, error) {
		j, err := cs.BatchV1().Jobs("default").Get(ctx, "once", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return j.Status.Succeeded == 1 && j.Status.CompletionTime != nil, fmt.Errorf("%+v", j.Status)
	})
	for _, p := range podsOf(t, cs, "batch.kubernetes.io/job-name=once") {
		job = append(job, podShape(&p))
	}
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "pods of the scaled-down deployment deleted", func() (bool, error) {
		n := len(podsOf(t, cs, "app=web"))
		return n == 1, fmt.Errorf("%d pods", n)
	})
	return deploy, job, dstatus
}

func TestLifecycleRules(t *testing.T) {
	t.Run("pod-rules-reproduce-built-in-lifecycle", func(t *testing.T) {
		_, rcBuiltIn := newCluster(t, 2)
		withRules, rcRules := newCluster(t, 2)
		if _, err := sim.Clusters.Update(withRules.Name, func(cfg *cluster.Config) error {
			cfg.LifecycleRules = loadRules(t, "../../examples/lifecycle-rules.yaml")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !withRules.Rules().HasPodRules() {
			t.Fatal("pod rules not active")
		}
		d1, j1, s1 := runWorkloads(t, rcBuiltIn)
		d2, j2, s2 := runWorkloads(t, rcRules)
		for i := range d1 {
			if d1[i] != d2[i] {
				t.Errorf("deployment pod %d differs:\n built-in: %s\n rules:    %s", i, d1[i], d2[i])
			}
		}
		if fmt.Sprint(j1) != fmt.Sprint(j2) {
			t.Errorf("job pod differs:\n built-in: %v\n rules:    %v", j1, j2)
		}
		s1.Conditions, s2.Conditions = nil, nil
		if fmt.Sprintf("%+v", s1) != fmt.Sprintf("%+v", s2) {
			t.Errorf("deployment status differs: %+v vs %+v", s1, s2)
		}
		t.Logf("deployment pod: %s", d2[0])
		t.Logf("job pod: %s", j2[0])
	})

	t.Run("pod-rules-replace-the-simulated-kubelet", func(t *testing.T) {
		// Only the pod-start rule: pods run but never become ready, so the built-in kubelet is
		// really off (the comparison above is not the built-in simulation running twice).
		c, rc := newCluster(t, 1)
		rules := loadRules(t, "../../examples/lifecycle-rules.yaml")[:1]
		if _, err := sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.LifecycleRules = rules; return nil }); err != nil {
			t.Fatal(err)
		}
		cs, _ := clients(t, rc)
		if _, err := cs.AppsV1().Deployments("default").Create(ctx, newDeployment("stuck", 1), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 10*time.Second, "pod running", func() (bool, error) {
			p := podsOf(t, cs, "app=stuck")
			return len(p) == 1 && p[0].Status.Phase == corev1.PodRunning, fmt.Errorf("%d pods", len(p))
		})
		time.Sleep(1500 * time.Millisecond)
		if p := podsOf(t, cs, "app=stuck")[0]; podReady(&p) {
			t.Fatalf("pod became ready without a rule: %s", podShape(&p))
		}
	})

	t.Run("custom-resource-ready-after-delay", func(t *testing.T) {
		c, rc := newCluster(t, 0)
		_, dc := clients(t, rc)
		installCRD(t, dc, widgetCRD)
		ac, err := adminclient.New(sim.Server.URL(), sim.Server.CA.CertPEM, sim.Server.AdminToken())
		if err != nil {
			t.Fatal(err)
		}
		// A widget created before the rule exists is picked up when the rule is added.
		if _, err := dc.Resource(widgetGVR).Namespace("default").Create(ctx, widget("early", 1), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		rules, err := lifecycle.Parse([]byte(`
apiVersion: simulation.kwoi.dev/v1alpha1
kind: LifecycleRule
metadata: {name: widget-ready}
spec:
  resourceRef: {apiGroup: example.com/v1, kind: Widget}
  selector:
    matchLabels: {tier: a}
    matchExpressions:
    - {key: .status.phase, operator: DoesNotExist}
  delay: {durationMilliseconds: 600}
  next:
    statusTemplate: |
      phase: Ready
      observedSize: {{ .spec.size }}
    finalizers:
      add: [{value: example.com/cleanup}]
`))
		if err != nil {
			t.Fatal(err)
		}
		info, err := ac.UpdateCluster(c.Name, apiserver.ClusterSpec{LifecycleRules: &rules})
		if err != nil || len(info.Config.LifecycleRules) != 1 {
			t.Fatalf("%v %+v", err, info.Config.LifecycleRules)
		}
		phase := func(name string) (string, *unstructured.Unstructured) {
			u, err := dc.Resource(widgetGVR).Namespace("default").Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			p, _, _ := unstructured.NestedString(u.Object, "status", "phase")
			return p, u
		}
		start := time.Now()
		if _, err := dc.Resource(widgetGVR).Namespace("default").Create(ctx, widget("w", 7), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if p, _ := phase("w"); p != "" {
			t.Fatalf("phase %q right after create", p)
		}
		var u *unstructured.Unstructured
		eventually(t, 10*time.Second, "widget Ready", func() (bool, error) {
			var p string
			p, u = phase("w")
			return p == "Ready", fmt.Errorf("phase %q", p)
		})
		if took := time.Since(start); took < 600*time.Millisecond {
			t.Fatalf("Ready after %v, before the 600ms delay", took)
		}
		if size, _, _ := unstructured.NestedInt64(u.Object, "status", "observedSize"); size != 7 || len(u.GetFinalizers()) != 1 {
			t.Fatalf("status %v finalizers %v", u.Object["status"], u.GetFinalizers())
		}
		eventually(t, 10*time.Second, "existing widget Ready", func() (bool, error) {
			p, _ := phase("early")
			return p == "Ready", fmt.Errorf("phase %q", p)
		})
		// Unselected objects (label) are left alone.
		other := widget("other", 1)
		other.SetLabels(map[string]string{"tier": "b"})
		if _, err := dc.Resource(widgetGVR).Namespace("default").Create(ctx, other, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if p, _ := phase("other"); p != "" {
			t.Fatalf("unselected widget got phase %q", p)
		}
		// Removing the rules stops the behavior; the queue drains.
		empty := []lifecycle.Rule{}
		if info, err := ac.UpdateCluster(c.Name, apiserver.ClusterSpec{LifecycleRules: &empty}); err != nil || info.Config.LifecycleRules != nil {
			t.Fatalf("%v %+v", err, info.Config.LifecycleRules)
		}
		if c.Rules() != nil {
			t.Fatal("rules still active")
		}
		if _, err := dc.Resource(widgetGVR).Namespace("default").Create(ctx, widget("late", 1), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if p, _ := phase("late"); p != "" {
			t.Fatalf("phase %q without rules", p)
		}
	})

	t.Run("invalid-rules-rejected", func(t *testing.T) {
		c, _ := newCluster(t, 0)
		ac, err := adminclient.New(sim.Server.URL(), sim.Server.CA.CertPEM, sim.Server.AdminToken())
		if err != nil {
			t.Fatal(err)
		}
		bad := []lifecycle.Rule{{Name: "x", Spec: lifecycle.Spec{ResourceRef: lifecycle.ResourceRef{Kind: "Pod"}}}}
		if _, err := ac.UpdateCluster(c.Name, apiserver.ClusterSpec{LifecycleRules: &bad}); err == nil {
			t.Fatal("rule without transition accepted")
		}
	})
}
