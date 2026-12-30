// Package baseline measures how many simulated clusters KWOK and KWOI hold on one machine without
// any GitOps tool: empty clusters (one node each) and clusters with podinfo (rendered Helm chart,
// created directly through each cluster's API). Both simulators run as Docker containers in the
// same container VM; stages grow the fleet cumulatively and stop at the first failure or when the
// VM runs out of memory. Run through scripts/sim-baseline.sh (docs/benchmarks/kwok-vs-kwoi-baseline.md).
//
// Env: BASELINE=1, SIM (kwoi|kwok), MODE (empty|podinfo), STEPS (comma-separated cluster counts),
// PROBE (container whose /proc/meminfo is the VM's), PODINFO_MANIFEST (podinfo mode),
// KWOI_DATA_DIR and KWOI_CONTAINER (kwoi), MIN_FREE_MIB (4096), MAX_SWAP_MIB (1024),
// CONCURRENCY (64; kwok: KWOK_PARALLEL 4 cluster creations), RESULTS (docs/benchmarks/results),
// BASELINE_LABEL (result file suffix).
package baseline

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
)

// Step is the result of one stage.
type Step struct {
	Clusters          int     `json:"clusters"`
	NewClusters       int     `json:"newClusters"`
	CreateSeconds     float64 `json:"createSeconds"`
	ReadySeconds      float64 `json:"readySeconds"`
	Ready             int     `json:"ready"`
	SimMemoryMiB      float64 `json:"simulatorMemoryMiB"`
	SimMemoryPeakMiB  float64 `json:"simulatorMemoryPeakMiB"`
	SimContainers     int     `json:"simulatorContainers"`
	VMAvailableMiB    float64 `json:"vmAvailableMiB"`
	VMAvailableMinMiB float64 `json:"vmAvailableMinMiB"`
	VMSwapMaxMiB      float64 `json:"vmSwapUsedMaxMiB"`
	Success           bool    `json:"success"`
	StopReason        string  `json:"stopReason,omitempty"`
	Started           string  `json:"started"`
}

// Run is one result file.
type Run struct {
	Simulator         string  `json:"simulator"`
	Version           string  `json:"version"`
	Mode              string  `json:"mode"`
	Application       string  `json:"application,omitempty"`
	NodesPerCluster   int     `json:"nodesPerCluster"`
	VMTotalMiB        float64 `json:"vmTotalMiB"`
	VMAvailableAtZero float64 `json:"vmAvailableAtStartMiB"`
	MinFreeMiB        float64 `json:"minFreeMiB"`
	MaxSwapMiB        float64 `json:"maxSwapMiB"`
	Started           string  `json:"started"`
	Steps             []*Step `json:"steps"`
	StopReason        string  `json:"stopReason,omitempty"`
}

type backend interface {
	name() string
	version(t *testing.T) string
	// create creates clusters [from, to); it returns early when ctx is cancelled.
	create(ctx context.Context, t *testing.T, from, to int) error
	config(t *testing.T, i int) (*rest.Config, error)
	memory() (mib float64, containers int)
}

var ctx = context.Background()

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	n, err := strconv.Atoi(env(k, strconv.Itoa(def)))
	if err != nil {
		return def
	}
	return n
}

