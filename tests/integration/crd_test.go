package integration

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	"kwoi.dev/kwoi/internal/cluster"
)

var (
	crdGVR      = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	widgetGVR   = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	widgetAlpha = schema.GroupVersionResource{Group: "example.com", Version: "v1alpha1", Resource: "widgets"}
	gadgetGVR   = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "gadgets"}
)

const widgetCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {plural: widgets, singular: widget, kind: Widget, shortNames: [wd]}
  versions:
  - name: v1alpha1
    served: true
    storage: false
    schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}
  - name: v1
    served: true
    storage: true
    subresources: {status: {}}
    schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}
    additionalPrinterColumns:
    - {name: Size, type: integer, jsonPath: .spec.size}
    - {name: Color, type: string, jsonPath: .spec.color}
`

const gadgetCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: gadgets.example.com}
spec:
  group: example.com
  scope: Cluster
  names: {plural: gadgets, kind: Gadget}
  versions:
  - {name: v1, served: true, storage: true, schema: {openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}}}
`

func fromYAML(t *testing.T, s string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(s), &u.Object); err != nil {
		t.Fatal(err)
	}
	return u
}

func installCRD(t *testing.T, dc dynamic.Interface, manifest string) {
	t.Helper()
	crd := fromYAML(t, manifest)
	if _, err := dc.Resource(crdGVR).Create(ctx, crd, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, crd.GetName()+" Established", func() (bool, error) {
		u, err := dc.Resource(crdGVR).Get(ctx, crd.GetName(), metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
		for _, c := range conds {
			m := c.(map[string]any)
			if m["type"] == "Established" && m["status"] == "True" {
				return true, nil
			}
		}
		return false, nil
	})
}

func widget(name string, size int64) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{"name": name, "labels": map[string]any{"tier": "a"}},
		"spec":     map[string]any{"size": size, "color": "blue"},
	}}
	return u
}

