package integration

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

var ctx = context.Background()

func TestDiscoveryAndVersion(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	v, err := cs.Discovery().ServerVersion()
	if err != nil || v.GitVersion == "" {
		t.Fatalf("version: %v %+v", err, v)
	}
	groups, resources, err := cs.Discovery().ServerGroupsAndResources()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) < 10 {
		t.Fatalf("expected API groups, got %d", len(groups))
	}
	found := map[string]bool{}
	for _, l := range resources {
		for _, r := range l.APIResources {
			found[l.GroupVersion+"/"+r.Name] = true
		}
	}
	for _, want := range []string{"v1/pods", "v1/pods/status", "apps/v1/deployments", "apps/v1/deployments/scale", "v1/namespaces", "v1/nodes"} {
		if !found[want] {
			t.Errorf("discovery lacks %s", want)
		}
	}
	if _, err := cs.Discovery().OpenAPISchema(); err != nil {
		t.Fatalf("openapi v2 (protobuf): %v", err)
	}
	paths, err := cs.Discovery().OpenAPIV3().Paths()
	if err != nil {
		t.Fatal(err)
	}
	gv, ok := paths["apis/apps/v1"]
	if !ok {
		t.Fatal("openapi v3 lacks apis/apps/v1")
	}
	if _, err := gv.Schema("application/json"); err != nil {
		t.Fatalf("openapi v3 schema through path prefix: %v", err)
	}
}

func TestCRUDAndIsolation(t *testing.T) {
	_, rcA := newCluster(t, 0)
	_, rcB := newCluster(t, 0)
	a, _ := clients(t, rcA)
	b, _ := clients(t, rcB)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "shared-name"}, Data: map[string]string{"k": "a"}}
	created, err := a.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if created.UID == "" || created.ResourceVersion == "" || created.CreationTimestamp.IsZero() {
		t.Fatalf("missing system metadata: %+v", created.ObjectMeta)
	}
	if _, err := b.CoreV1().ConfigMaps("default").Get(ctx, "shared-name", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster B sees cluster A's object: %v", err)
	}
	cm.Data["k"] = "b"
	if _, err := b.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	got, _ := a.CoreV1().ConfigMaps("default").Get(ctx, "shared-name", metav1.GetOptions{})
	if got.Data["k"] != "a" {
		t.Fatalf("isolation broken: %v", got.Data)
	}
	if _, err := a.CoreV1().ConfigMaps("default").Create(ctx, created, metav1.CreateOptions{}); !apierrors.IsAlreadyExists(err) {
		t.Fatalf("want AlreadyExists, got %v", err)
	}
	// Optimistic concurrency.
	upd := got.DeepCopy()
	upd.Data["k"] = "a2"
	u1, err := a.CoreV1().ConfigMaps("default").Update(ctx, upd, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CoreV1().ConfigMaps("default").Update(ctx, upd, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("stale update: want Conflict, got %v", err)
	}
	// No-op update keeps the resourceVersion.
	u2, err := a.CoreV1().ConfigMaps("default").Update(ctx, u1, metav1.UpdateOptions{})
	if err != nil || u2.ResourceVersion != u1.ResourceVersion {
		t.Fatalf("no-op update changed RV: %v %s->%s", err, u1.ResourceVersion, u2.ResourceVersion)
	}
	// Dry run does not persist.
	dry := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "dry"}}
	if _, err := a.CoreV1().ConfigMaps("default").Create(ctx, dry, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CoreV1().ConfigMaps("default").Get(ctx, "dry", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("dry-run persisted: %v", err)
	}
	// Namespace must exist.
	_, err = a.CoreV1().ConfigMaps("missing").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("create in missing namespace: want NotFound, got %v", err)
	}
	// Validation.
	_, err = a.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "Bad_Name"}}, metav1.CreateOptions{})
	if !apierrors.IsInvalid(err) {
		t.Fatalf("want Invalid, got %v", err)
	}
	if err := a.CoreV1().ConfigMaps("default").Delete(ctx, "shared-name", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CoreV1().ConfigMaps("default").Get(ctx, "shared-name", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("want NotFound after delete, got %v", err)
	}
	if _, err := b.CoreV1().ConfigMaps("default").Get(ctx, "shared-name", metav1.GetOptions{}); err != nil {
		t.Fatalf("deleting in A affected B: %v", err)
	}
}

