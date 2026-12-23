package integration

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestKWOKManagedNodes covers task 29 (ADR 0021): KWOI leaves nodes annotated for KWOK and the
// pods bound to them alone. The test plays KWOK's part by writing the status itself.
func TestKWOKManagedNodes(t *testing.T) {
	_, rc := newCluster(t, 1)
	cs, _ := clients(t, rc)
	nodes, pods := cs.CoreV1().Nodes(), cs.CoreV1().Pods("default")
	kwokNode := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"type": "kwok"},
			Annotations: map[string]string{"kwok.x-k8s.io/node": "fake"}}}
	}
	if _, err := nodes.Create(ctx, kwokNode("kwok-0"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodes.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "plain-0"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "plain node initialized by KWOI", func() (bool, error) {
		n, err := nodes.Get(ctx, "plain-0", metav1.GetOptions{})
		return err == nil && n.Status.NodeInfo.OSImage != "", err
	})
	n, err := nodes.Get(ctx, "kwok-0", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Status.Conditions) != 0 || n.Status.NodeInfo.OSImage != "" || len(n.Status.Addresses) != 0 {
		t.Fatalf("KWOI wrote status of a KWOK node: %+v", n.Status)
	}

	// "KWOK" reports the node Ready; the simulated scheduler may bind pods to it, as a real
	// scheduler would, but KWOI runs no kubelet for them.
	n.Status = corev1.NodeStatus{
		Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, Reason: "KubeletReady", LastHeartbeatTime: metav1.Now(), LastTransitionTime: metav1.Now()}},
		NodeInfo:   corev1.NodeSystemInfo{OSImage: "kwok", KubeletVersion: "fake"},
	}
	if _, err := nodes.UpdateStatus(ctx, n, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "on-kwok"}, Spec: corev1.PodSpec{
		NodeSelector: map[string]string{"type": "kwok"}, Containers: []corev1.Container{{Name: "c", Image: "nginx"}}}}
	if _, err := pods.Create(ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "pod bound to the KWOK node", func() (bool, error) {
		p, err := pods.Get(ctx, "on-kwok", metav1.GetOptions{})
		return err == nil && p.Spec.NodeName == "kwok-0", err
	})
	time.Sleep(time.Second) // several simulated kubelet delays
	p, err = pods.Get(ctx, "on-kwok", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status.Phase != corev1.PodPending || p.Status.PodIP != "" || len(p.Status.ContainerStatuses) != 0 {
		t.Fatalf("KWOI ran the pod of a KWOK node: phase %s ip %q", p.Status.Phase, p.Status.PodIP)
	}
	// "KWOK" runs the pod; KWOI does not touch it afterwards.
	p.Status.Phase, p.Status.PodIP = corev1.PodRunning, "10.0.0.1"
	if _, err := pods.UpdateStatus(ctx, p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if p, err = pods.Get(ctx, "on-kwok", metav1.GetOptions{}); err != nil || p.Status.PodIP != "10.0.0.1" || len(p.Status.ContainerStatuses) != 0 {
		t.Fatalf("status of a KWOK pod changed by KWOI: %v %+v", err, p.Status)
	}
	// Deleting with a grace period leaves the pod to KWOK too (its pod-delete stage).
	if err := pods.Delete(ctx, "on-kwok", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if p, err = pods.Get(ctx, "on-kwok", metav1.GetOptions{}); err != nil || p.DeletionTimestamp == nil {
		t.Fatalf("terminating KWOK pod finalized by KWOI: %v", err)
	}
	zero := int64(0)
	if err := pods.Delete(ctx, "on-kwok", metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
		t.Fatal(err)
	}

	// A node of the same name without the annotation is simulated again.
	if err := nodes.Delete(ctx, "kwok-0", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "node deleted", func() (bool, error) {
		_, err := nodes.Get(ctx, "kwok-0", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	if _, err := nodes.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "kwok-0"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "re-created node initialized by KWOI", func() (bool, error) {
		n, err := nodes.Get(ctx, "kwok-0", metav1.GetOptions{})
		return err == nil && n.Status.NodeInfo.OSImage != "" && n.Status.NodeInfo.OSImage != "kwok", err
	})
}
