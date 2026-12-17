package registry

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

var cat = resources.DefaultCatalog()

func setup(t *testing.T) (*Registry, *memory.ClusterStore) {
	r := New(cat)
	cs := memory.NewClusterStore(cat.Len(), memory.DefaultOptions(), nil, nil)
	if _, err := r.Create(cs, cat.MustGVR("", "v1", "namespaces"), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns"}}, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	return r, cs
}

func deploy() *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "d", Namespace: "ns"}, Spec: appsv1.DeploymentSpec{
		Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"a": "b"}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i"}}}},
	}}
}

func get(t *testing.T, r *Registry, cs *memory.ClusterStore, res *resources.Resource, ns, name string) runtime.Object {
	o, err := r.Get(cs, res, ns, name)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := DecodeStored(res, o)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestGenerationStatusAndNoop(t *testing.T) {
	r, cs := setup(t)
	res := cat.MustGVR("apps", "v1", "deployments")
	d := deploy()
	d.Status.Replicas = 9
	o, err := r.Create(cs, res, d, WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cur := get(t, r, cs, res, "ns", "d").(*appsv1.Deployment)
	if cur.Generation != 1 || cur.Status.Replicas != 0 || *cur.Spec.Replicas != 1 || cur.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType {
		t.Fatalf("create semantics: gen=%d status=%d %+v", cur.Generation, cur.Status.Replicas, cur.Spec)
	}
	// Status update does not bump generation and does not change spec.
	cur.Status.Replicas = 3
	cur.Spec.Paused = true
	if _, err := r.Update(cs, res, cur, WriteOptions{Subresource: "status"}); err != nil {
		t.Fatal(err)
	}
	cur = get(t, r, cs, res, "ns", "d").(*appsv1.Deployment)
	if cur.Generation != 1 || cur.Status.Replicas != 3 || cur.Spec.Paused {
		t.Fatalf("status update: gen=%d status=%d paused=%v", cur.Generation, cur.Status.Replicas, cur.Spec.Paused)
	}
	// Metadata change: no generation bump. Spec change: bump.
	cur.Labels = map[string]string{"x": "y"}
	_, _ = r.Update(cs, res, cur, WriteOptions{})
	cur = get(t, r, cs, res, "ns", "d").(*appsv1.Deployment)
	if cur.Generation != 1 {
		t.Fatalf("metadata change bumped generation: %d", cur.Generation)
	}
	cur.Spec.Paused = true
	_, _ = r.Update(cs, res, cur, WriteOptions{})
	cur = get(t, r, cs, res, "ns", "d").(*appsv1.Deployment)
	if cur.Generation != 2 {
		t.Fatalf("spec change: generation %d", cur.Generation)
	}
	// No-op write keeps RV.
	before, _ := cs.Get(res.ID, "ns", "d")
	after, err := r.Update(cs, res, cur, WriteOptions{})
	if err != nil || after.RV != before.RV {
		t.Fatalf("no-op: %v %d->%d", err, before.RV, after.RV)
	}
	_ = o
}

func TestFinalizersAndGracefulPodDeletion(t *testing.T) {
	r, cs := setup(t)
	cmRes := cat.MustGVR("", "v1", "configmaps")
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "f", Namespace: "ns", Finalizers: []string{"x/y"}}}
	if _, err := r.Create(cs, cmRes, cm, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	_, deleted, err := r.Delete(cs, cmRes, "ns", "f", DeleteOptions{})
	if err != nil || deleted {
		t.Fatalf("finalizer delete: %v %v", err, deleted)
	}
	cur := get(t, r, cs, cmRes, "ns", "f").(*corev1.ConfigMap)
	if cur.DeletionTimestamp == nil {
		t.Fatal("no deletionTimestamp")
	}
	cur.Finalizers = nil
	if _, err := r.Update(cs, cmRes, cur, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get(cs, cmRes, "ns", "f"); !apierrors.IsNotFound(err) {
		t.Fatalf("object not removed after last finalizer: %v", err)
	}
	podRes := cat.MustGVR("", "v1", "pods")
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns"}, Spec: corev1.PodSpec{NodeName: "n", Containers: []corev1.Container{{Name: "c", Image: "i"}}}}
	if _, err := r.Create(cs, podRes, pod, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	_, deleted, err = r.Delete(cs, podRes, "ns", "p", DeleteOptions{})
	if err != nil || deleted {
		t.Fatalf("graceful pod delete: %v %v", err, deleted)
	}
	gp := get(t, r, cs, podRes, "ns", "p").(*corev1.Pod)
	if gp.DeletionGracePeriodSeconds == nil || *gp.DeletionGracePeriodSeconds != 30 {
		t.Fatalf("grace: %v", gp.DeletionGracePeriodSeconds)
	}
	zero := int64(0)
	if _, deleted, err := r.Delete(cs, podRes, "ns", "p", DeleteOptions{GracePeriod: &zero}); err != nil || !deleted {
		t.Fatalf("force delete: %v %v", err, deleted)
	}
}

func TestValidationAndNamespaceAdmission(t *testing.T) {
	r, cs := setup(t)
	res := cat.MustGVR("apps", "v1", "deployments")
	d := deploy()
	d.Spec.Template.Labels = map[string]string{"other": "x"}
	if _, err := r.Create(cs, res, d, WriteOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("selector mismatch: %v", err)
	}
	d = deploy()
	d.Namespace = "missing"
	if _, err := r.Create(cs, res, d, WriteOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("missing namespace: %v", err)
	}
	d = deploy()
	d.Name, d.GenerateName = "", "gen-"
	o, err := r.Create(cs, res, d, WriteOptions{})
	if err != nil || len(o.Name) != len("gen-")+5 {
		t.Fatalf("generateName: %v %q", err, o.Name)
	}
	svcRes := cat.MustGVR("", "v1", "services")
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "ns"}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}}
	if _, err := r.Create(cs, svcRes, svc, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	gs := get(t, r, cs, svcRes, "ns", "s").(*corev1.Service)
	if gs.Spec.ClusterIP == "" || gs.Spec.Type != corev1.ServiceTypeClusterIP || gs.Spec.Ports[0].TargetPort.IntVal != 80 {
		t.Fatalf("service defaults: %+v", gs.Spec)
	}
}
