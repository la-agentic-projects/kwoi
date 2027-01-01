package e2e

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Load per simulated cluster for the maximal GitOps tests (docs/benchmarks/argocd-load.md).
// KWOI's clusters are small and quiet by default (~24 objects, no heartbeats); these knobs add
// what makes real clusters expensive for a management plane, so its cost per cluster can be
// measured as a function of objects, object size, resource types and change rate:
//
//	GM_LOAD_OBJECTS     ConfigMaps per cluster in namespace kwoi-load (0)
//	GM_LOAD_OBJECT_KIB  data per ConfigMap in KiB (1)
//	GM_LOAD_CRDS        extra CRDs per cluster, each with one custom resource (0)
//	GM_LOAD_CRD_KIB     size of each CRD's OpenAPI schema in KiB (4)
//	GM_LOAD_CHURN       updates per second per cluster (0; fractions allowed)
//	GM_LOAD_CHURN_KIND  configmap (a watched type for Argo CD) or lease (coordination.k8s.io,
//	                    excluded by Argo CD's default resource.exclusions) (configmap)
//	GM_LOAD_SOAK_MIN    minutes of steady state sampled after the stage (3 when any load is set;
//	                    set alone, it measures the baseline the same way)
//
// The load generator runs in the test process, outside KWOI, so the simulator itself stays
// idle by default. Objects are created only in the clusters a stage adds (stages are cumulative);
// the churn runs in all clusters of the stage.

const loadNS = "kwoi-load"

type clusterLoad struct {
	Objects      int     `json:"objectsPerCluster"`
	ObjectKiB    int     `json:"objectKiB"`
	CRDs         int     `json:"crdsPerCluster"`
	CRDKiB       int     `json:"crdSchemaKiB"`
	Churn        float64 `json:"churnPerClusterPerSecond"`
	ChurnKind    string  `json:"churnKind,omitempty"`
	SeedSeconds  float64 `json:"seedSeconds"`
	SeedErrors   int     `json:"seedErrors"`
	SoakSeconds  float64 `json:"soakSeconds"`
	ChurnUpdates int64   `json:"churnUpdates"`
	ChurnErrors  int64   `json:"churnErrors"`
	ChurnDropped int64   `json:"churnDropped"`
	// ChurnAchieved is the measured update rate over the soak (all clusters), per second.
	ChurnAchieved float64 `json:"churnAchievedPerSecond"`
	// Soak samples (kubelet, every 15 s): peak working set and mean CPU.
	ToolPeakMiB   float64 `json:"toolPeakWorkingSetMiB"`
	ToolMeanCores float64 `json:"toolMeanCPUCores"`
	KWOIPeakMiB   float64 `json:"kwoiPeakWorkingSetMiB"`
	KWOIMeanCores float64 `json:"kwoiMeanCPUCores"`
	Samples       int     `json:"soakSamples"`
	// WatchEvents is the number of watch events KWOI delivered during the soak.
	WatchEvents float64 `json:"soakWatchEvents"`

	churnOK, churnErr, churnDrop atomic.Int64
}

func envFloat(k string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil {
		return v
	}
	return def
}

// loadFromEnv returns nil when no load is configured (the default max test).
func loadFromEnv() *clusterLoad {
	l := &clusterLoad{Objects: envInt("GM_LOAD_OBJECTS", 0), ObjectKiB: envInt("GM_LOAD_OBJECT_KIB", 1),
		CRDs: envInt("GM_LOAD_CRDS", 0), CRDKiB: envInt("GM_LOAD_CRD_KIB", 4), Churn: envFloat("GM_LOAD_CHURN", 0)}
	if l.Churn > 0 {
		l.ChurnKind = os.Getenv("GM_LOAD_CHURN_KIND")
		if l.ChurnKind == "" {
			l.ChurnKind = "configmap"
		}
	}
	// GM_LOAD_SOAK_MIN alone gives a baseline with the same soak measurement and no load.
	if l.Objects == 0 && l.CRDs == 0 && l.Churn == 0 && os.Getenv("GM_LOAD_SOAK_MIN") == "" {
		return nil
	}
	return l
}

func (l *clusterLoad) String() string {
	return fmt.Sprintf("objects=%d×%dKiB crds=%d×%dKiB churn=%g/s/cluster(%s)", l.Objects, l.ObjectKiB, l.CRDs, l.CRDKiB, l.Churn, l.ChurnKind)
}