func TestAuthentication(t *testing.T) {
	cA, rcA := newCluster(t, 0)
	cB, _ := newCluster(t, 0)
	cfg := *rcA
	cfg.BearerToken = cB.Token()
	cs, _ := clients(t, &cfg)
	if _, err := cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); !apierrors.IsUnauthorized(err) {
		t.Fatalf("cluster B token on cluster A: want 401, got %v", err)
	}
	cfg.BearerToken = ""
	cs, _ = clients(t, &cfg)
	if _, err := cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); !apierrors.IsUnauthorized(err) {
		t.Fatalf("anonymous: want 401, got %v", err)
	}
	// Plain HTTPS without client-go, with the admin token: admin tokens grant no cluster access.
	req, _ := http.NewRequest(http.MethodGet, sim.Server.ClusterURL(cA.Name)+"/api/v1/namespaces", nil)
	req.Header.Set("Authorization", "Bearer "+sim.Server.AdminToken())
	resp, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("admin token on cluster API: want 401, got %d", resp.StatusCode)
	}
	// Deleted cluster: credentials stop working.
	old := cA.Token()
	if err := sim.Clusters.Delete(cA.Name); err != nil {
		t.Fatal(err)
	}
	cfg.BearerToken = old
	cs, _ = clients(t, &cfg)
	if _, err := cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("deleted cluster: want 404, got %v", err)
	}
}

func TestPatchTypesAndSubresources(t *testing.T) {
	_, rc := newCluster(t, 1)
	cs, _ := clients(t, rc)
	cm, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Data: map[string]string{"a": "1"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	patches := []struct {
		pt   types.PatchType
		body string
	}{
		{types.MergePatchType, `{"data":{"b":"2"}}`},
		{types.JSONPatchType, `[{"op":"add","path":"/data/c","value":"3"}]`},
		{types.StrategicMergePatchType, `{"data":{"d":"4"}}`},
	}
	for _, p := range patches {
		if cm, err = cs.CoreV1().ConfigMaps("default").Patch(ctx, "p", p.pt, []byte(p.body), metav1.PatchOptions{}); err != nil {
			t.Fatalf("%s: %v", p.pt, err)
		}
	}
	if len(cm.Data) != 4 {
		t.Fatalf("patched data: %v", cm.Data)
	}
	_, err = cs.CoreV1().ConfigMaps("default").Patch(ctx, "p", types.JSONPatchType, []byte(`[{"op":"test","path":"/data/a","value":"x"}]`), metav1.PatchOptions{})
	if err == nil {
		t.Fatal("failing JSON patch test op succeeded")
	}
	// Strategic merge on a list with merge key (containers by name).
	d := newDeployment("sm", 1)
	if _, err := cs.AppsV1().Deployments("default").Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	pd, err := cs.AppsV1().Deployments("default").Patch(ctx, "sm", types.StrategicMergePatchType,
		[]byte(`{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"nginx:2"}]}}}}`), metav1.PatchOptions{})
	if err != nil || len(pd.Spec.Template.Spec.Containers) != 1 || pd.Spec.Template.Spec.Containers[0].Image != "nginx:2" {
		t.Fatalf("SMP containers: %v %+v", err, pd.Spec.Template.Spec.Containers)
	}
	if pd.Generation != 2 {
		t.Fatalf("generation after spec change: %d", pd.Generation)
	}
	// Status is ignored on main resource updates; metadata-only changes keep the generation.
	var u *appsv1.Deployment
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, err := cs.AppsV1().Deployments("default").Get(ctx, "sm", metav1.GetOptions{})
		if err != nil {
			return err
		}
		cur.Status.Replicas = 42
		cur.Labels = map[string]string{"x": "y"}
		u, err = cs.AppsV1().Deployments("default").Update(ctx, cur, metav1.UpdateOptions{})
		return err
	})
	if err != nil || u.Status.Replicas == 42 || u.Generation != 2 || u.Labels["x"] != "y" {
		t.Fatalf("status leaked into main update: %v %+v gen=%d", err, u.Status, u.Generation)
	}
	// Scale subresource (the deployment controller may write status in between: retry like
	// kubectl scale does on conflicts).
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sc, err := cs.AppsV1().Deployments("default").GetScale(ctx, "sm", metav1.GetOptions{})
		if err != nil {
			return err
		}
		sc.Spec.Replicas = 4
		_, err = cs.AppsV1().Deployments("default").UpdateScale(ctx, "sm", sc, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := cs.AppsV1().Deployments("default").Get(ctx, "sm", metav1.GetOptions{})
	if *got.Spec.Replicas != 4 {
		t.Fatalf("scale not applied: %d", *got.Spec.Replicas)
	}
}

