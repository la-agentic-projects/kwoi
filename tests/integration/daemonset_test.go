package integration

import (
	"fmt"
	"sort"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/cluster"
)

func newDaemonSet(name string, mutate func(*appsv1.DaemonSet)) *appsv1.DaemonSet {
	l := map[string]string{"app": name}
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: appsv1.DaemonSetSpec{
		Selector: &metav1.LabelSelector{MatchLabels: l},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: l},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "agent:1"}}}}}}
	if mutate != nil {
		mutate(ds)
	}
	return ds
}

func dsPods(t *testing.T, cs *kubernetes.Clientset, name string) []corev1.Pod {
	t.Helper()
	l, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=" + name})
	if err != nil {
		t.Fatal(err)
	}
	return l.Items
}

// waitDS waits for the DaemonSet status to match want (observedGeneration is checked too).
func waitDS(t *testing.T, cs *kubernetes.Clientset, name string, want appsv1.DaemonSetStatus) *appsv1.DaemonSet {
	t.Helper()
	var ds *appsv1.DaemonSet
	eventually(t, 20*time.Second, "daemonset "+name+" status", func() (bool, error) {
		var err error
		ds, err = cs.AppsV1().DaemonSets("default").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		s := ds.Status
		got := appsv1.DaemonSetStatus{DesiredNumberScheduled: s.DesiredNumberScheduled, CurrentNumberScheduled: s.CurrentNumberScheduled,
			NumberMisscheduled: s.NumberMisscheduled, NumberReady: s.NumberReady, NumberAvailable: s.NumberAvailable,
			NumberUnavailable: s.NumberUnavailable, UpdatedNumberScheduled: s.UpdatedNumberScheduled}
		var pods []string
		if l, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{LabelSelector: "app=" + name}); err == nil {
			for _, p := range l.Items {
				pods = append(pods, fmt.Sprintf("%s@%s phase=%s deleting=%v", p.Name, p.Spec.NodeName, p.Status.Phase, p.DeletionTimestamp != nil))
			}
		}
		if nl, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
			for _, n := range nl.Items {
				pods = append(pods, fmt.Sprintf("node %s taints=%v", n.Name, n.Spec.Taints))
			}
		}
		return fmt.Sprint(got) == fmt.Sprint(want) && s.ObservedGeneration == ds.Generation, fmt.Errorf("status %+v, pods %v", s, pods)
	})
	return ds
}

func dsStatus(desired, current, ready, updated, misscheduled int32) appsv1.DaemonSetStatus {
	return appsv1.DaemonSetStatus{DesiredNumberScheduled: desired, CurrentNumberScheduled: current, NumberReady: ready, NumberAvailable: ready,
		NumberUnavailable: desired - ready, UpdatedNumberScheduled: updated, NumberMisscheduled: misscheduled}
}