func sh(args ...string) (string, error) {
	var out, errb bytes.Buffer
	c := exec.Command(args[0], args[1:]...)
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	if err != nil {
		return out.String(), fmt.Errorf("%s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// vmMemory reads MemTotal, MemAvailable and used swap (MiB) of the container VM.
func vmMemory(probe string) (total, avail, swap float64, err error) {
	out, err := sh("docker", "exec", probe, "cat", "/proc/meminfo")
	if err != nil {
		return 0, 0, 0, err
	}
	m := map[string]float64{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) > 0 {
			n, _ := strconv.ParseFloat(f[0], 64)
			m[k] = n / 1024
		}
	}
	return m["MemTotal"], m["MemAvailable"], m["SwapTotal"] - m["SwapFree"], nil
}

var memRe = regexp.MustCompile(`^([\d.]+)(\w+)`)

// containerMemory sums `docker stats` memory of the containers whose name starts with prefix.
func containerMemory(prefix string) (float64, int) {
	out, err := sh("docker", "stats", "--no-stream", "--format", "{{.Name}} {{.MemUsage}}")
	if err != nil {
		return 0, 0
	}
	units := map[string]float64{"B": 1.0 / (1 << 20), "KiB": 1.0 / 1024, "kB": 1.0 / 1024, "MiB": 1, "MB": 1, "GiB": 1024, "GB": 1024}
	var sum float64
	n := 0
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !strings.HasPrefix(f[0], prefix) {
			continue
		}
		m := memRe.FindStringSubmatch(f[1])
		if m == nil {
			continue
		}
		v, _ := strconv.ParseFloat(m[1], 64)
		sum += v * units[m[2]]
		n++
	}
	return sum, n
}

// ---- KWOI: one kwoi serve container, clusters created through the admin API ----

type kwoiBackend struct {
	admin     *adminclient.Client
	container string
	mu        sync.Mutex
	ca        []byte
	creds     map[int]kwoiCred
}

type kwoiCred struct{ server, token string }

func (b *kwoiBackend) name() string { return "kwoi" }

func (b *kwoiBackend) version(t *testing.T) string {
	out, _ := sh("docker", "exec", b.container, "/usr/local/bin/kwoi", "--version")
	return strings.TrimSpace(out)
}

func (b *kwoiBackend) create(ctx context.Context, t *testing.T, from, to int) error {
	one := 1
	for s := from; s < to; s += 5000 { // chunks keep each admin request short and the guard responsive
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := b.admin.BulkCreate(apiserver.BulkCreate{Prefix: "bl", Count: min(5000, to-s), Start: s,
			Spec: apiserver.ClusterSpec{Nodes: &one}}); err != nil {
			return err
		}
	}
	// Per-cluster credentials (AllCredentials would return the whole fleet, CA included, each time).
	var firstErr atomic.Value
	parallelFor(ctx, from, to, 64, func(i int) bool {
		c, err := b.admin.Credentials(fmt.Sprintf("bl-%05d", i))
		if err != nil {
			firstErr.CompareAndSwap(nil, err)
			return false
		}
		b.mu.Lock()
		if b.ca == nil {
			b.ca = c.CAData
		}
		b.creds[i] = kwoiCred{server: c.Server, token: c.Token}
		b.mu.Unlock()
		return true
	})
	if e, ok := firstErr.Load().(error); ok {
		return e
	}
	return ctx.Err()
}

func (b *kwoiBackend) config(t *testing.T, i int) (*rest.Config, error) {
	b.mu.Lock()
	c, ok := b.creds[i]
	ca := b.ca
	b.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no credentials for cluster %d", i)
	}
	return &rest.Config{Host: c.server, BearerToken: c.token, TLSClientConfig: rest.TLSClientConfig{CAData: ca},
		QPS: -1, Timeout: 60 * time.Second}, nil
}

func (b *kwoiBackend) memory() (float64, int) { return containerMemory(b.container) }

// ---- KWOK: kwokctl clusters (etcd, kube-apiserver, controller-manager, scheduler, kwok) ----

type kwokBackend struct {
	parallel int
	mu       sync.Mutex
	cfgs     map[int]*rest.Config
}

func (b *kwokBackend) name() string { return "kwok" }

func (b *kwokBackend) version(t *testing.T) string {
	out, _ := sh("kwokctl", "--version")
	return strings.TrimSpace(out)
}

func kwokName(i int) string { return fmt.Sprintf("bl-%04d", i) }

func (b *kwokBackend) create(ctx context.Context, t *testing.T, from, to int) error {
	idx := make(chan int)
	var firstErr atomic.Value
	var wg sync.WaitGroup
	for w := 0; w < b.parallel; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				n := kwokName(i)
				// explicit port: kwokctl's random free port races when clusters are created in parallel
				port := strconv.Itoa(33000 + i)
				if _, err := sh("kwokctl", "create", "cluster", "--name", n, "--runtime", "docker", "--wait", "5m", "--kube-apiserver-port", port); err != nil {
					firstErr.CompareAndSwap(nil, err)
					continue
				}
				if _, err := sh("kwokctl", "scale", "node", "--name", n, "--replicas", "1"); err != nil {
					firstErr.CompareAndSwap(nil, err)
					continue
				}
				kc, err := sh("kwokctl", "get", "kubeconfig", "--name", n)
				if err != nil {
					firstErr.CompareAndSwap(nil, err)
					continue
				}
				cfg, err := clientcmd.RESTConfigFromKubeConfig([]byte(kc))
				if err != nil {
					firstErr.CompareAndSwap(nil, err)
					continue
				}
				cfg.QPS, cfg.Timeout = -1, 60*time.Second
				b.mu.Lock()
				b.cfgs[i] = cfg
				b.mu.Unlock()
			}
		}()
	}
	for i := from; i < to && ctx.Err() == nil; i++ {
		idx <- i
	}
	close(idx)
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e, ok := firstErr.Load().(error); ok {
		return e
	}
	return nil
}

func (b *kwokBackend) config(t *testing.T, i int) (*rest.Config, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if c, ok := b.cfgs[i]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("no kubeconfig for cluster %d", i)
}

func (b *kwokBackend) memory() (float64, int) { return containerMemory("kwok-bl-") }

// ---- podinfo ----