// simDyn returns a dynamic client for a simulated cluster through the harness's admin endpoint.
// Configs with the same CA share client-go's cached transport.
func simDyn(cr apiserver.Credentials) dynamic.Interface {
	return dynamic.NewForConfigOrDie(&rest.Config{Host: admin.Server + "/clusters/" + cr.Name, BearerToken: cr.Token,
		TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}, QPS: 200, Burst: 400})
}

var (
	loadCMGVR    = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	loadNSGVR    = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	loadLeaseGVR = schema.GroupVersionResource{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}
	loadCRDGVR   = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

const loadGroup = "load.kwoi.dev"

func loadCRD(i, kib int) map[string]any {
	// Pad the schema with described properties up to the requested size (large operator CRDs
	// such as kube-prometheus-stack's are hundreds of KiB, mostly descriptions).
	props := map[string]any{"size": map[string]any{"type": "integer"}}
	desc := strings.Repeat("x", 1000)
	for p := 0; p < kib; p++ {
		props[fmt.Sprintf("field%04d", p)] = map[string]any{"type": "string", "description": desc}
	}
	return map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": fmt.Sprintf("widget%03ds.%s", i, loadGroup)},
		"spec": map[string]any{"group": loadGroup, "scope": "Namespaced",
			"names": map[string]any{"plural": fmt.Sprintf("widget%03ds", i), "singular": fmt.Sprintf("widget%03d", i), "kind": fmt.Sprintf("Widget%03d", i)},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "properties": map[string]any{
					"spec": map[string]any{"type": "object", "properties": props}}}}}}}}
}

func loadApply(c dynamic.Interface, gvr schema.GroupVersionResource, ns string, o map[string]any) error {
	u := &unstructured.Unstructured{Object: o}
	b, err := u.MarshalJSON()
	if err != nil {
		return err
	}
	opts := metav1.PatchOptions{FieldManager: "kwoi-load", Force: ptr(true)}
	if ns == "" {
		_, err = c.Resource(gvr).Patch(ctx, u.GetName(), types.ApplyPatchType, b, opts)
	} else {
		_, err = c.Resource(gvr).Namespace(ns).Patch(ctx, u.GetName(), types.ApplyPatchType, b, opts)
	}
	return err
}