func TestCustomResources(t *testing.T) {
	c, rc := newCluster(t, 0)
	_, rcOther := newCluster(t, 0)
	cs, dc := clients(t, rc)
	_, dcOther := clients(t, rcOther)
	installCRD(t, dc, widgetCRD)
	installCRD(t, dc, gadgetCRD)

	// Discovery (aggregated and legacy) includes the custom group, versions and subresources.
	l, err := cs.Discovery().ServerResourcesForGroupVersion("example.com/v1")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, r := range l.APIResources {
		names[r.Name] = true
	}
	if !names["widgets"] || !names["widgets/status"] || !names["gadgets"] {
		t.Fatalf("discovery: %v", names)
	}
	groups, err := cs.Discovery().ServerGroups()
	if err != nil {
		t.Fatal(err)
	}
	preferred := ""
	for _, g := range groups.Groups {
		if g.Name == "example.com" {
			preferred = g.PreferredVersion.Version
		}
	}
	if preferred != "v1" {
		t.Fatalf("preferred version %q", preferred)
	}

	w := dc.Resource(widgetGVR).Namespace("default")
	watcher, err := w.Watch(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Stop()
	created, err := w.Create(ctx, widget("w1", 3), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if created.GetGeneration() != 1 || created.GetUID() == "" || created.GetAPIVersion() != "example.com/v1" {
		t.Fatalf("created: %+v", created.Object)
	}
	select {
	case ev := <-watcher.ResultChan():
		if ev.Type != watch.Added {
			t.Fatalf("watch: %s", ev.Type)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no watch event for custom resource")
	}
	// Both served versions read the same object.
	alpha, err := dc.Resource(widgetAlpha).Namespace("default").Get(ctx, "w1", metav1.GetOptions{})
	if err != nil || alpha.GetAPIVersion() != "example.com/v1alpha1" {
		t.Fatalf("v1alpha1 view: %v %v", err, alpha)
	}
	// Status subresource: main updates ignore status; status updates keep spec/generation.
	_ = unstructured.SetNestedField(created.Object, "Ready", "status", "phase")
	_ = unstructured.SetNestedField(created.Object, int64(4), "spec", "size")
	u, err := w.Update(ctx, created, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := unstructured.NestedString(u.Object, "status", "phase"); found || u.GetGeneration() != 2 {
		t.Fatalf("main update: status leaked or generation %d", u.GetGeneration())
	}
	_ = unstructured.SetNestedField(u.Object, "Ready", "status", "phase")
	_ = unstructured.SetNestedField(u.Object, int64(99), "spec", "size")
	st, err := w.UpdateStatus(ctx, u, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	size, _, _ := unstructured.NestedInt64(st.Object, "spec", "size")
	phase, _, _ := unstructured.NestedString(st.Object, "status", "phase")
	if size != 4 || phase != "Ready" || st.GetGeneration() != 2 {
		t.Fatalf("status update: size=%d phase=%s gen=%d", size, phase, st.GetGeneration())
	}
	// Patches: merge ok, strategic merge 415 (as kube-apiserver for custom resources), apply ok.
	if _, err := w.Patch(ctx, "w1", types.MergePatchType, []byte(`{"spec":{"color":"red"}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Patch(ctx, "w1", types.StrategicMergePatchType, []byte(`{"spec":{"color":"red"}}`), metav1.PatchOptions{}); !apierrors.IsUnsupportedMediaType(err) {
		t.Fatalf("SMP on custom resource: want 415, got %v", err)
	}
	if _, err := w.Patch(ctx, "w2", types.ApplyPatchType, []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"w2"},"spec":{"size":1}}`), metav1.PatchOptions{FieldManager: "ci"}); err != nil {
		t.Fatalf("apply custom resource: %v", err)
	}
	lst, err := w.List(ctx, metav1.ListOptions{LabelSelector: "tier=a"})
	if err != nil || len(lst.Items) != 1 {
		t.Fatalf("label selector list: %v %d", err, len(lst.Items))
	}
	// Cluster-scoped custom resource.
	g := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Gadget", "metadata": map[string]any{"name": "g1"}}}
	if _, err := dc.Resource(gadgetGVR).Create(ctx, g, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// Isolation: the other cluster does not serve the custom resource.
	if _, err := dcOther.Resource(widgetGVR).Namespace("default").List(ctx, metav1.ListOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("other cluster serves widgets: %v", err)
	}

	// Garbage collection across built-in owner and custom dependent.
	owner, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "owner"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dep := widget("owned", 1)
	dep.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "owner", UID: owner.UID}})
	if _, err := w.Create(ctx, dep, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cs.CoreV1().ConfigMaps("default").Delete(ctx, "owner", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "custom dependent garbage collected", func() (bool, error) {
		_, err := w.Get(ctx, "owned", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})

	// kubectl: printer columns.
	out, err := kubectl(t, c, "get", "widgets")
	if err != nil || !strings.Contains(out, "SIZE") || !strings.Contains(out, "COLOR") || !strings.Contains(out, "red") {
		t.Fatalf("kubectl get widgets: %v\n%s", err, out)
	}

	// Namespace deletion removes custom resources in it.
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "crs"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dc.Resource(widgetGVR).Namespace("crs").Create(ctx, widget("in-ns", 1), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := cs.CoreV1().Namespaces().Delete(ctx, "crs", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "namespace with custom resources removed", func() (bool, error) {
		_, err := cs.CoreV1().Namespaces().Get(ctx, "crs", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})

	// CRD deletion deletes instances, then the CRD, then stops serving the resource.
	if err := dc.Resource(crdGVR).Delete(ctx, "widgets.example.com", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "CRD removed and resource unserved", func() (bool, error) {
		_, err := dc.Resource(crdGVR).Get(ctx, "widgets.example.com", metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			return false, err
		}
		_, err = w.List(ctx, metav1.ListOptions{})
		return apierrors.IsNotFound(err), err
	})
	if n := customObjects(c); n != 1 { // only gadget g1 remains
		t.Fatalf("custom objects left: %d", n)
	}
	// Recreating the CRD serves an empty collection.
	installCRD(t, dc, widgetCRD)
	if l, err := w.List(ctx, metav1.ListOptions{}); err != nil || len(l.Items) != 0 {
		t.Fatalf("recreated CRD: %v %v", err, l)
	}
}

func customObjects(c *cluster.Cluster) int {
	n := 0
	base := c.Resources().Base.Len()
	for _, r := range c.Resources().Custom() {
		if int(r.ID) >= base && r.GVR.Version == "v1" {
			lr, _ := c.Store.List(r.ID, memoryListAll)
			n += len(lr.Items)
		}
	}
	return n
}

func TestCRDValidation(t *testing.T) {
	_, rc := newCluster(t, 0)
	_, dc := clients(t, rc)
	bad := fromYAML(t, strings.Replace(gadgetCRD, "name: gadgets.example.com", "name: wrong.example.com", 1))
	if _, err := dc.Resource(crdGVR).Create(ctx, bad, metav1.CreateOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("CRD name mismatch: want Invalid, got %v", err)
	}
	noStorage := fromYAML(t, strings.Replace(gadgetCRD, "storage: true", "storage: false", 1))
	if _, err := dc.Resource(crdGVR).Create(ctx, noStorage, metav1.CreateOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("CRD without storage version: want Invalid, got %v", err)
	}
}

// TestCRDProtobufClient: operators that install their own CRDs (e.g. the OCM klusterlet
// operator) use the typed apiextensions clientset with protobuf request bodies, as kube-apiserver
// accepts them; the response may be JSON (Accept lists both).
func TestCRDProtobufClient(t *testing.T) {
	_, rc := newCluster(t, 0)
	pc := rest.CopyConfig(rc)
	pc.ContentType = "application/vnd.kubernetes.protobuf"
	pc.AcceptContentTypes = "application/vnd.kubernetes.protobuf,application/json"
	ac, err := apiextclient.NewForConfig(pc)
	if err != nil {
		t.Fatal(err)
	}
	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "probes.example.com", Labels: map[string]string{"via": "protobuf"}},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "example.com", Scope: apiextensionsv1.NamespaceScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "probes", Singular: "probe", Kind: "Probe"},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{
						"spec": {Type: "object", XPreserveUnknownFields: ptr.To(true)}}}}}},
		},
	}
	got, err := ac.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, crd, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create CRD with a protobuf body: %v", err)
	}
	if got.Labels["via"] != "protobuf" || got.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Type != "object" {
		t.Fatalf("CRD content lost in transcoding: %+v", got)
	}
	eventually(t, 5*time.Second, "CRD Established", func() (bool, error) {
		c, err := ac.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crd.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		for _, cond := range c.Status.Conditions {
			if cond.Type == apiextensionsv1.Established && cond.Status == apiextensionsv1.ConditionTrue {
				return true, nil
			}
		}
		return false, nil
	})
	got, err = ac.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, crd.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got.Spec.Names.ShortNames = []string{"pb"}
	if _, err := ac.ApiextensionsV1().CustomResourceDefinitions().Update(ctx, got, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update CRD with a protobuf body: %v", err)
	}
	_, dc := clients(t, rc)
	u, err := dc.Resource(crdGVR).Get(ctx, crd.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sn, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "names", "shortNames"); len(sn) != 1 || sn[0] != "pb" {
		t.Fatalf("update not stored: %v", sn)
	}
}