var (
	nsGVR  = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	gvrFor = map[string]schema.GroupVersionResource{
		"Service":        {Version: "v1", Resource: "services"},
		"Deployment":     {Group: "apps", Version: "v1", Resource: "deployments"},
		"ServiceAccount": {Version: "v1", Resource: "serviceaccounts"},
		"ConfigMap":      {Version: "v1", Resource: "configmaps"},
	}
)

func loadManifest(t *testing.T, path string) []*unstructured.Unstructured {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec := yamlutil.NewYAMLOrJSONDecoder(f, 4096)
	var objs []*unstructured.Unstructured
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatal(err)
		}
		if len(u.Object) == 0 {
			continue
		}
		if _, ok := gvrFor[u.GetKind()]; !ok {
			t.Fatalf("podinfo manifest: unsupported kind %s", u.GetKind())
		}
		objs = append(objs, u)
	}
	return objs
}

func applyPodinfo(cfg *rest.Config, objs []*unstructured.Unstructured) error {
	dc, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	ns := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "podinfo"}}}
	if _, err := dc.Resource(nsGVR).Create(ctx, ns, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	for _, o := range objs {
		if _, err := dc.Resource(gvrFor[o.GetKind()]).Namespace("podinfo").Create(ctx, o.DeepCopy(), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
	return nil
}

// ready reports whether cluster i is usable: a Ready node, and in podinfo mode the Deployment with
// 2 of 2 replicas available.
func ready(cfg *rest.Config, podinfo bool) bool {
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return false
	}
	if podinfo {
		d, err := cs.AppsV1().Deployments("podinfo").Get(ctx, "podinfo", metav1.GetOptions{})
		return err == nil && d.Status.AvailableReplicas == 2 && d.Spec.Replicas != nil && *d.Spec.Replicas == 2
	}
	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false
	}
	for _, n := range nodes.Items {
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

// parallelFor runs f(i) for i in [from, to) with n workers until ctx is done; it returns how many
// calls returned true.
func parallelFor(ctx context.Context, from, to, n int, f func(i int) bool) int {
	idx := make(chan int)
	var ok atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < n; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				if f(i) {
					ok.Add(1)
				}
			}
		}()
	}
	for i := from; i < to && ctx.Err() == nil; i++ {
		idx <- i
	}
	close(idx)
	wg.Wait()
	return int(ok.Load())
}

