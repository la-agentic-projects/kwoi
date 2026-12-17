package integration

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/app"
)

// TestPodFailureSimulation runs a separate simulator with a pod failure rate of 1.0.
func TestPodFailureSimulation(t *testing.T) {
	cfg := app.DefaultConfig()
	cfg.API.Listen = "127.0.0.1:0"
	cfg.Simulation.SchedulingDelay, cfg.Simulation.PodStartupDelay, cfg.Simulation.ReadinessDelay = 0, 10*time.Millisecond, 0
	cfg.Simulation.PodFailureRate = 1
	failing, err := app.Start(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer failing.Stop(context.Background())
	c, err := failing.Clusters.Create("failing", failing.Clusters.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	cr := failing.Server.Credentials(c)
	rc := restConfig(c)
	rc.Host, rc.TLSClientConfig.CAData = cr.Server, cr.CAData
	cs, _ := clients(t, rc)

	d := newDeployment("crash", 1)
	deadline := int32(1)
	d.Spec.ProgressDeadlineSeconds = &deadline
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "CrashLoopBackOff pod", func() (bool, error) {
		pods, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=crash"})
		if err != nil || len(pods.Items) != 1 || len(pods.Items[0].Status.ContainerStatuses) != 1 {
			return false, err
		}
		st := pods.Items[0].Status.ContainerStatuses[0]
		return st.State.Waiting != nil && st.State.Waiting.Reason == "CrashLoopBackOff" && !st.Ready && pods.Items[0].Status.Phase == corev1.PodRunning, nil
	})
	eventually(t, 15*time.Second, "ProgressDeadlineExceeded", func() (bool, error) {
		d, err := cs.AppsV1().Deployments("default").Get(ctx, "crash", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		for _, c := range d.Status.Conditions {
			if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
				return d.Status.AvailableReplicas == 0, nil
			}
		}
		return false, nil
	})
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "once"}, Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}
	if _, err := cs.CoreV1().Pods("default").Create(ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "pod Failed", func() (bool, error) {
		p, err := cs.CoreV1().Pods("default").Get(ctx, "once", metav1.GetOptions{})
		return err == nil && p.Status.Phase == corev1.PodFailed && p.Status.ContainerStatuses[0].State.Terminated != nil, err
	})
}
