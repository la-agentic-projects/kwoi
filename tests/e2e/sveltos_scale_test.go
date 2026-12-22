package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"kwoi.dev/kwoi/internal/apiserver"
)

const (
	scaleNS      = "sveltos-scale"
	scaleProfile = "scale-web"
	scaleLabel   = "kwoi.dev/sveltos-scale"
	shardKey     = "sharding.projectsveltos.io/key"
	scaleAppNS   = "scale-web"
)

var (
	secretGVR        = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	sveltosStages    = map[int]int{1: 1, 2: 10, 3: 100, 4: 1000, 5: 5000}
	scalePolicyYAML  = "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: " + scaleAppNS + "\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: " + scaleAppNS + "\nspec:\n  replicas: %d\n  selector:\n    matchLabels: {app: web}\n  template:\n    metadata:\n      labels: {app: web}\n    spec:\n      containers:\n        - name: web\n          image: nginx:1.27\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: web\n  namespace: " + scaleAppNS + "\nspec:\n  selector: {app: web}\n  ports: [{port: 80}]\n"
	sveltosNamespace = "projectsveltos"
)

// SveltosStageResult is written to docs/benchmarks/results for each Sveltos scale stage.
type SveltosStageResult struct {
	Stage                int                `json:"stage"`
	Clusters             int                `json:"clusters"`
	Shards               int                `json:"shards"`
	Profile              string             `json:"sveltosProfile"`
	SveltosVersion       string             `json:"sveltosVersion"`
	Started              time.Time          `json:"started"`
	RegisterSeconds      float64            `json:"registerSeconds"`
	AllReadySeconds      float64            `json:"allClustersReadySeconds"`
	AllProvisionedSecs   float64            `json:"allProvisionedSeconds"`
	MaxUpdate            string             `json:"maxUpdate"`
	UpdateMode           string             `json:"updateMode"`
	UpdateSeconds        float64            `json:"updateSeconds"`
	MaxObservedUpdating  int                `json:"maxObservedUpdating"`
	MaxUpdateLimit       int                `json:"maxUpdateLimit"`
	UpdateVerified       int                `json:"updateVerifiedInSimulatedClusters"`
	Ready                int                `json:"ready"`
	Provisioned          int                `json:"provisioned"`
	Failed               int                `json:"failed"`
	ShardControllers     []string           `json:"shardControllers,omitempty"`
	SimulatorStats       *apiserver.Stats   `json:"simulatorStats"`
	ContainerUsage       map[string]Usage   `json:"containerUsage"`
	SveltosTotalMiB      float64            `json:"sveltosTotalWorkingSetMiB"`
	SveltosPods          int                `json:"sveltosPods"`
	SimulatorRequests    map[string]float64 `json:"simulatorRequests"`
	Success              bool               `json:"success"`
	Notes                string             `json:"notes,omitempty"`
	ProvisionedTimeline  []string           `json:"provisionedTimeline,omitempty"`
	UpdateTimeline       []string           `json:"updateTimeline,omitempty"`
	updateStartedAtMicro int64
}

func applyU(t *testing.T, gvr schema.GroupVersionResource, o map[string]any) {
	t.Helper()
	u := &unstructured.Unstructured{Object: o}
	b, _ := json.Marshal(o)
	r := mgmtDyn.Resource(gvr)
	var err error
	if u.GetNamespace() != "" {
		_, err = r.Namespace(u.GetNamespace()).Patch(ctx, u.GetName(), types.ApplyPatchType, b, metav1.PatchOptions{FieldManager: "kwoi-e2e", Force: ptr(true)})
	} else {
		_, err = r.Patch(ctx, u.GetName(), types.ApplyPatchType, b, metav1.PatchOptions{FieldManager: "kwoi-e2e", Force: ptr(true)})
	}
	if err != nil {
		t.Fatalf("apply %s/%s: %v", u.GetKind(), u.GetName(), err)
	}
}

