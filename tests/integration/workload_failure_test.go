package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/cluster"
)

func setWorkload(t *testing.T, c *cluster.Cluster, w *cluster.WorkloadFaults) {
	t.Helper()
	if _, err := sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.Workload = w; return nil }); err != nil {
		t.Fatal(err)
	}
}

func podCondition(p *corev1.Pod, ct corev1.PodConditionType) *corev1.PodCondition {
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == ct {
			return &p.Status.Conditions[i]
		}
	}
	return nil
}

func nodeTaints(t *testing.T, cs *kubernetes.Clientset, name string) (string, *corev1.Node) {
	t.Helper()
	n, err := cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, tt := range n.Spec.Taints {
		s = append(s, tt.Key+":"+string(tt.Effect))
	}
	return strings.Join(s, ","), n
}

// TestNodeNotReady: a stopped kubelet makes the node Unknown and tainted, its pods NotReady;
// pods are evicted after their tolerationSeconds and replaced elsewhere; recovery reverses it.
func TestNodeNotReady(t *testing.T) {
	c, rc := newCluster(t, 3)
	cs, _ := clients(t, rc)
	eventually(t, 10*time.Second, "3 ready nodes", func() (bool, error) {
		l, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		return err == nil && len(l.Items) == 3 && len(l.Items[2].Status.Conditions) > 0, err
	})
	two := int64(2)
	d := newDeployment("web", 6)
	d.Spec.Template.Spec.Tolerations = []corev1.Toleration{{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists,
		Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &two}}
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// A pod bound to the failing node with the default 300 s toleration: NotReady, not evicted.
	pinned := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pinned"}, Spec: corev1.PodSpec{NodeName: "kwoi-node-2",
		Containers: []corev1.Container{{Name: "c", Image: "nginx:1"}}}}
	if _, err := cs.CoreV1().Pods("default").Create(ctx, pinned, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "deployment and pinned pod ready", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		p, err := cs.CoreV1().Pods("default").Get(ctx, "pinned", metav1.GetOptions{})
		return err == nil && deploymentAvailable(d) && podReady(p), err
	})
	if p, _ := cs.CoreV1().Pods("default").Get(ctx, "pinned", metav1.GetOptions{}); len(p.Spec.Tolerations) != 2 {
		t.Fatalf("default tolerations: %+v", p.Spec.Tolerations)
	}
	onNode2 := func() []corev1.Pod {
		l, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=kwoi-node-2"})
		if err != nil {
			t.Fatal(err)
		}
		return l.Items
	}
	before := len(onNode2())

	setWorkload(t, c, &cluster.WorkloadFaults{NotReadyNodes: 1})
	eventually(t, 5*time.Second, "node-2 unreachable", func() (bool, error) {
		taints, n := nodeTaints(t, cs, "kwoi-node-2")
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && (cond.Status != corev1.ConditionUnknown || cond.Reason != "NodeStatusUnknown") {
				return false, nil
			}
		}
		return taints == "node.kubernetes.io/unreachable:NoSchedule,node.kubernetes.io/unreachable:NoExecute", nil
	})
	if taints, _ := nodeTaints(t, cs, "kwoi-node-1"); taints != "" {
		t.Fatalf("healthy node tainted: %s", taints)
	}
	eventually(t, 5*time.Second, "pods on node-2 NotReady", func() (bool, error) {
		for _, p := range onNode2() {
			if c := podCondition(&p, corev1.PodReady); c == nil || c.Status != corev1.ConditionFalse {
				return false, nil
			}
		}
		return true, nil
	})
	if p, _ := cs.CoreV1().Pods("default").Get(ctx, "pinned", metav1.GetOptions{}); podCondition(p, corev1.ContainersReady).Status != corev1.ConditionTrue {
		t.Fatal("ContainersReady must stay True (only the lifecycle controller acted)")
	}
	// After 2 s the deployment's pods on node-2 are evicted (Terminating, no kubelet to finish
	// them) and replaced on healthy nodes; the pinned pod (300 s) stays.
	eventually(t, 10*time.Second, "evicted and replaced", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		if err != nil || !deploymentAvailable(d) {
			return false, err
		}
		for _, p := range onNode2() {
			if p.Name == "pinned" {
				if p.DeletionTimestamp != nil {
					return false, fmt.Errorf("pinned pod evicted before its 300 s toleration")
				}
				continue
			}
			dt := podCondition(&p, corev1.DisruptionTarget)
			if p.DeletionTimestamp == nil || dt == nil || dt.Reason != "DeletionByTaintManager" {
				return false, nil
			}
		}
		return true, nil
	})
	if before > 1 && len(onNode2()) != before {
		t.Fatalf("terminating pods on the unreachable node must stay until it is back: %d -> %d", before, len(onNode2()))
	}

	setWorkload(t, c, nil)
	eventually(t, 10*time.Second, "node-2 recovered, terminating pods gone, pinned ready", func() (bool, error) {
		taints, n := nodeTaints(t, cs, "kwoi-node-2")
		if taints != "" {
			return false, nil
		}
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status != corev1.ConditionTrue {
				return false, nil
			}
		}
		pods := onNode2()
		return len(pods) == 1 && pods[0].Name == "pinned" && podReady(&pods[0]), nil
	})

	// Full disruption: all nodes unreachable -> NoSchedule only, no evictions.
	setWorkload(t, c, &cluster.WorkloadFaults{NotReadyNodes: 3})
	eventually(t, 5*time.Second, "all nodes unreachable", func() (bool, error) {
		for _, name := range []string{"kwoi-node-0", "kwoi-node-1", "kwoi-node-2"} {
			if taints, _ := nodeTaints(t, cs, name); taints != "node.kubernetes.io/unreachable:NoSchedule" {
				return false, nil
			}
		}
		return true, nil
	})
	time.Sleep(3 * time.Second) // longer than the 2 s toleration
	l, _ := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
	for _, p := range l.Items {
		if p.DeletionTimestamp != nil {
			t.Fatalf("pod %s evicted during full disruption", p.Name)
		}
	}
	setWorkload(t, c, nil)
}

