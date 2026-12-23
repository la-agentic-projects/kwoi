package integration

import (
	"bytes"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/storage"
)

// dictionaryCluster creates a cluster with the example applications (Deployments, Services,
// ConfigMaps, a CRD with a custom resource) plus a StatefulSet, a DaemonSet and a Job, and
// returns its objects grouped by resource, in name order.
func dictionaryCluster(t *testing.T) (*cluster.Cluster, map[string][][]byte) {
	c, rc := newCluster(t, 3)
	for _, dir := range []string{"app-0", "app-1", "crd-app"} {
		eventually(t, 10*time.Second, "apply "+dir, func() (bool, error) { // the CR waits for its CRD
			_, err := kubectl(t, c, "apply", "-f", "../../examples/argocd/repo/apps/"+dir)
			return err == nil, nil
		})
	}
	for _, m := range []string{`
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db, namespace: default}
spec:
  serviceName: db
  replicas: 2
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec: {containers: [{name: db, image: "postgres:17", ports: [{containerPort: 5432}]}]}
  volumeClaimTemplates:
  - metadata: {name: data}
    spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}`, `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: agent, namespace: kube-system}
spec:
  selector: {matchLabels: {app: agent}}
  template:
    metadata: {labels: {app: agent}}
    spec: {containers: [{name: agent, image: "agent:1.0"}]}`, `
apiVersion: batch/v1
kind: Job
metadata: {name: migrate, namespace: default}
spec:
  template:
    spec: {restartPolicy: Never, containers: [{name: migrate, image: "migrate:1.0"}]}`} {
		f := t.TempDir() + "/m.yaml"
		if err := os.WriteFile(f, []byte(m), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := kubectl(t, c, "apply", "-f", f); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	cs, _ := clients(t, rc)
	eventually(t, 30*time.Second, "pods ready", func() (bool, error) {
		l, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		ready, jobs := 0, 0
		for _, p := range l.Items {
			if p.Labels["job-name"] != "" {
				jobs++
			}
			for _, cond := range p.Status.Conditions {
				if cond.Type == "Ready" && cond.Status == "True" {
					ready++
				}
			}
		}
		return jobs > 0 && ready == len(l.Items)-jobs && ready >= 8, nil
	})
	out := map[string][][]byte{}
	for _, r := range c.Resources().Base.All() {
		l, err := c.Store.List(r.ID, memoryListAll)
		if err != nil {
			continue
		}
		items := l.Items
		sort.Slice(items, func(i, j int) bool {
			return items[i].Namespace+"/"+items[i].Name < items[j].Namespace+"/"+items[j].Name
		})
		for _, o := range items {
			out[r.GVR.Resource] = append(out[r.GVR.Resource], o.Bytes())
		}
	}
	return c, out
}

// TestStorageDictionary checks that the embedded dictionary (internal/storage/objects.dict)
// compresses typical objects well. KWOI_UPDATE_DICT=1 regenerates it from a simulated cluster:
// up to two objects of every resource, most frequent kinds (pods) last, since zstd finds
// matches near the end of the dictionary more cheaply.
func TestStorageDictionary(t *testing.T) {
	_, objs := dictionaryCluster(t)
	if os.Getenv("KWOI_UPDATE_DICT") == "1" {
		order := []string{}
		for r := range objs {
			order = append(order, r)
		}
		weight := map[string]int{"pods": 9, "replicasets": 8, "deployments": 7, "endpointslices": 6, "endpoints": 5, "services": 4, "configmaps": 3}
		sort.Slice(order, func(i, j int) bool {
			if weight[order[i]] != weight[order[j]] {
				return weight[order[i]] < weight[order[j]]
			}
			return order[i] < order[j]
		})
		var dict bytes.Buffer
		for _, r := range order {
			for i, b := range objs[r] {
				if i == 2 {
					break
				}
				dict.Write(b)
			}
		}
		if err := os.WriteFile("../../internal/storage/objects.dict", dict.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote dictionary: %d bytes from %d resources; rebuild before measuring", dict.Len(), len(order))
		return
	}
	// Measure against a second cluster, so names and UIDs differ from any dictionary source.
	_, eval := dictionaryCluster(t)
	if !storage.CompressionEnabled() {
		t.Fatal("compression is the default")
	}
	dict, err := os.ReadFile("../../internal/storage/objects.dict")
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderCRC(false), zstd.WithZeroFrames(true), zstd.WithEncoderDictRaw(0x6b776f69, dict))
	var raw, comp int
	for r, items := range eval {
		var rr, rc int
		for _, b := range items {
			rr += len(b)
			rc += len(enc.EncodeAll(b, nil))
		}
		raw, comp = raw+rr, comp+rc
		if r == "pods" && float64(rr)/float64(rc) < 5 {
			t.Errorf("pods compress %.1fx, want >= 5x (regenerate the dictionary?)", float64(rr)/float64(rc))
		}
	}
	t.Logf("all objects: %d -> %d bytes (%.1fx)", raw, comp, float64(raw)/float64(comp))
	if float64(raw)/float64(comp) < 4 {
		t.Errorf("objects compress %.1fx, want >= 4x", float64(raw)/float64(comp))
	}
}