func TestServerSideApply(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	cmApply := func(manager, value string, force bool) (*corev1.ConfigMap, error) {
		body := fmt.Sprintf(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"ssa"},"data":{"key":%q}}`, value)
		return cs.CoreV1().ConfigMaps("default").Patch(ctx, "ssa", types.ApplyPatchType, []byte(body), metav1.PatchOptions{FieldManager: manager, Force: &force})
	}
	cm, err := cmApply("alice", "1", false)
	if err != nil {
		t.Fatal(err)
	}
	if cm.Data["key"] != "1" || len(cm.ManagedFields) != 1 || cm.ManagedFields[0].Manager != "alice" || cm.ManagedFields[0].Operation != metav1.ManagedFieldsOperationApply {
		t.Fatalf("create by apply: %+v %+v", cm.Data, cm.ManagedFields)
	}
	if _, err := cmApply("bob", "2", false); !apierrors.IsConflict(err) {
		t.Fatalf("conflicting apply: want 409, got %v", err)
	}
	cm, err = cmApply("bob", "2", true)
	if err != nil || cm.Data["key"] != "2" {
		t.Fatalf("forced apply: %v %+v", err, cm.Data)
	}
	// A non-apply update keeps ownership information and records an Update entry.
	cm.Data["other"] = "x"
	cm, err = cs.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{FieldManager: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	managers := map[string]bool{}
	for _, mf := range cm.ManagedFields {
		managers[mf.Manager+"/"+string(mf.Operation)] = true
	}
	if !managers["bob/Apply"] || !managers["carol/Update"] {
		t.Fatalf("managedFields after update: %+v", cm.ManagedFields)
	}
	// Applying a Deployment (typed schema incl. list merge keys) and removing a field.
	d := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"ssa-d","labels":{"a":"b","drop":"me"}},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"x"}},"template":{"metadata":{"labels":{"app":"x"}},"spec":{"containers":[{"name":"c","image":"nginx:1"}]}}}}`
	if _, err := cs.AppsV1().Deployments("default").Patch(ctx, "ssa-d", types.ApplyPatchType, []byte(d), metav1.PatchOptions{FieldManager: "ci"}); err != nil {
		t.Fatal(err)
	}
	d2 := strings.Replace(strings.Replace(d, `,"drop":"me"`, "", 1), "nginx:1", "nginx:2", 1)
	dep, err := cs.AppsV1().Deployments("default").Patch(ctx, "ssa-d", types.ApplyPatchType, []byte(d2), metav1.PatchOptions{FieldManager: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := dep.Labels["drop"]; ok || dep.Spec.Template.Spec.Containers[0].Image != "nginx:2" || dep.Generation != 2 {
		t.Fatalf("re-apply: labels=%v image=%s gen=%d", dep.Labels, dep.Spec.Template.Spec.Containers[0].Image, dep.Generation)
	}
	// List-map keys with defaulted fields: ports without protocol (defaults to TCP) must not be
	// duplicated when re-applied, also in a dry run (Argo CD's server-side diff).
	pd := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"ssa-ports"},"spec":{"selector":{"matchLabels":{"app":"p"}},"template":{"metadata":{"labels":{"app":"p"}},"spec":{"containers":[{"name":"c","image":"nginx","ports":[{"containerPort":8080,"name":"http"},{"containerPort":8081,"name":"metrics"}]}]}}}}`
	for i, dry := range []bool{false, false, true} {
		opts := metav1.PatchOptions{FieldManager: "argocd-controller"}
		if dry {
			opts.DryRun = []string{metav1.DryRunAll}
		}
		dep, err := cs.AppsV1().Deployments("default").Patch(ctx, "ssa-ports", types.ApplyPatchType, []byte(pd), opts)
		if err != nil {
			t.Fatal(err)
		}
		if ports := dep.Spec.Template.Spec.Containers[0].Ports; len(ports) != 2 || ports[0].Protocol != corev1.ProtocolTCP {
			t.Fatalf("apply %d (dryRun=%v): ports %+v", i, dry, ports)
		}
	}
	if _, err := cs.CoreV1().ConfigMaps("default").Patch(ctx, "nofm", types.ApplyPatchType, []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"nofm"}}`), metav1.PatchOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("apply without fieldManager: want 422, got %v", err)
	}
}

