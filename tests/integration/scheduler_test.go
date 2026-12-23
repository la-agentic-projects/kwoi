package integration

import (
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/yaml"
)

// TestExternalScheduler covers task 28 (ADR 0019): pods for another scheduler stay Pending
// until that scheduler binds them, and the types kube-scheduler v1.37 watches are served.
func TestExternalScheduler(t *testing.T) {
	_, rc := newCluster(t, 2)
	cs, dyn := clients(t, rc)

	t.Run("informers-of-kube-scheduler-sync", func(t *testing.T) {
		// kube-scheduler starts informers for these (besides pods, nodes, ...) and schedules
		// nothing until all of them have synced.
		f := informers.NewSharedInformerFactory(cs, 0)
		synced := []cache.InformerSynced{
			f.Core().V1().ReplicationControllers().Informer().HasSynced,
			f.Storage().V1().CSINodes().Informer().HasSynced,
			f.Storage().V1().CSIDrivers().Informer().HasSynced,
			f.Storage().V1().CSIStorageCapacities().Informer().HasSynced,
			f.Storage().V1().VolumeAttachments().Informer().HasSynced,
			f.Resource().V1().DeviceClasses().Informer().HasSynced,
			f.Resource().V1().ResourceClaims().Informer().HasSynced,
			f.Resource().V1().ResourceSlices().Informer().HasSynced,
			f.Resource().V1().DeviceTaintRules().Informer().HasSynced,
		}
		stop := make(chan struct{})
		defer f.Shutdown() // after close(stop): Shutdown waits for the informers to end
		defer close(stop)
		f.Start(stop)
		done := make(chan struct{})
		go func() { cache.WaitForCacheSync(stop, synced...); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("informers did not sync")
		}
	})

	t.Run("pod-for-other-scheduler-stays-pending-until-bound", func(t *testing.T) {
		mk := func(name, scheduler string) *corev1.Pod {
			return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PodSpec{SchedulerName: scheduler,
				Containers: []corev1.Container{{Name: "c", Image: "busybox"}}}}
		}
		for _, p := range []*corev1.Pod{mk("external", "real-scheduler"), mk("default", "")} {
			if _, err := cs.CoreV1().Pods("default").Create(ctx, p, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		eventually(t, 5*time.Second, "default pod ready", func() (bool, error) {
			p, err := cs.CoreV1().Pods("default").Get(ctx, "default", metav1.GetOptions{})
			return err == nil && p.Status.Phase == corev1.PodRunning, err
		})
		time.Sleep(time.Second) // several scheduling delays later
		p, err := cs.CoreV1().Pods("default").Get(ctx, "external", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if p.Spec.NodeName != "" || p.Status.Phase != corev1.PodPending || len(p.Status.Conditions) != 0 {
			t.Fatalf("pod for real-scheduler touched by the simulated scheduler: node %q phase %s conditions %v",
				p.Spec.NodeName, p.Status.Phase, p.Status.Conditions)
		}
		// What kube-scheduler does: POST pods/binding; the simulated kubelet takes over.
		b := &corev1.Binding{ObjectMeta: metav1.ObjectMeta{Name: "external"}, Target: corev1.ObjectReference{Kind: "Node", Name: "kwoi-node-1"}}
		if err := cs.CoreV1().Pods("default").Bind(ctx, b, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 5*time.Second, "externally bound pod running", func() (bool, error) {
			p, err := cs.CoreV1().Pods("default").Get(ctx, "external", metav1.GetOptions{})
			return err == nil && p.Spec.NodeName == "kwoi-node-1" && p.Status.Phase == corev1.PodRunning, err
		})
	})

	t.Run("stored-types", func(t *testing.T) {
		objs := []struct {
			gvr        schema.GroupVersionResource
			namespaced bool
			generation bool // as observed on kind v1.37
			manifest   string
		}{
			{schema.GroupVersionResource{Version: "v1", Resource: "replicationcontrollers"}, true, true,
				`{"apiVersion":"v1","kind":"ReplicationController","metadata":{"name":"rc"},"spec":{"replicas":2,"selector":{"app":"rc"},"template":{"metadata":{"labels":{"app":"rc"}},"spec":{"containers":[{"name":"c","image":"nginx"}]}}}}`},
			{schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "csidrivers"}, false, false,
				`{"apiVersion":"storage.k8s.io/v1","kind":"CSIDriver","metadata":{"name":"d.csi.example.com"},"spec":{"attachRequired":false}}`},
			{schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "csinodes"}, false, false,
				`{"apiVersion":"storage.k8s.io/v1","kind":"CSINode","metadata":{"name":"kwoi-node-0"},"spec":{"drivers":[]}}`},
			{schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "csistoragecapacities"}, true, false,
				`{"apiVersion":"storage.k8s.io/v1","kind":"CSIStorageCapacity","metadata":{"name":"cap"},"storageClassName":"standard","capacity":"1Gi"}`},
			{schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "volumeattachments"}, false, false,
				`{"apiVersion":"storage.k8s.io/v1","kind":"VolumeAttachment","metadata":{"name":"va"},"spec":{"attacher":"d.csi.example.com","nodeName":"kwoi-node-0","source":{"persistentVolumeName":"pv1"}}}`},
			{schema.GroupVersionResource{Group: "resource.k8s.io", Version: "v1", Resource: "deviceclasses"}, false, true,
				`{"apiVersion":"resource.k8s.io/v1","kind":"DeviceClass","metadata":{"name":"gpu"},"spec":{}}`},
			{schema.GroupVersionResource{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims"}, true, false,
				`{"apiVersion":"resource.k8s.io/v1","kind":"ResourceClaim","metadata":{"name":"claim"},"spec":{"devices":{"requests":[{"name":"r","exactly":{"deviceClassName":"gpu"}}]}}}`},
			{schema.GroupVersionResource{Group: "resource.k8s.io", Version: "v1", Resource: "resourceslices"}, false, true,
				`{"apiVersion":"resource.k8s.io/v1","kind":"ResourceSlice","metadata":{"name":"slice"},"spec":{"driver":"gpu.example.com","pool":{"name":"p","generation":1,"resourceSliceCount":1},"nodeName":"kwoi-node-0","devices":[]}}`},
			{schema.GroupVersionResource{Group: "resource.k8s.io", Version: "v1", Resource: "devicetaintrules"}, false, true,
				`{"apiVersion":"resource.k8s.io/v1","kind":"DeviceTaintRule","metadata":{"name":"dtr"},"spec":{"taint":{"key":"k","value":"v","effect":"NoSchedule"}}}`},
		}
		for _, o := range objs {
			u := &unstructured.Unstructured{}
			if err := yaml.Unmarshal([]byte(o.manifest), &u.Object); err != nil {
				t.Fatal(err)
			}
			ri := dyn.Resource(o.gvr)
			client := ri.Namespace("")
			if o.namespaced {
				client = ri.Namespace("default")
			}
			got, err := client.Create(ctx, u, metav1.CreateOptions{})
			if err != nil {
				t.Fatalf("%s: %v", o.gvr.Resource, err)
			}
			if gen := got.GetGeneration(); (gen == 1) != o.generation {
				t.Errorf("%s: generation %d, want set=%v", o.gvr.Resource, gen, o.generation)
			}
			if _, err := client.Get(ctx, u.GetName(), metav1.GetOptions{}); err != nil {
				t.Errorf("%s: get: %v", o.gvr.Resource, err)
			}
			defer func() {
				if err := client.Delete(ctx, u.GetName(), metav1.DeleteOptions{}); err != nil {
					t.Errorf("%s: delete: %v", o.gvr.Resource, err)
				}
			}()
		}
		// Field selectors as kube-apiserver supports them.
		l, err := cs.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=kwoi-node-0,spec.driver=gpu.example.com,spec.pool.name=p"})
		if err != nil || len(l.Items) != 1 {
			t.Fatalf("resourceslices by field selector: %v %v", err, l)
		}
		if _, err := cs.CoreV1().ReplicationControllers("default").List(ctx, metav1.ListOptions{FieldSelector: "status.replicas=0"}); err != nil {
			t.Fatalf("rc status.replicas selector: %v", err)
		}
		if _, err := cs.StorageV1().VolumeAttachments().List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=x"}); !apierrors.IsBadRequest(err) {
			t.Fatalf("volumeattachments spec.nodeName selector: want 400, got %v", err)
		}
		// The scale subresource of a ReplicationController (map selector).
		sc, err := cs.CoreV1().ReplicationControllers("default").GetScale(ctx, "rc", metav1.GetOptions{})
		if err != nil || sc.Spec.Replicas != 2 || sc.Status.Selector != "app=rc" {
			t.Fatalf("rc scale: %v %+v", err, sc)
		}
		sc = &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{Name: "rc", Namespace: "default"}, Spec: autoscalingv1.ScaleSpec{Replicas: 4}}
		if _, err := cs.CoreV1().ReplicationControllers("default").UpdateScale(ctx, "rc", sc, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		r, _ := cs.CoreV1().ReplicationControllers("default").Get(ctx, "rc", metav1.GetOptions{})
		if r.Spec.Replicas == nil || *r.Spec.Replicas != 4 {
			t.Fatalf("rc replicas after scale: %v", r.Spec.Replicas)
		}
	})
}
