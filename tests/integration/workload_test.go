package integration

import (
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func deploymentAvailable(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	return d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedReplicas == want &&
		d.Status.Replicas == want && d.Status.AvailableReplicas == want && d.Status.ReadyReplicas == want
}

func TestWorkloadDeploymentLifecycle(t *testing.T) {
	_, rc := newCluster(t, 3)
	cs, _ := clients(t, rc)
	d, err := cs.AppsV1().Deployments("default").Create(ctx, newDeployment("web", 3), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "deployment available", func() (bool, error) {
		d, err = cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		return err == nil && deploymentAvailable(d), err
	})
	var progressing bool
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Reason == "NewReplicaSetAvailable" {
			progressing = true
		}
	}
	if !progressing {
		t.Fatalf("conditions: %+v", d.Status.Conditions)
	}
	pods, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=web"})
	if err != nil || len(pods.Items) != 3 {
		t.Fatalf("pods: %v %d", err, len(pods.Items))
	}
	for _, p := range pods.Items {
		if p.Status.Phase != corev1.PodRunning || p.Spec.NodeName == "" || p.Status.PodIP == "" || p.Status.HostIP == "" || p.Status.StartTime == nil {
			t.Fatalf("pod status incomplete: %+v", p.Status)
		}
		ready := false
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		if !ready || len(p.Status.ContainerStatuses) != 1 || !p.Status.ContainerStatuses[0].Ready {
			t.Fatalf("pod not ready: %+v", p.Status)
		}
		if len(p.OwnerReferences) != 1 || p.OwnerReferences[0].Kind != "ReplicaSet" {
			t.Fatalf("owner refs: %+v", p.OwnerReferences)
		}
	}
	// Field selector on spec.nodeName works for scheduled pods.
	byNode, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + pods.Items[0].Spec.NodeName})
	if err != nil || len(byNode.Items) == 0 {
		t.Fatalf("nodeName field selector: %v", err)
	}

	// Scale up and down.
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":5}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "scaled to 5", func() (bool, error) {
		d, err = cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		return err == nil && deploymentAvailable(d) && d.Status.Replicas == 5, err
	})
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "web", types.MergePatchType, []byte(`{"spec":{"replicas":2}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "scaled to 2", func() (bool, error) {
		d, err = cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		if err != nil || !deploymentAvailable(d) {
			return false, err
		}
		pods, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=web"})
		return err == nil && len(pods.Items) == 2, err
	})

	// Rolling update to a new image.
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "web", types.StrategicMergePatchType,
		[]byte(`{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"nginx:2"}]}}}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, "rollout complete", func() (bool, error) {
		d, err = cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
		if err != nil || !deploymentAvailable(d) {
			return false, err
		}
		pods, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=web"})
		if err != nil || len(pods.Items) != 2 {
			return false, err
		}
		for _, p := range pods.Items {
			if p.Spec.Containers[0].Image != "nginx:2" {
				return false, nil
			}
		}
		return true, nil
	})
	if d.Annotations["deployment.kubernetes.io/revision"] != "2" {
		t.Fatalf("revision annotation: %v", d.Annotations)
	}
	rss, _ := cs.AppsV1().ReplicaSets("default").List(ctx, metav1.ListOptions{})
	if len(rss.Items) != 2 {
		t.Fatalf("expected new and old ReplicaSet, got %d", len(rss.Items))
	}

	// Cascading deletion (background) removes ReplicaSets and pods.
	if err := cs.AppsV1().Deployments("default").Delete(ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "owned objects deleted", func() (bool, error) {
		rss, err := cs.AppsV1().ReplicaSets("default").List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		pods, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
		return len(rss.Items) == 0 && len(pods.Items) == 0, err
	})
}