func newDeployment(name string, replicas int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "nginx:1"}}},
			},
		},
	}
}

func TestListSelectorsAndPagination(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	for i := 0; i < 25; i++ {
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("cm-%02d", i), Labels: map[string]string{"parity": strconv.Itoa(i % 2)}}}
		if _, err := cs.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{LabelSelector: "parity=1"})
	if err != nil || len(l.Items) != 12 {
		t.Fatalf("label selector: %v %d", err, len(l.Items))
	}
	l, err = cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=cm-03"})
	if err != nil || len(l.Items) != 1 {
		t.Fatalf("field selector: %v %d", err, len(l.Items))
	}
	if _, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{FieldSelector: "spec.nope=1"}); !apierrors.IsBadRequest(err) {
		t.Fatalf("unsupported field selector: want 400, got %v", err)
	}
	seen := map[string]bool{}
	opts := metav1.ListOptions{Limit: 7}
	pages := 0
	for {
		l, err := cs.CoreV1().ConfigMaps("default").List(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, it := range l.Items {
			if seen[it.Name] {
				t.Fatalf("duplicate %s across pages", it.Name)
			}
			seen[it.Name] = true
		}
		if l.Continue == "" {
			break
		}
		opts.Continue = l.Continue
	}
	// 25 created + kube-root-ca.crt
	if len(seen) != 26 || pages != 4 {
		t.Fatalf("pagination: %d items in %d pages", len(seen), pages)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	if _, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "counter"}, Data: map[string]string{"n": "0"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	const workers, iters = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				err := retry.RetryOnConflict(wait.Backoff{Steps: 1000, Duration: time.Millisecond, Jitter: 1}, func() error {
					cm, err := cs.CoreV1().ConfigMaps("default").Get(ctx, "counter", metav1.GetOptions{})
					if err != nil {
						return err
					}
					n, _ := strconv.Atoi(cm.Data["n"])
					cm.Data["n"] = strconv.Itoa(n + 1)
					_, err = cs.CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{})
					return err
				})
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	cm, _ := cs.CoreV1().ConfigMaps("default").Get(ctx, "counter", metav1.GetOptions{})
	if cm.Data["n"] != strconv.Itoa(workers*iters) {
		t.Fatalf("lost updates: %s != %d", cm.Data["n"], workers*iters)
	}
}

func TestUnsupportedResourceAndVerbs(t *testing.T) {
	_, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	r := cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/namespaces/default/replicationcontrollers").Do(ctx)
	if !apierrors.IsNotFound(r.Error()) {
		t.Fatalf("unsupported resource: want 404, got %v", r.Error())
	}
	r = cs.CoreV1().RESTClient().Post().AbsPath("/api/v1/namespaces/default/pods/x/exec").Do(ctx)
	if r.Error() == nil {
		t.Fatal("pods/exec must not succeed")
	}
	_ = schema.GroupResource{}
	var _ kubernetes.Interface = cs
}