// seed creates the objects, CRDs, custom resources and churn targets in the new clusters.
func (l *clusterLoad) seed(t *testing.T, creds []apiserver.Credentials) {
	start := time.Now()
	var errs atomic.Int64
	var firstErr atomic.Value
	data := strings.Repeat("k", l.ObjectKiB*1024)
	fail := func(err error) {
		if err != nil {
			errs.Add(1)
			firstErr.CompareAndSwap(nil, err.Error())
		}
	}
	parallel(creds, 32, func(cr apiserver.Credentials) {
		c := simDyn(cr)
		fail(loadApply(c, loadNSGVR, "", map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": loadNS}}))
		for i := 0; i < l.Objects; i++ {
			fail(loadApply(c, loadCMGVR, loadNS, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": fmt.Sprintf("load-%05d", i), "namespace": loadNS}, "data": map[string]any{"payload": data}}))
		}
		for i := 0; i < l.CRDs; i++ {
			fail(loadApply(c, loadCRDGVR, "", loadCRD(i, l.CRDKiB)))
		}
		for i := 0; i < l.CRDs; i++ {
			gvr := schema.GroupVersionResource{Group: loadGroup, Version: "v1", Resource: fmt.Sprintf("widget%03ds", i)}
			o := map[string]any{"apiVersion": loadGroup + "/v1", "kind": fmt.Sprintf("Widget%03d", i),
				"metadata": map[string]any{"name": "sample", "namespace": loadNS}, "spec": map[string]any{"size": int64(1)}}
			var err error
			for try := 0; try < 20; try++ { // the new type is served once the CRD is Established
				if err = loadApply(c, gvr, loadNS, o); err == nil {
					break
				}
				time.Sleep(250 * time.Millisecond)
			}
			fail(err)
		}
		switch l.ChurnKind {
		case "configmap":
			fail(loadApply(c, loadCMGVR, loadNS, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "churn", "namespace": loadNS}, "data": map[string]any{"n": "0"}}))
		case "lease":
			fail(loadApply(c, loadLeaseGVR, "kube-node-lease", map[string]any{"apiVersion": "coordination.k8s.io/v1", "kind": "Lease",
				"metadata": map[string]any{"name": "churn", "namespace": "kube-node-lease"},
				"spec":     map[string]any{"holderIdentity": "churn", "leaseDurationSeconds": int64(40)}}))
		}
	})
	l.SeedSeconds, l.SeedErrors = time.Since(start).Seconds(), int(errs.Load())
	if l.SeedErrors > 0 {
		t.Fatalf("load seed: %d errors, first: %v", l.SeedErrors, firstErr.Load())
	}
	t.Logf("load seeded in %d clusters in %.1fs: %s", len(creds), l.SeedSeconds, l)
}

// startChurn updates one object per cluster at l.Churn per second per cluster until stop is
// called. Updates that cannot be dispatched in time are counted as dropped, not retried.
func (l *clusterLoad) startChurn(creds []apiserver.Credentials) (stop func()) {
	if l.Churn <= 0 || len(creds) == 0 {
		return func() {}
	}
	clients := make([]dynamic.Interface, len(creds))
	for i, cr := range creds {
		clients[i] = simDyn(cr)
	}
	jobs := make(chan int, 4096)
	done := make(chan struct{})
	var wg sync.WaitGroup
	var seq atomic.Int64
	for w := 0; w < 64; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				n := seq.Add(1)
				var err error
				switch l.ChurnKind {
				case "lease":
					p := fmt.Sprintf(`{"spec":{"renewTime":%q}}`, time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00"))
					_, err = clients[i].Resource(loadLeaseGVR).Namespace("kube-node-lease").Patch(ctx, "churn", types.MergePatchType, []byte(p), metav1.PatchOptions{})
				default:
					p := fmt.Sprintf(`{"data":{"n":"%d"}}`, n)
					_, err = clients[i].Resource(loadCMGVR).Namespace(loadNS).Patch(ctx, "churn", types.MergePatchType, []byte(p), metav1.PatchOptions{})
				}
				if err != nil {
					l.churnErr.Add(1)
				} else {
					l.churnOK.Add(1)
				}
			}
		}()
	}
	go func() { // dispatcher: 100 ticks per second, the fractional rate carried over
		defer close(jobs)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		perTick := l.Churn * float64(len(creds)) / 100
		var acc float64
		next := 0
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				acc += perTick
				for ; acc >= 1; acc-- {
					select {
					case jobs <- next:
					default:
						l.churnDrop.Add(1)
					}
					next = (next + 1) % len(creds)
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
		l.ChurnUpdates, l.ChurnErrors, l.ChurnDropped = l.churnOK.Load(), l.churnErr.Load(), l.churnDrop.Load()
	}
}

// soak samples the tool's and KWOI's resources in steady state (with churn running).
func (l *clusterLoad) soak(t *testing.T, minutes int, toolNS []string, logf func(string, ...any)) {
	if minutes <= 0 {
		return
	}
	ev0 := simulatorRequests()["kwoi_watch_events_total"]
	ok0 := l.churnOK.Load()
	start := time.Now()
	var toolCPU, kwoiCPU float64
	for time.Since(start) < time.Duration(minutes)*time.Minute {
		time.Sleep(15 * time.Second)
		var tm, tc, km, kc float64
		for k, u := range containerUsage(t) {
			switch {
			case hasNSPrefix(k, toolNS):
				tm += u.WorkingSetMiB
				tc += u.CPUCores
			case strings.HasPrefix(k, "kwoi-system/"):
				km += u.WorkingSetMiB
				kc += u.CPUCores
			}
		}
		l.Samples++
		l.ToolPeakMiB, l.KWOIPeakMiB = max(l.ToolPeakMiB, tm), max(l.KWOIPeakMiB, km)
		toolCPU += tc
		kwoiCPU += kc
		logf("soak %s: tool %.0f MiB %.2f cores, kwoi %.0f MiB %.2f cores, churn updates %d errors %d dropped %d",
			time.Since(start).Round(time.Second), tm, tc, km, kc, l.churnOK.Load(), l.churnErr.Load(), l.churnDrop.Load())
	}
	l.SoakSeconds = time.Since(start).Seconds()
	if l.Samples > 0 {
		l.ToolMeanCores, l.KWOIMeanCores = toolCPU/float64(l.Samples), kwoiCPU/float64(l.Samples)
	}
	l.ChurnAchieved = float64(l.churnOK.Load()-ok0) / l.SoakSeconds
	l.WatchEvents = simulatorRequests()["kwoi_watch_events_total"] - ev0
	logf("soak done: %.0fs, tool peak %.0f MiB mean %.2f cores, kwoi peak %.0f MiB mean %.2f cores, churn %.1f/s achieved, %.0f watch events delivered",
		l.SoakSeconds, l.ToolPeakMiB, l.ToolMeanCores, l.KWOIPeakMiB, l.KWOIMeanCores, l.ChurnAchieved, l.WatchEvents)
}