// TestImagePullAndProgressDeadline: pulls from a .invalid registry fail; the Deployment
// exceeds its progress deadline; fixing the image completes the rollout.
func TestImagePullAndProgressDeadline(t *testing.T) {
	c, rc := newCluster(t, 1)
	cs, _ := clients(t, rc)
	two := int32(2)
	d := newDeployment("broken", 2)
	d.Spec.ProgressDeadlineSeconds = &two
	d.Spec.Template.Spec.Containers[0].Image = "kwoi.invalid/missing:1"
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var reasons []string
	eventually(t, 10*time.Second, "pods in ErrImagePull, then ImagePullBackOff", func() (bool, error) {
		l, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=broken"})
		if err != nil || len(l.Items) != 2 {
			return false, err
		}
		for _, p := range l.Items {
			if p.Status.Phase != corev1.PodPending || len(p.Status.ContainerStatuses) != 1 || p.Status.ContainerStatuses[0].State.Waiting == nil {
				return false, nil
			}
			r := p.Status.ContainerStatuses[0].State.Waiting.Reason
			if len(reasons) == 0 || reasons[len(reasons)-1] != r {
				reasons = append(reasons, r)
			}
			if r != "ImagePullBackOff" {
				return false, nil
			}
			if c := podCondition(&p, corev1.PodReady); c.Reason != "ContainersNotReady" || c.Message != "containers with unready status: [app]" {
				return false, fmt.Errorf("ready condition %+v", c)
			}
		}
		return true, nil
	})
	if reasons[0] != "ErrImagePull" {
		t.Logf("first observed reason %v (ErrImagePull lasts 1 s and may be missed)", reasons)
	}
	eventually(t, 10*time.Second, "ProgressDeadlineExceeded", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "broken", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		for _, cond := range d.Status.Conditions {
			if cond.Type == appsv1.DeploymentProgressing {
				return cond.Status == corev1.ConditionFalse && cond.Reason == "ProgressDeadlineExceeded", nil
			}
		}
		return false, nil
	})

	// A pattern from the cluster's workload settings fails the "fixed" image too; clearing
	// it lets the rollout complete.
	setWorkload(t, c, &cluster.WorkloadFaults{FailingImages: []string{"nginx:1.99"}})
	patch := `{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"nginx:1.99"}]}}}}`
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "broken", "application/strategic-merge-patch+json", []byte(patch), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if d, _ := cs.AppsV1().Deployments("default").Get(ctx, "broken", metav1.GetOptions{}); deploymentAvailable(d) {
		t.Fatal("rollout completed although nginx:1.99 fails to pull")
	}
	setWorkload(t, c, nil)
	patch = `{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"nginx:1.27"}]}}}}`
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "broken", "application/strategic-merge-patch+json", []byte(patch), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, "rollout completes with a pullable image", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "broken", metav1.GetOptions{})
		return err == nil && deploymentAvailable(d), err
	})
}

func podReady(p *corev1.Pod) bool {
	c := podCondition(p, corev1.PodReady)
	return c != nil && c.Status == corev1.ConditionTrue
}