func TestDaemonSets(t *testing.T) {
	c, rc := newCluster(t, 3)
	cs, _ := clients(t, rc)

	t.Run("one-pod-per-node-and-rollout", func(t *testing.T) {
		if _, err := cs.AppsV1().DaemonSets("default").Create(ctx, newDaemonSet("agent", nil), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		ds := waitDS(t, cs, "agent", dsStatus(3, 3, 3, 3, 0))
		if ds.Annotations["deprecated.daemonset.template.generation"] != "1" {
			t.Fatalf("annotations %v", ds.Annotations)
		}
		nodes := map[string]bool{}
		var hash string
		for _, p := range dsPods(t, cs, "agent") {
			terms := p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
			if len(terms) != 1 || terms[0].MatchFields[0].Values[0] != p.Spec.NodeName || p.Labels["pod-template-generation"] != "1" ||
				len(p.Spec.Tolerations) != 6 || p.OwnerReferences[0].Kind != "DaemonSet" {
				t.Fatalf("pod %s: %+v %+v", p.Name, p.Labels, p.Spec)
			}
			nodes[p.Spec.NodeName] = true
			hash = p.Labels["controller-revision-hash"]
		}
		if len(nodes) != 3 {
			t.Fatalf("pods on nodes %v", nodes)
		}
		cr, err := cs.AppsV1().ControllerRevisions("default").Get(ctx, "agent-"+hash, metav1.GetOptions{})
		if err != nil || cr.Revision != 1 || cr.Labels["controller-revision-hash"] != hash {
			t.Fatalf("revision: %v %+v", err, cr)
		}
		// Template update: RollingUpdate with maxUnavailable 1 replaces every pod.
		if _, err := cs.AppsV1().DaemonSets("default").Patch(ctx, "agent", types.MergePatchType, []byte(`{"spec":{"template":{"metadata":{"labels":{"v":"2"}}}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		ds = waitDS(t, cs, "agent", dsStatus(3, 3, 3, 3, 0))
		eventually(t, 20*time.Second, "all pods updated", func() (bool, error) {
			pods := dsPods(t, cs, "agent")
			for _, p := range pods {
				if p.Labels["pod-template-generation"] != "2" || p.DeletionTimestamp != nil {
					return false, fmt.Errorf("%s gen %s", p.Name, p.Labels["pod-template-generation"])
				}
			}
			return len(pods) == 3, fmt.Errorf("%d pods", len(pods))
		})
		if ds.Annotations["deprecated.daemonset.template.generation"] != "2" {
			t.Fatalf("annotations %v", ds.Annotations)
		}
		crs, _ := cs.AppsV1().ControllerRevisions("default").List(ctx, metav1.ListOptions{LabelSelector: "app=agent"})
		var revs []int64
		for _, r := range crs.Items {
			revs = append(revs, r.Revision)
		}
		sort.Slice(revs, func(i, j int) bool { return revs[i] < revs[j] })
		if fmt.Sprint(revs) != "[1 2]" {
			t.Fatalf("revisions %v", revs)
		}
	})

	t.Run("surge", func(t *testing.T) {
		one, zero := intstr.FromInt32(1), intstr.FromInt32(0)
		if _, err := cs.AppsV1().DaemonSets("default").Create(ctx, newDaemonSet("surge", func(ds *appsv1.DaemonSet) {
			ds.Spec.UpdateStrategy = appsv1.DaemonSetUpdateStrategy{Type: appsv1.RollingUpdateDaemonSetStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDaemonSet{MaxSurge: &one, MaxUnavailable: &zero}}
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "surge", dsStatus(3, 3, 3, 3, 0))
		if _, err := cs.AppsV1().DaemonSets("default").Patch(ctx, "surge", types.MergePatchType, []byte(`{"spec":{"template":{"metadata":{"labels":{"v":"2"}}}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		// maxSurge 1, maxUnavailable 0: at most one extra pod at a time; an old pod is deleted
		// only once its replacement is available. Terminating pods do not count against the
		// surge (upstream findUpdatedPodsOnNode skips them), so a pod still terminating on one
		// node may coexist with the next node's surge pod.
		deadline := time.Now().Add(20 * time.Second)
		for {
			ds, err := cs.AppsV1().DaemonSets("default").Get(ctx, "surge", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			pods := dsPods(t, cs, "surge")
			active := 0
			for _, p := range pods {
				if p.DeletionTimestamp == nil {
					active++
				}
			}
			if active > 4 {
				t.Fatalf("more than maxSurge extra pods: %d active of %d", active, len(pods))
			}
			if ds.Status.UpdatedNumberScheduled == 3 && len(pods) == 3 && ds.Status.ObservedGeneration == ds.Generation {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("surge rollout incomplete: %+v, %d pods", ds.Status, len(pods))
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("node-selector-taints-and-unreachable-nodes", func(t *testing.T) {
		nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil || len(nodes.Items) != 3 {
			t.Fatalf("%v %d nodes", err, len(nodes.Items))
		}
		sort.Slice(nodes.Items, func(i, j int) bool { return nodes.Items[i].Name < nodes.Items[j].Name })
		first := nodes.Items[0].Name
		if _, err := cs.CoreV1().Nodes().Patch(ctx, first, types.MergePatchType, []byte(`{"metadata":{"labels":{"role":"edge"}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := cs.AppsV1().DaemonSets("default").Create(ctx, newDaemonSet("edge", func(ds *appsv1.DaemonSet) {
			ds.Spec.Template.Spec.NodeSelector = map[string]string{"role": "edge"}
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "edge", dsStatus(1, 1, 1, 1, 0))
		if p := dsPods(t, cs, "edge"); len(p) != 1 || p[0].Spec.NodeName != first {
			t.Fatalf("edge pods %+v", p)
		}
		// A NoSchedule taint: the existing pod keeps running but counts as misscheduled.
		second := nodes.Items[1].Name
		if _, err := cs.CoreV1().Nodes().Patch(ctx, second, types.MergePatchType, []byte(`{"spec":{"taints":[{"key":"dedicated","value":"x","effect":"NoSchedule"}]}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "agent", dsStatus(2, 2, 2, 2, 1))
		if len(dsPods(t, cs, "agent")) != 3 {
			t.Fatal("pod on the NoSchedule-tainted node must keep running")
		}
		// A NoExecute taint removes it.
		if _, err := cs.CoreV1().Nodes().Patch(ctx, second, types.MergePatchType, []byte(`{"spec":{"taints":[{"key":"dedicated","value":"x","effect":"NoExecute"}]}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "agent", dsStatus(2, 2, 2, 2, 0))
		if _, err := cs.CoreV1().Nodes().Patch(ctx, second, types.MergePatchType, []byte(`{"spec":{"taints":null}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "agent", dsStatus(3, 3, 3, 3, 0))
		// Unreachable node (task 17): the pod tolerates unreachable:NoExecute and stays, but the
		// node's unreachable:NoSchedule taint is not tolerated, so the node no longer counts as
		// desired and its pod as misscheduled (as in kube-controller-manager).
		setWorkload(t, c, &cluster.WorkloadFaults{NotReadyNodes: 1})
		defer setWorkload(t, c, nil)
		waitDS(t, cs, "agent", dsStatus(2, 2, 2, 2, 1))
		if len(dsPods(t, cs, "agent")) != 3 {
			t.Fatal("the pod on the unreachable node must not be deleted")
		}
		setWorkload(t, c, nil)
		waitDS(t, cs, "agent", dsStatus(3, 3, 3, 3, 0))
	})

	t.Run("node-count-change", func(t *testing.T) {
		if _, err := sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.Nodes = 4; return nil }); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "agent", dsStatus(4, 4, 4, 4, 0))
		if _, err := sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.Nodes = 3; return nil }); err != nil {
			t.Fatal(err)
		}
		waitDS(t, cs, "agent", dsStatus(3, 3, 3, 3, 0))
		eventually(t, 20*time.Second, "pod of the removed node deleted", func() (bool, error) {
			n := len(dsPods(t, cs, "agent"))
			return n == 3, fmt.Errorf("%d pods", n)
		})
	})
}
