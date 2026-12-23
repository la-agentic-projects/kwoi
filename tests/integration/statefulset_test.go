package integration

import (
	"fmt"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
)

func newStatefulSet(name string, replicas int32, mutate func(*appsv1.StatefulSet)) *appsv1.StatefulSet {
	l := map[string]string{"app": name}
	s := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: appsv1.StatefulSetSpec{
		Replicas: &replicas, ServiceName: name, Selector: &metav1.LabelSelector{MatchLabels: l},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: l},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "db:1"}}}},
		VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}, Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}}}},
	}}
	if mutate != nil {
		mutate(s)
	}
	return s
}

// waitSTS waits until the StatefulSet observed its generation, has want ready replicas, all
// on the update revision, and the update revision is current.
func waitSTS(t *testing.T, cs *kubernetes.Clientset, name string, want int32) *appsv1.StatefulSet {
	t.Helper()
	var s *appsv1.StatefulSet
	eventually(t, 20*time.Second, "statefulset "+name+" rolled out", func() (bool, error) {
		var err error
		s, err = cs.AppsV1().StatefulSets("default").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		st := s.Status
		return st.ObservedGeneration == s.Generation && st.Replicas == want && st.ReadyReplicas == want && st.AvailableReplicas == want &&
			st.UpdatedReplicas == want && st.CurrentReplicas == want && st.CurrentRevision == st.UpdateRevision, fmt.Errorf("status %+v", st)
	})
	return s
}

// podWatch records the order in which pods of an app are added and deleted, and whether the
// previous ordinal was ready when a pod was added.
type podWatch struct {
	mu      sync.Mutex
	added   []string
	deleted []string
	ready   map[string]bool
	early   []string
}

