package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/cluster"
)

const seedCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {plural: widgets, singular: widget, kind: Widget}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        properties:
          spec: {type: object, properties: {size: {type: integer}}}
`

// The CR comes first in its file: the loader orders CRDs before other objects.
const seedObjects = `apiVersion: example.com/v1
kind: Widget
metadata: {name: w1, namespace: team-a}
spec: {size: 3}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: no-namespace, uid: 1234, resourceVersion: "99"}
data: {k: v}
---
apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: Secret
  metadata: {name: s1, namespace: team-b}
  stringData: {password: x}
`

func writeProfile(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func startSeedApp(t *testing.T, dataDir string, profiles map[string][]string) (*App, error) {
	cfg := DefaultConfig()
	cfg.API.Listen = "127.0.0.1:0"
	cfg.API.DataDir = dataDir
	cfg.CompactInterval = 0
	cfg.SeedProfiles = profiles
	return Start(cfg, nil)
}

func dynFor(a *App, c *cluster.Cluster) dynamic.Interface {
	return dynamic.NewForConfigOrDie(&rest.Config{Host: a.Server.URL() + "/clusters/" + c.Name, BearerToken: c.Token(),
		TLSClientConfig: rest.TLSClientConfig{CAData: a.Server.CA.CertPEM}})
}

var (
	widgetsGVR = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}
	cmGVR      = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	secretGVR  = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

func checkSeeded(t *testing.T, a *App, c *cluster.Cluster) {
	t.Helper()
	ctx := context.Background()
	d := dynFor(a, c)
	w, err := d.Resource(widgetsGVR).Namespace("team-a").Get(ctx, "w1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("%s: custom resource from the profile: %v", c.Name, err)
	}
	if n, _, _ := unstructuredInt(w.Object, "spec", "size"); n != 3 {
		t.Errorf("%s: widget size %d", c.Name, n)
	}
	cm, err := d.Resource(cmGVR).Namespace("default").Get(ctx, "no-namespace", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("%s: ConfigMap without namespace (default): %v", c.Name, err)
	}
	if cm.GetUID() == "1234" {
		t.Errorf("%s: exported uid kept", c.Name)
	}
	if _, err := d.Resource(secretGVR).Namespace("team-b").Get(ctx, "s1", metav1.GetOptions{}); err != nil {
		t.Errorf("%s: Secret from a List in a namespace the profile does not declare: %v", c.Name, err)
	}
}

func unstructuredInt(o map[string]any, path ...string) (int64, bool, error) {
	cur := any(o)
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return 0, false, nil
		}
		cur = m[p]
	}
	switch v := cur.(type) {
	case int64:
		return v, true, nil
	case float64:
		return int64(v), true, nil
	}
	return 0, false, nil
}

func TestSeedProfileAppliedOnCreateResetRestore(t *testing.T) {
	prof := writeProfile(t, map[string]string{"b-objects.yaml": seedObjects, "a/crd.yaml": seedCRD})
	dataDir := t.TempDir()
	a, err := startSeedApp(t, dataDir, map[string][]string{"realistic": {prof}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.Clusters.Defaults()
	cfg.SeedProfile = "realistic"
	c, err := a.Clusters.Create("seeded", cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkSeeded(t, a, c)
	plain, err := a.Clusters.Create("plain", a.Clusters.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dynFor(a, plain).Resource(cmGVR).Namespace("default").Get(context.Background(), "no-namespace", metav1.GetOptions{}); err == nil {
		t.Error("cluster without a profile got seed objects")
	}

	// Reset removes everything and bootstraps again, including the profile.
	if err := a.Clusters.Reset("seeded"); err != nil {
		t.Fatal(err)
	}
	checkSeeded(t, a, c)

	// Unknown profiles are rejected at creation.
	bad := a.Clusters.Defaults()
	bad.SeedProfile = "missing"
	if _, err := a.Clusters.Create("bad", bad); err == nil || !strings.Contains(err.Error(), "unknown seed profile") {
		t.Fatalf("unknown profile: %v", err)
	}
	stopTestApp(t, a)

	// Restored clusters are seeded again.
	b, err := startSeedApp(t, dataDir, map[string][]string{"realistic": {prof}})
	if err != nil {
		t.Fatal(err)
	}
	defer stopTestApp(t, b)
	rc, ok := b.Clusters.Get("seeded")
	if !ok {
		t.Fatal("seeded cluster not restored")
	}
	checkSeeded(t, b, rc)
}

func TestSeedProfileCheckedAtStartup(t *testing.T) {
	cases := map[string]map[string]string{
		"custom resource without its CRD": {"o.yaml": "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w, namespace: x}\n"},
		"object violating its CRD schema": {"crd.yaml": seedCRD, "o.yaml": "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w, namespace: x}\nspec: {size: big}\n"},
		"no manifests":                    {"readme.txt": "nothing"},
		"missing name":                    {"o.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {}\n"},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			a, err := startSeedApp(t, "", map[string][]string{"broken": {writeProfile(t, files)}})
			if err == nil {
				stopTestApp(t, a)
				t.Fatal("server started with a broken seed profile")
			}
			t.Log(err)
		})
	}
}

// A restored cluster whose profile is no longer loaded stops the server with a clear error.
func TestRestoreNeedsSeedProfile(t *testing.T) {
	prof := writeProfile(t, map[string]string{"crd.yaml": seedCRD})
	dataDir := t.TempDir()
	a, err := startSeedApp(t, dataDir, map[string][]string{"p": {prof}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.Clusters.Defaults()
	cfg.SeedProfile = "p"
	if _, err := a.Clusters.Create("c", cfg); err != nil {
		t.Fatal(err)
	}
	stopTestApp(t, a)
	if b, err := startSeedApp(t, dataDir, nil); err == nil || !strings.Contains(err.Error(), "unknown seed profile") {
		if err == nil {
			stopTestApp(t, b)
		}
		t.Fatalf("restart without the profile: %v", err)
	}
}