func TestBaseline(t *testing.T) {
	if os.Getenv("BASELINE") != "1" {
		t.Skip("BASELINE!=1: run scripts/sim-baseline.sh")
	}
	mode := env("MODE", "empty")
	podinfo := mode == "podinfo"
	probe := env("PROBE", "simbase-probe")
	minFree := float64(envInt("MIN_FREE_MIB", 4096))
	maxSwap := float64(envInt("MAX_SWAP_MIB", 1024))
	conc := envInt("CONCURRENCY", 64)
	var steps []int
	for _, s := range strings.Split(env("STEPS", "10,20"), ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			t.Fatalf("STEPS: %v", err)
		}
		steps = append(steps, n)
	}

	var b backend
	switch env("SIM", "kwoi") {
	case "kwoi":
		admin, err := adminclient.FromDataDir(os.Getenv("KWOI_DATA_DIR"))
		if err != nil {
			t.Fatal(err)
		}
		admin.SetTimeout(10 * time.Minute)
		b = &kwoiBackend{admin: admin, container: env("KWOI_CONTAINER", "simbase-kwoi"), creds: map[int]kwoiCred{}}
	case "kwok":
		b = &kwokBackend{parallel: envInt("KWOK_PARALLEL", 4), cfgs: map[int]*rest.Config{}}
		conc = min(conc, 16)
	default:
		t.Fatalf("SIM must be kwoi or kwok")
	}
	var objs []*unstructured.Unstructured
	if podinfo {
		objs = loadManifest(t, env("PODINFO_MANIFEST", ""))
	}

	total, avail0, _, err := vmMemory(probe)
	if err != nil {
		t.Fatalf("probe container: %v", err)
	}
	now := time.Now().UTC()
	run := &Run{Simulator: b.name(), Version: b.version(t), Mode: mode, NodesPerCluster: 1, VMTotalMiB: total,
		VMAvailableAtZero: avail0, MinFreeMiB: minFree, MaxSwapMiB: maxSwap, Started: now.Format(time.RFC3339)}
	if podinfo {
		run.Application = "podinfo 7.1.0 (helm template --set replicaCount=2 --skip-tests: Namespace, Service, Deployment)"
	}
	dir := env("RESULTS", "../../docs/benchmarks/results")
	out := filepath.Join(dir, fmt.Sprintf("%s-baseline-%s-%s%s.json", now.Format("20060102T150405Z"), b.name(), mode, env("BASELINE_LABEL", "")))
	write := func() {
		data, _ := json.MarshalIndent(run, "", "  ")
		if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
			t.Errorf("write result: %v", err)
		}
	}
	t.Logf("%s %s, mode %s, VM %.0f MiB, available %.0f MiB at start; result %s", run.Simulator, run.Version, mode, total, avail0, out)

	prev := 0
	for _, n := range steps {
		st := &Step{Clusters: n, NewClusters: n - prev, Started: time.Now().UTC().Format(time.RFC3339), VMAvailableMinMiB: 1e12}
		run.Steps = append(run.Steps, st)
		sctx, cancel := context.WithCancel(ctx)
		var stopMu sync.Mutex
		stop := func(reason string) {
			stopMu.Lock()
			if st.StopReason == "" {
				st.StopReason = reason
			}
			stopMu.Unlock()
			cancel()
		}
		// Guard and memory sampler.
		var gw sync.WaitGroup
		gw.Add(1)
		go func() {
			defer gw.Done()
			tick := time.NewTicker(5 * time.Second)
			defer tick.Stop()
			k := 0
			for {
				select {
				case <-sctx.Done():
					return
				case <-tick.C:
				}
				_, av, sw, err := vmMemory(probe)
				if err != nil {
					continue
				}
				stopMu.Lock()
				st.VMAvailableMinMiB = min(st.VMAvailableMinMiB, av)
				st.VMSwapMaxMiB = max(st.VMSwapMaxMiB, sw)
				stopMu.Unlock()
				if av < minFree {
					stop(fmt.Sprintf("machine guard: VM available %.0f MiB < %.0f", av, minFree))
				} else if sw > maxSwap {
					stop(fmt.Sprintf("machine guard: VM swap %.0f MiB > %.0f", sw, maxSwap))
				}
				if k++; k%3 == 0 { // docker stats is slow with many containers
					m, _ := b.memory()
					stopMu.Lock()
					st.SimMemoryPeakMiB = max(st.SimMemoryPeakMiB, m)
					stopMu.Unlock()
				}
			}
		}()

		t0 := time.Now()
		if err := b.create(sctx, t, prev, n); err != nil && sctx.Err() == nil {
			stop("create: " + err.Error())
		}
		st.CreateSeconds = time.Since(t0).Seconds()
		if podinfo && sctx.Err() == nil {
			var applyErr atomic.Value
			parallelFor(sctx, prev, n, conc, func(i int) bool {
				cfg, err := b.config(t, i)
				if err == nil {
					err = applyPodinfo(cfg, objs)
				}
				if err != nil {
					applyErr.CompareAndSwap(nil, fmt.Errorf("cluster %d: %w", i, err))
				}
				return err == nil
			})
			if e, ok := applyErr.Load().(error); ok && sctx.Err() == nil {
				stop("apply podinfo: " + e.Error())
			}
		}
		// Wait until every cluster of the fleet is ready (all of them, not only the new ones).
		deadline := time.Now().Add(time.Duration(10+n/2000) * time.Minute)
		for sctx.Err() == nil {
			st.Ready = parallelFor(sctx, 0, n, conc, func(i int) bool {
				cfg, err := b.config(t, i)
				return err == nil && ready(cfg, podinfo)
			})
			if st.Ready == n {
				st.ReadySeconds = time.Since(t0).Seconds()
				break
			}
			if time.Now().After(deadline) {
				stop(fmt.Sprintf("timeout: %d/%d clusters ready", st.Ready, n))
				break
			}
			t.Logf("  %d clusters: %d ready after %.0fs", n, st.Ready, time.Since(t0).Seconds())
			select {
			case <-sctx.Done():
			case <-time.After(10 * time.Second):
			}
		}
		// Settle 30 s, then sample memory once more.
		if sctx.Err() == nil {
			select {
			case <-sctx.Done():
			case <-time.After(30 * time.Second):
			}
		}
		cancel()
		gw.Wait()
		st.SimMemoryMiB, st.SimContainers = b.memory()
		st.SimMemoryPeakMiB = max(st.SimMemoryPeakMiB, st.SimMemoryMiB)
		_, st.VMAvailableMiB, _, _ = vmMemory(probe)
		st.Success = st.StopReason == "" && st.Ready == n
		t.Logf("step %d clusters: success=%v ready %d/%d, created in %.0fs, ready after %.0fs; simulator %.0f MiB (peak %.0f, %d containers), VM available %.0f MiB (min %.0f), swap max %.0f MiB %s",
			n, st.Success, st.Ready, n, st.CreateSeconds, st.ReadySeconds, st.SimMemoryMiB, st.SimMemoryPeakMiB, st.SimContainers, st.VMAvailableMiB, st.VMAvailableMinMiB, st.VMSwapMaxMiB, st.StopReason)
		write()
		if !st.Success {
			run.StopReason = fmt.Sprintf("at %d clusters: %s", n, st.StopReason)
			write()
			return // the stage failing is the measured limit, not a test failure
		}
		prev = n
	}
}