func TestWorkloadDeletionPropagation(t *testing.T) {
	_, rc := newCluster(t, 1)
	cs, _ := clients(t, rc)
	for _, name := range []string{"orphan", "fg"} {
		if _, err := cs.AppsV1().Deployments("default").Create(ctx, newDeployment(name, 1), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, 10*time.Second, "both available", func() (bool, error) {
		l, err := cs.AppsV1().Deployments("default").List(ctx, metav1.ListOptions{})
		if err != nil || len(l.Items) != 2 {
			return false, err
		}
		return deploymentAvailable(&l.Items[0]) && deploymentAvailable(&l.Items[1]), nil
	})
	orphan := metav1.DeletePropagationOrphan
	if err := cs.AppsV1().Deployments("default").Delete(ctx, "orphan", metav1.DeleteOptions{PropagationPolicy: &orphan}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "orphaned RS keeps running without owner", func() (bool, error) {
		_, err := cs.AppsV1().Deployments("default").Get(ctx, "orphan", metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			return false, err
		}
		rss, err := cs.AppsV1().ReplicaSets("default").List(ctx, metav1.ListOptions{LabelSelector: "app=orphan"})
		return err == nil && len(rss.Items) == 1 && len(rss.Items[0].OwnerReferences) == 0, err
	})
	fg := metav1.DeletePropagationForeground
	if err := cs.AppsV1().Deployments("default").Delete(ctx, "fg", metav1.DeleteOptions{PropagationPolicy: &fg}); err != nil {
		t.Fatal(err)
	}
	// Foreground: the owner remains (with deletionTimestamp) until its dependents are gone.
	eventually(t, 10*time.Second, "foreground deletion completes", func() (bool, error) {
		_, err := cs.AppsV1().Deployments("default").Get(ctx, "fg", metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			return false, err
		}
		pods, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=fg"})
		return err == nil && len(pods.Items) == 0, err
	})
}

func TestNamespaceDeletion(t *testing.T) {
	_, rc := newCluster(t, 1)
	cs, _ := clients(t, rc)
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "default service account", func() (bool, error) {
		_, err := cs.CoreV1().ServiceAccounts("team").Get(ctx, "default", metav1.GetOptions{})
		return err == nil, nil
	})
	d := newDeployment("app", 2)
	d.Namespace = "team"
	if _, err := cs.AppsV1().Deployments("team").Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cs.CoreV1().Namespaces().Delete(ctx, "team", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, "team", metav1.GetOptions{})
	if err == nil && ns.Status.Phase != corev1.NamespaceTerminating {
		t.Fatalf("namespace phase %s", ns.Status.Phase)
	}
	_, err = cs.CoreV1().ConfigMaps("team").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "late"}}, metav1.CreateOptions{})
	if err == nil {
		t.Fatal("create in terminating namespace succeeded")
	}
	eventually(t, 15*time.Second, "namespace removed", func() (bool, error) {
		_, err := cs.CoreV1().Namespaces().Get(ctx, "team", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
}

func TestPodLifecycle(t *testing.T) {
	// A bare pod: lifecycle transitions, defaults, graceful deletion, unschedulable pods.
	_, rc := newCluster(t, 2)
	cs, _ := clients(t, rc)
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "bare"}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}
	if _, err := cs.CoreV1().Pods("default").Create(ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "pod ready", func() (bool, error) {
		p, err := cs.CoreV1().Pods("default").Get(ctx, "bare", metav1.GetOptions{})
		return err == nil && p.Status.Phase == corev1.PodRunning && len(p.Status.ContainerStatuses) == 1 && p.Status.ContainerStatuses[0].Ready, err
	})
	got, _ := cs.CoreV1().Pods("default").Get(ctx, "bare", metav1.GetOptions{})
	if got.Spec.ServiceAccountName != "default" || got.Spec.SchedulerName != "default-scheduler" || got.Status.QOSClass != corev1.PodQOSBestEffort {
		t.Fatalf("pod defaults: %+v", got.Spec)
	}
	if err := cs.CoreV1().Pods("default").Delete(ctx, "bare", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "pod removed after graceful termination", func() (bool, error) {
		_, err := cs.CoreV1().Pods("default").Get(ctx, "bare", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	// Unschedulable pod (no matching node) gets a PodScheduled=False condition.
	p = &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nowhere"}, Spec: corev1.PodSpec{NodeSelector: map[string]string{"zone": "mars"}, Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}
	if _, err := cs.CoreV1().Pods("default").Create(ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "unschedulable condition", func() (bool, error) {
		p, err := cs.CoreV1().Pods("default").Get(ctx, "nowhere", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" {
				return true, nil
			}
		}
		return false, nil
	})
}

func TestKubectlWorkflow(t *testing.T) {
	c, _ := newCluster(t, 3)
	run := func(args ...string) string {
		t.Helper()
		out, err := kubectl(t, c, args...)
		if err != nil {
			t.Fatalf("kubectl %v: %v\n%s", args, err, out)
		}
		return out
	}
	// Node creation and status are asynchronous (slower with an external store, e.g. kine).
	var nodes string
	eventually(t, 10*time.Second, "3 Ready nodes", func() (bool, error) {
		nodes = run("get", "nodes")
		return strings.Count(nodes, " Ready ") == 3, nil
	})
	if strings.Count(nodes, "Ready") != 3 {
		t.Fatalf("nodes:\n%s", nodes)
	}
	run("create", "deployment", "nginx", "--image=nginx", "--replicas=3")
	run("rollout", "status", "deployment/nginx", "--timeout=20s")
	out := run("get", "pods")
	if strings.Count(out, "Running") != 3 || strings.Count(out, "1/1") != 3 {
		t.Fatalf("pods:\n%s", out)
	}
	run("scale", "deployment/nginx", "--replicas=1")
	run("set", "image", "deployment/nginx", "nginx=nginx:1.27")
	run("rollout", "status", "deployment/nginx", "--timeout=20s")
	out = run("get", "deployment", "nginx", "-o", "jsonpath={.status.availableReplicas}/{.spec.template.spec.containers[0].image}")
	if out != "1/nginx:1.27" {
		t.Fatalf("after scale+image: %q", out)
	}
	run("create", "configmap", "cfg", "--from-literal=a=b")
	run("create", "deployment", "ssa", "--image=nginx", "--dry-run=client", "-o", "yaml")
	out = run("apply", "--server-side", "-f", writeTemp(t, `apiVersion: v1
kind: ConfigMap
metadata: {name: ssa-cm}
data: {k: v}
`))
	if !strings.Contains(out, "serverside-applied") {
		t.Fatalf("server-side apply: %s", out)
	}
	run("delete", "deployment", "nginx")
}

func writeTemp(t *testing.T, content string) string {
	p := t.TempDir() + "/obj.yaml"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