func watchPods(t *testing.T, cs *kubernetes.Clientset, app string) (*podWatch, func()) {
	t.Helper()
	w, err := cs.CoreV1().Pods("default").Watch(ctx, metav1.ListOptions{LabelSelector: "app=" + app})
	if err != nil {
		t.Fatal(err)
	}
	pw := &podWatch{ready: map[string]bool{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range w.ResultChan() {
			p, ok := ev.Object.(*corev1.Pod)
			if !ok {
				continue
			}
			pw.mu.Lock()
			switch ev.Type {
			case watch.Added:
				pw.added = append(pw.added, p.Name)
				if prev := p.Labels["apps.kubernetes.io/pod-index"]; prev != "0" {
					var idx int
					fmt.Sscanf(prev, "%d", &idx)
					if prevName := fmt.Sprintf("%s-%d", app, idx-1); !pw.ready[prevName] {
						pw.early = append(pw.early, p.Name)
					}
				}
			case watch.Deleted:
				pw.deleted = append(pw.deleted, p.Name)
				delete(pw.ready, p.Name)
			}
			if ev.Type != watch.Deleted {
				pw.ready[p.Name] = podReady(p) && p.DeletionTimestamp == nil
			}
			pw.mu.Unlock()
		}
	}()
	return pw, func() { w.Stop(); <-done }
}

func TestStatefulSets(t *testing.T) {
	_, rc := newCluster(t, 3)
	cs, _ := clients(t, rc)

	t.Run("ordered-create-scale-and-rollout", func(t *testing.T) {
		pw, stop := watchPods(t, cs, "db")
		if _, err := cs.AppsV1().StatefulSets("default").Create(ctx, newStatefulSet("db", 3, nil), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		s := waitSTS(t, cs, "db", 3)
		stop()
		if fmt.Sprint(pw.added) != "[db-0 db-1 db-2]" || len(pw.early) != 0 {
			t.Fatalf("OrderedReady: added %v, created before the previous pod was ready: %v", pw.added, pw.early)
		}
		if s.Status.CollisionCount == nil || *s.Status.CollisionCount != 0 {
			t.Fatalf("collisionCount %v", s.Status.CollisionCount)
		}
		rev := s.Status.UpdateRevision
		for i := 0; i < 3; i++ {
			name := fmt.Sprintf("db-%d", i)
			p, err := cs.CoreV1().Pods("default").Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if p.Labels["controller-revision-hash"] != rev || p.Labels["statefulset.kubernetes.io/pod-name"] != name ||
				p.Labels["apps.kubernetes.io/pod-index"] != fmt.Sprint(i) || p.Spec.Hostname != name || p.Spec.Subdomain != "db" ||
				p.Spec.Volumes[0].PersistentVolumeClaim == nil || p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName != "data-"+name {
				t.Fatalf("pod %s: %+v %+v", name, p.Labels, p.Spec)
			}
			pvc, err := cs.CoreV1().PersistentVolumeClaims("default").Get(ctx, "data-"+name, metav1.GetOptions{})
			if err != nil || pvc.Status.Phase != corev1.ClaimBound || pvc.Labels["app"] != "db" || pvc.Spec.VolumeName != "pvc-"+string(pvc.UID) ||
				pvc.Status.Capacity.Storage().String() != "1Gi" || pvc.Annotations["pv.kubernetes.io/bind-completed"] != "yes" || len(pvc.OwnerReferences) != 0 {
				t.Fatalf("pvc: %v %+v", err, pvc)
			}
		}
		cr, err := cs.AppsV1().ControllerRevisions("default").Get(ctx, rev, metav1.GetOptions{})
		if err != nil || cr.Revision != 1 || "db-"+cr.Labels["controller.kubernetes.io/hash"] != rev {
			t.Fatalf("revision: %v %+v", err, cr)
		}

		// Scale down: highest ordinal first, claims retained.
		pw, stop = watchPods(t, cs, "db")
		if _, err := cs.AppsV1().StatefulSets("default").Patch(ctx, "db", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitSTS(t, cs, "db", 1)
		eventually(t, 10*time.Second, "pods deleted", func() (bool, error) {
			pw.mu.Lock()
			defer pw.mu.Unlock()
			return len(pw.deleted) == 2, fmt.Errorf("deleted %v", pw.deleted)
		})
		stop()
		if fmt.Sprint(pw.deleted) != "[db-2 db-1]" {
			t.Fatalf("scale down order %v", pw.deleted)
		}
		if l, _ := cs.CoreV1().PersistentVolumeClaims("default").List(ctx, metav1.ListOptions{LabelSelector: "app=db"}); len(l.Items) != 3 {
			t.Fatalf("claims must be retained: %d", len(l.Items))
		}

		// Scale up again and update the template: pods are replaced from the highest ordinal.
		if _, err := cs.AppsV1().StatefulSets("default").Patch(ctx, "db", types.MergePatchType, []byte(`{"spec":{"replicas":3}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitSTS(t, cs, "db", 3)
		pw, stop = watchPods(t, cs, "db")
		if _, err := cs.AppsV1().StatefulSets("default").Patch(ctx, "db", types.MergePatchType, []byte(`{"spec":{"template":{"metadata":{"labels":{"v":"2"}}}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		s = waitSTS(t, cs, "db", 3)
		eventually(t, 10*time.Second, "three replaced pods", func() (bool, error) {
			pw.mu.Lock()
			defer pw.mu.Unlock()
			return len(pw.deleted) == 3, fmt.Errorf("deleted %v", pw.deleted)
		})
		stop()
		if fmt.Sprint(pw.deleted) != "[db-2 db-1 db-0]" || s.Status.UpdateRevision == rev {
			t.Fatalf("rolling update order %v, revision %s", pw.deleted, s.Status.UpdateRevision)
		}
		crs, _ := cs.AppsV1().ControllerRevisions("default").List(ctx, metav1.ListOptions{LabelSelector: "app=db"})
		if len(crs.Items) != 2 {
			t.Fatalf("%d revisions", len(crs.Items))
		}
	})

	t.Run("partition", func(t *testing.T) {
		if _, err := cs.AppsV1().StatefulSets("default").Patch(ctx, "db", types.MergePatchType,
			[]byte(`{"spec":{"updateStrategy":{"rollingUpdate":{"partition":2}},"template":{"metadata":{"labels":{"v":"3"}}}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, "only ordinals >= partition updated", func() (bool, error) {
			s, err := cs.AppsV1().StatefulSets("default").Get(ctx, "db", metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			st := s.Status
			return st.ObservedGeneration == s.Generation && st.UpdatedReplicas == 1 && st.CurrentReplicas == 2 && st.ReadyReplicas == 3 &&
				st.CurrentRevision != st.UpdateRevision, fmt.Errorf("%+v", st)
		})
		p2, _ := cs.CoreV1().Pods("default").Get(ctx, "db-2", metav1.GetOptions{})
		p1, _ := cs.CoreV1().Pods("default").Get(ctx, "db-1", metav1.GetOptions{})
		if p2.Labels["v"] != "3" || p1.Labels["v"] != "2" {
			t.Fatalf("labels db-2 %v db-1 %v", p2.Labels, p1.Labels)
		}
		if _, err := cs.AppsV1().StatefulSets("default").Patch(ctx, "db", types.MergePatchType, []byte(`{"spec":{"updateStrategy":{"rollingUpdate":{"partition":0}}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitSTS(t, cs, "db", 3)
	})

	t.Run("parallel-and-claim-retention", func(t *testing.T) {
		del := appsv1.DeletePersistentVolumeClaimRetentionPolicyType
		if _, err := cs.AppsV1().StatefulSets("default").Create(ctx, newStatefulSet("par", 3, func(s *appsv1.StatefulSet) {
			s.Spec.PodManagementPolicy = appsv1.ParallelPodManagement
			s.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{WhenDeleted: del, WhenScaled: del}
		}), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitSTS(t, cs, "par", 3)
		if _, err := cs.AppsV1().StatefulSets("default").Patch(ctx, "par", types.MergePatchType, []byte(`{"spec":{"replicas":1}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		waitSTS(t, cs, "par", 1)
		eventually(t, 10*time.Second, "claims of scaled-down pods deleted", func() (bool, error) {
			l, err := cs.CoreV1().PersistentVolumeClaims("default").List(ctx, metav1.ListOptions{LabelSelector: "app=par"})
			return err == nil && len(l.Items) == 1, fmt.Errorf("%d claims", len(l.Items))
		})
		bg := metav1.DeletePropagationBackground
		if err := cs.AppsV1().StatefulSets("default").Delete(ctx, "par", metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 10*time.Second, "claims deleted with the StatefulSet", func() (bool, error) {
			l, err := cs.CoreV1().PersistentVolumeClaims("default").List(ctx, metav1.ListOptions{LabelSelector: "app=par"})
			return err == nil && len(l.Items) == 0, fmt.Errorf("%d claims", len(l.Items))
		})
		if _, err := cs.AppsV1().StatefulSets("default").Get(ctx, "par", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("statefulset not deleted: %v", err)
		}
	})
}