func parallel[T any](items []T, workers int, fn func(T)) {
	var wg sync.WaitGroup
	ch := make(chan T)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range ch {
				fn(it)
			}
		}()
	}
	for _, it := range items {
		ch <- it
	}
	close(ch)
	wg.Wait()
}

// kubeconfigFor builds the kubeconfig Sveltos uses to reach a simulated cluster (in-cluster URL).
func kubeconfigFor(cr apiserver.Credentials) []byte {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[cr.Name] = &clientcmdapi.Cluster{Server: cr.Server, CertificateAuthorityData: cr.CAData}
	cfg.AuthInfos[cr.Name] = &clientcmdapi.AuthInfo{Token: cr.Token}
	cfg.Contexts[cr.Name] = &clientcmdapi.Context{Cluster: cr.Name, AuthInfo: cr.Name}
	cfg.CurrentContext = cr.Name
	b, _ := clientcmd.Write(*cfg)
	return b
}

func simClientFor(cr apiserver.Credentials) *kubernetes.Clientset {
	return kubernetes.NewForConfigOrDie(&rest.Config{Host: admin.Server + "/clusters/" + cr.Name, BearerToken: cr.Token,
		TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}, QPS: 50, Burst: 100})
}

// registerSveltosClusters creates kubeconfig Secrets and SveltosClusters for the credentials.
func registerSveltosClusters(t *testing.T, ns string, creds []apiserver.Credentials, labels map[string]string, annotations func(i int) map[string]any) {
	_, _ = mgmt.CoreV1().Namespaces().Create(ctx, nsObj(ns), metav1.CreateOptions{})
	idx := map[string]int{}
	for i, cr := range creds {
		idx[cr.Name] = i
	}
	lbl := map[string]any{}
	for k, v := range labels {
		lbl[k] = v
	}
	parallel(creds, 32, func(cr apiserver.Credentials) {
		applyU(t, secretGVR, map[string]any{"apiVersion": "v1", "kind": "Secret",
			"metadata":   map[string]any{"name": cr.Name + "-sveltos-kubeconfig", "namespace": ns, "labels": lbl},
			"stringData": map[string]any{"kubeconfig": string(kubeconfigFor(cr))}})
		md := map[string]any{"name": cr.Name, "namespace": ns, "labels": lbl}
		if annotations != nil {
			if a := annotations(idx[cr.Name]); len(a) > 0 {
				md["annotations"] = a
			}
		}
		applyU(t, sveltosClusterGVR, map[string]any{"apiVersion": "lib.projectsveltos.io/v1beta1", "kind": "SveltosCluster", "metadata": md})
	})
}

// summariesProvisioned counts ClusterSummaries of a profile whose features are all Provisioned.
func summariesProvisioned(ns, profile string) (total, provisioned, failed int, err error) {
	l, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return 0, 0, 0, err
	}
	for _, it := range l.Items {
		if !strings.HasPrefix(it.GetName(), profile+"-") {
			continue
		}
		total++
		fs, _, _ := unstructured.NestedSlice(it.Object, "status", "featureSummaries")
		ok := len(fs) > 0
		for _, f := range fs {
			m := f.(map[string]any)
			if m["status"] != "Provisioned" {
				ok = false
			}
			if m["status"] == "Failed" || m["status"] == "FailedNonRetriable" {
				failed++
			}
		}
		if ok {
			provisioned++
		}
	}
	return total, provisioned, failed, nil
}

func sveltosClustersReady(ns, selector string) (int, error) {
	l, err := mgmtDyn.Resource(sveltosClusterGVR).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, it := range l.Items {
		if r, _, _ := unstructured.NestedBool(it.Object, "status", "ready"); r {
			n++
		}
	}
	return n, nil
}

// cleanupSveltosScale removes a previous scale run: the profile first (Sveltos withdraws add-ons
// while clusters still exist), then SveltosClusters, Secrets and the simulated clusters.
func cleanupSveltosScale(t *testing.T, profiles ...string) {
	for _, p := range profiles {
		_ = mgmtDyn.Resource(clusterProfileGVR).Delete(ctx, p, metav1.DeleteOptions{})
	}
	// Wait until the profiles themselves are gone (they carry a finalizer): applying a new profile
	// with the same name onto a terminating one loses it once the old deletion completes.
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		remaining := 0
		for _, p := range profiles {
			if _, err := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, p, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				remaining++
			}
		}
		l, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(scaleNS).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Logf("cleanup: list ClusterSummaries: %v", err)
		} else if remaining == 0 && len(l.Items) == 0 {
			break
		}
		time.Sleep(5 * time.Second)
	}
	for _, p := range profiles {
		if _, err := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, p, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("cleanup: ClusterProfile %s still present after 10m: %v", p, err)
		}
	}
	if l, err := mgmtDyn.Resource(clusterSummaryGVR).Namespace(scaleNS).List(ctx, metav1.ListOptions{}); err == nil && len(l.Items) > 0 {
		t.Logf("cleanup: removing finalizers of %d remaining ClusterSummaries", len(l.Items))
		parallel(l.Items, 16, func(u unstructured.Unstructured) {
			_, _ = mgmtDyn.Resource(clusterSummaryGVR).Namespace(scaleNS).Patch(ctx, u.GetName(), types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`), metav1.PatchOptions{})
		})
	}
	_ = mgmtDyn.Resource(sveltosClusterGVR).Namespace(scaleNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: scaleLabel})
	_ = mgmt.CoreV1().Secrets(scaleNS).DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{LabelSelector: scaleLabel})
	for i := range sveltosStages {
		_, _ = admin.DeleteClusters(false, fmt.Sprintf("sv%d-", i))
	}
}

func sveltosUsage(t *testing.T) (map[string]Usage, float64, int) {
	all := containerUsage(t)
	total, pods := 0.0, map[string]bool{}
	for k, u := range all {
		if strings.HasPrefix(k, sveltosNamespace+"/") {
			total += u.WorkingSetMiB
			pods[strings.SplitN(k, "/", 3)[1]] = true
		}
	}
	return all, total, len(pods)
}

func sveltosVersion() string {
	d, err := mgmt.AppsV1().Deployments(sveltosNamespace).Get(ctx, "addon-controller", metav1.GetOptions{})
	if err != nil || len(d.Spec.Template.Spec.Containers) == 0 {
		return ""
	}
	img := d.Spec.Template.Spec.Containers[0].Image
	if i := strings.LastIndex(img, ":"); i >= 0 {
		img = img[i+1:]
	}
	return strings.SplitN(img, "@", 2)[0]
}

func setScaleReplicas(t *testing.T, name string, replicas int) {
	applyU(t, schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "default"},
		"data":     map[string]any{"web.yaml": fmt.Sprintf(scalePolicyYAML, replicas)}})
}

// TestSveltosScale runs Sveltos scale stage KWOI_E2E_STAGE (1: 1, 2: 10, 3: 100, 4: 1,000,
// 5: 5,000 clusters). One ClusterProfile deploys a Namespace, Deployment and Service to every
// cluster; the test waits until Sveltos reports all ClusterSummaries Provisioned, then changes
// the add-on with maxUpdate (SVELTOS_MAX_UPDATE, default 10%) and records the concurrency
// Sveltos used. SVELTOS_SHARDS=N annotates clusters with N shard keys (shard-controller).
func TestSveltosScale(tt *testing.T) {
	setup(tt)
	sveltosInstalled(tt)
	stage := 1
	if s := os.Getenv("KWOI_E2E_STAGE"); s != "" {
		stage, _ = strconv.Atoi(s)
	}
	clusters, ok := sveltosStages[stage]
	if !ok {
		tt.Fatalf("unknown stage %d", stage)
	}
	shards, _ := strconv.Atoi(os.Getenv("SVELTOS_SHARDS"))
	maxUpdate := os.Getenv("SVELTOS_MAX_UPDATE")
	if maxUpdate == "" {
		maxUpdate = "10%"
	}
	prefix := fmt.Sprintf("sv%d", stage)
	res := &SveltosStageResult{Stage: stage, Clusters: clusters, Shards: shards, Profile: os.Getenv("SVELTOS_PROFILE"),
		SveltosVersion: sveltosVersion(), Started: time.Now().UTC(), MaxUpdate: maxUpdate, UpdateMode: "configmap"}
	if os.Getenv("SVELTOS_UPDATE") == "spec" {
		res.UpdateMode = "spec"
	}
	timeout := time.Duration(10+clusters/20) * time.Minute

	cleanupSveltosScale(tt, scaleProfile)

	start := time.Now()
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: prefix, Count: clusters, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		tt.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix + "-")
	if err != nil || len(creds) != clusters {
		tt.Fatalf("credentials: %v %d", err, len(creds))
	}
	var ann func(int) map[string]any
	if shards > 1 {
		ann = func(i int) map[string]any { return map[string]any{shardKey: fmt.Sprintf("shard%d", i%shards)} }
	}
	setScaleReplicas(tt, scaleProfile+"-policy", 1)
	registerSveltosClusters(tt, scaleNS, creds, map[string]string{scaleLabel: prefix}, ann)
	applyU(tt, clusterProfileGVR, map[string]any{"apiVersion": "config.projectsveltos.io/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": scaleProfile},
		"spec": map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{scaleLabel: prefix}},
			"syncMode":   "Continuous",
			"policyRefs": []any{map[string]any{"name": scaleProfile + "-policy", "namespace": "default", "kind": "ConfigMap"}}}})
	res.RegisterSeconds = time.Since(start).Seconds()
	tt.Logf("registered %d clusters in %.1fs", clusters, res.RegisterSeconds)

	// Phase 1: initial deployment to all clusters.
	var readyAt, provAt time.Duration
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		r, err1 := sveltosClustersReady(scaleNS, scaleLabel+"="+prefix)
		_, p, f, err2 := summariesProvisioned(scaleNS, scaleProfile)
		if err1 != nil || err2 != nil {
			tt.Logf("list: %v %v", err1, err2)
			time.Sleep(5 * time.Second)
			continue
		}
		res.Ready, res.Provisioned, res.Failed = r, p, f
		el := time.Since(start)
		if readyAt == 0 && r == clusters {
			readyAt = el
		}
		if provAt == 0 && p == clusters {
			provAt = el
		}
		line := fmt.Sprintf("%s ready=%d provisioned=%d failed=%d/%d", el.Round(time.Second), r, p, f, clusters)
		res.ProvisionedTimeline = append(res.ProvisionedTimeline, line)
		tt.Log(line)
		if provAt > 0 {
			break
		}
		time.Sleep(5 * time.Second)
	}
	res.AllReadySeconds, res.AllProvisionedSecs = readyAt.Seconds(), provAt.Seconds()

	// Phase 2: rolling update with maxUpdate; observe how many clusters are updated at once.
	if provAt > 0 {
		if _, err := mgmtDyn.Resource(clusterProfileGVR).Patch(ctx, scaleProfile, types.MergePatchType,
			[]byte(fmt.Sprintf(`{"spec":{"maxUpdate":%q}}`, maxUpdate)), metav1.PatchOptions{}); err != nil {
			tt.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		upStart := time.Now()
		if res.UpdateMode == "configmap" {
			// Change the content of the referenced ConfigMap.
			setScaleReplicas(tt, scaleProfile+"-policy", 2)
		} else {
			// Change the ClusterProfile spec: reference a new ConfigMap.
			setScaleReplicas(tt, scaleProfile+"-policy-v2", 2)
			if _, err := mgmtDyn.Resource(clusterProfileGVR).Patch(ctx, scaleProfile, types.MergePatchType,
				[]byte(`{"spec":{"policyRefs":[{"name":"`+scaleProfile+`-policy-v2","namespace":"default","kind":"ConfigMap"}]}}`), metav1.PatchOptions{}); err != nil {
				tt.Fatal(err)
			}
		}
		// SVELTOS_UPDATE=configmap (default) changes the referenced ConfigMap's content, =spec points
		// the ClusterProfile at a new ConfigMap (rejected by Sveltos' conflict detection, docs/sveltos.md).
		// Concurrency comes from ClusterProfile status.updatingClusters (Sveltos briefly resets
		// every ClusterSummary status on a change, so summaries do not show the batch size);
		// progress is counted in the simulated clusters themselves.
		var updated atomic.Int64
		for time.Since(upStart) < timeout {
			cp, err := mgmtDyn.Resource(clusterProfileGVR).Get(ctx, scaleProfile, metav1.GetOptions{})
			if err != nil {
				time.Sleep(2 * time.Second)
				continue
			}
			upd, _, _ := unstructured.NestedSlice(cp.Object, "status", "updatingClusters", "clusters")
			if len(upd) > res.MaxObservedUpdating {
				res.MaxObservedUpdating = len(upd)
			}
			updated.Store(0)
			parallel(creds, 32, func(cr apiserver.Credentials) {
				d, err := simClientFor(cr).AppsV1().Deployments(scaleAppNS).Get(ctx, "web", metav1.GetOptions{})
				if err == nil && d.Spec.Replicas != nil && *d.Spec.Replicas == 2 {
					updated.Add(1)
				}
			})
			line := fmt.Sprintf("%s updating=%d updatedInClusters=%d/%d", time.Since(upStart).Round(time.Second), len(upd), updated.Load(), clusters)
			res.UpdateTimeline = append(res.UpdateTimeline, line)
			tt.Log(line)
			if int(updated.Load()) == clusters && len(upd) == 0 {
				res.UpdateSeconds = time.Since(upStart).Seconds()
				break
			}
			time.Sleep(3 * time.Second)
		}
		res.UpdateVerified = int(updated.Load())
		res.MaxUpdateLimit = maxUpdateLimit(maxUpdate, clusters)
	}

	if shards > 1 {
		ds, _ := mgmt.AppsV1().Deployments(sveltosNamespace).List(ctx, metav1.ListOptions{})
		for _, d := range ds.Items {
			if strings.Contains(d.Name, "shard") {
				res.ShardControllers = append(res.ShardControllers, fmt.Sprintf("%s ready=%d", d.Name, d.Status.ReadyReplicas))
			}
		}
	}
	res.SimulatorStats, _ = admin.Stats(true)
	res.ContainerUsage, res.SveltosTotalMiB, res.SveltosPods = sveltosUsage(tt)
	res.SimulatorRequests = simulatorRequests()
	res.Success = provAt > 0 && res.UpdateSeconds > 0 && res.MaxObservedUpdating <= res.MaxUpdateLimit
	writeSveltosStage(tt, res)
	if !res.Success {
		tt.Fatalf("stage %d: provisioned %d/%d, update verified %d/%d, max concurrent updates %d (limit %d)",
			stage, res.Provisioned, clusters, res.UpdateVerified, clusters, res.MaxObservedUpdating, res.MaxUpdateLimit)
	}
}

// maxUpdateLimit converts a maxUpdate value ("10%" or "5") into a cluster count (percentages
// round up, at least 1).
func maxUpdateLimit(v string, clusters int) int {
	if p, ok := strings.CutSuffix(v, "%"); ok {
		n, _ := strconv.Atoi(p)
		return max(1, (n*clusters+99)/100)
	}
	n, _ := strconv.Atoi(v)
	return n
}

func writeSveltosStage(t *testing.T, res *SveltosStageResult) {
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = filepath.Join("..", "..", "docs", "benchmarks", "results")
	}
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.MarshalIndent(res, "", "  ")
	suffix := ""
	if res.Shards > 1 {
		suffix = fmt.Sprintf("-shards%d", res.Shards)
	}
	p := filepath.Join(dir, fmt.Sprintf("%s-sveltos-stage%d%s.json", res.Started.Format("20060102T150405Z"), res.Stage, suffix))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Logf("write result: %v", err)
	}
	t.Logf("result written to %s", p)
}
