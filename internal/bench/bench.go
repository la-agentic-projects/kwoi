// Package bench is the simulator-only load generator (`kwoi bench`). It runs as a separate
// process from the simulator, drives it through the admin API and standard client-go
// clients, and samples the server process (RSS, CPU) and its aggregate statistics.
package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
)

// Options configure a benchmark run.
type Options struct {
	Scenario        string        `json:"scenario"`
	Prefix          string        `json:"prefix"`
	Clusters        int           `json:"clusters"`
	NodesPerCluster int           `json:"nodesPerCluster"`
	Workloads       int           `json:"workloads"` // total, spread evenly over clusters
	Replicas        int           `json:"replicas"`
	Concurrency     int           `json:"concurrency"`
	ReadDuration    time.Duration `json:"readDuration"`
	WatchClusters   int           `json:"watchClusters"`
	IdleDuration    time.Duration `json:"idleDuration"`
	SteadyWait      time.Duration `json:"steadyWait"`
	Timeout         time.Duration `json:"timeout"`
	Cleanup         bool          `json:"cleanup"`
	ServerPID       int           `json:"serverPID"`
}

// Latency summarizes a latency distribution in milliseconds.
type Latency struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50ms"`
	P95   float64 `json:"p95ms"`
	P99   float64 `json:"p99ms"`
	Max   float64 `json:"maxms"`
}

// Phase is one measured step.
type Phase struct {
	Name    string   `json:"name"`
	Seconds float64  `json:"seconds"`
	Ops     int64    `json:"ops"`
	Errors  int64    `json:"errors"`
	Rate    float64  `json:"opsPerSecond"`
	Latency *Latency `json:"latency,omitempty"`
	Note    string   `json:"note,omitempty"`
}

// Sample is a snapshot of the server process.
type Sample struct {
	After            string  `json:"after"`
	RSSMiB           float64 `json:"rssMiB"`
	CPUSeconds       float64 `json:"cpuSeconds"`
	HeapInuseMiB     float64 `json:"heapInuseMiB"`
	HeapAllocMiB     float64 `json:"heapAllocMiB"`
	HeapIdleMiB      float64 `json:"heapIdleMiB"`     // heap spans kept but unused
	HeapReleasedMiB  float64 `json:"heapReleasedMiB"` // of HeapIdle, returned to the OS
	NextGCMiB        float64 `json:"nextGCMiB"`
	SysMiB           float64 `json:"sysMiB"` // memory obtained from the OS by the Go runtime
	TotalAllocMiB    float64 `json:"totalAllocMiB"`
	Goroutines       int     `json:"goroutines"`
	Objects          int     `json:"objects"`
	Clusters         int     `json:"clusters"`
	WatchConnections int     `json:"watchConnections"`
	TCPConnections   int     `json:"tcpConnections"`
	OpenFDs          int     `json:"openFDs"`
	NumGC            uint32  `json:"numGC"`
	GCPauseTotalMs   float64 `json:"gcPauseTotalMs"`
}

// Result is the machine-readable benchmark output.
type Result struct {
	Options     Options           `json:"options"`
	Environment map[string]string `json:"environment"`
	Started     time.Time         `json:"started"`
	Phases      []Phase           `json:"phases"`
	Samples     []Sample          `json:"samples"`
	Success     bool              `json:"success"`
	Failure     string            `json:"failure,omitempty"`
}

type recorder struct {
	mu   sync.Mutex
	d    []time.Duration
	ops  atomic.Int64
	errs atomic.Int64
}

func (r *recorder) observe(d time.Duration, err error) {
	r.ops.Add(1)
	if err != nil {
		r.errs.Add(1)
	}
	r.mu.Lock()
	r.d = append(r.d, d)
	r.mu.Unlock()
}

func (r *recorder) latency() *Latency {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.d) == 0 {
		return nil
	}
	sort.Slice(r.d, func(i, j int) bool { return r.d[i] < r.d[j] })
	q := func(p float64) float64 {
		return float64(r.d[int(float64(len(r.d)-1)*p)].Microseconds()) / 1000
	}
	return &Latency{Count: len(r.d), P50: q(0.5), P95: q(0.95), P99: q(0.99), Max: q(1)}
}

func (r *recorder) phase(name string, d time.Duration) Phase {
	p := Phase{Name: name, Seconds: d.Seconds(), Ops: r.ops.Load(), Errors: r.errs.Load(), Latency: r.latency()}
	if d > 0 {
		p.Rate = float64(p.Ops) / d.Seconds()
	}
	return p
}

// Runner executes a benchmark.
type Runner struct {
	opts  Options
	admin *adminclient.Client
	res   *Result
	log   func(format string, args ...any)

	creds   []apiserver.Credentials
	clients []*kubernetes.Clientset
}

// New creates a runner.
func New(opts Options, admin *adminclient.Client, log func(string, ...any)) *Runner {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 64
	}
	if opts.Prefix == "" {
		opts.Prefix = "bench"
	}
	if opts.Timeout == 0 {
		opts.Timeout = 30 * time.Minute
	}
	return &Runner{opts: opts, admin: admin, log: log, res: &Result{Options: opts, Started: time.Now().UTC(), Environment: environment()}}
}

func environment() map[string]string {
	env := map[string]string{"goos": runtime.GOOS, "goarch": runtime.GOARCH, "loadgenGoVersion": runtime.Version(), "numCPU": strconv.Itoa(runtime.NumCPU())}
	if out, err := exec.Command("uname", "-srm").Output(); err == nil {
		env["uname"] = strings.TrimSpace(string(out))
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			env["cpu"] = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if b, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil {
				env["memoryGiB"] = strconv.FormatInt(b>>30, 10)
			}
		}
	} else if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "model name") {
				env["cpu"] = strings.TrimSpace(strings.SplitN(l, ":", 2)[1])
				break
			}
		}
	}
	return env
}

// psSample reads RSS (KiB) and cumulative CPU time of a process via ps(1).
func psSample(pid int) (rssMiB, cpuSec float64, err error) {
	out, err := exec.Command("ps", "-o", "rss=,time=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(string(out))
	if len(f) < 2 {
		return 0, 0, fmt.Errorf("unexpected ps output %q", out)
	}
	kb, _ := strconv.ParseFloat(f[0], 64)
	return kb / 1024, parseCPUTime(f[1]), nil
}

// openFDs counts open file descriptors of a process (/proc on Linux, lsof elsewhere).
func openFDs(pid int) int {
	if ents, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err == nil {
		return len(ents)
	}
	out, err := exec.Command("lsof", "-n", "-P", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	return max(0, strings.Count(string(out), "\n")-1)
}

// parseCPUTime parses [[DD-]HH:]MM:SS[.ss].
func parseCPUTime(s string) float64 {
	days := 0.0
	if d, rest, ok := strings.Cut(s, "-"); ok {
		days, _ = strconv.ParseFloat(d, 64)
		s = rest
	}
	parts := strings.Split(s, ":")
	total := 0.0
	for _, p := range parts {
		v, _ := strconv.ParseFloat(p, 64)
		total = total*60 + v
	}
	return days*86400 + total
}

func (r *Runner) sample(after string) Sample {
	s := Sample{After: after}
	if st, err := r.admin.Stats(true); err == nil {
		s.HeapInuseMiB = float64(st.HeapInuse) / (1 << 20)
		s.HeapAllocMiB = float64(st.HeapAlloc) / (1 << 20)
		s.HeapIdleMiB, s.HeapReleasedMiB = float64(st.HeapIdle)/(1<<20), float64(st.HeapReleased)/(1<<20)
		s.NextGCMiB, s.SysMiB = float64(st.NextGC)/(1<<20), float64(st.Sys)/(1<<20)
		s.TotalAllocMiB = float64(st.TotalAlloc) / (1 << 20)
		s.Goroutines, s.Objects, s.Clusters, s.WatchConnections = st.Goroutines, st.Objects, st.Clusters, st.WatchConnections
		s.NumGC, s.GCPauseTotalMs = st.NumGC, float64(st.PauseTotalNs)/1e6
		s.TCPConnections = st.TCPConnections
	}
	if r.opts.ServerPID > 0 {
		s.RSSMiB, s.CPUSeconds, _ = psSample(r.opts.ServerPID)
		s.OpenFDs = openFDs(r.opts.ServerPID)
	}
	r.res.Samples = append(r.res.Samples, s)
	r.log("sample %-24s rss=%.1fMiB heap=%.1fMiB goroutines=%d objects=%d clusters=%d watches=%d tcp=%d fds=%d cpu=%.1fs",
		after, s.RSSMiB, s.HeapInuseMiB, s.Goroutines, s.Objects, s.Clusters, s.WatchConnections, s.TCPConnections, s.OpenFDs, s.CPUSeconds)
	return s
}

func (r *Runner) addPhase(p Phase) {
	r.res.Phases = append(r.res.Phases, p)
	lat := ""
	if p.Latency != nil {
		lat = fmt.Sprintf(" p50=%.2fms p95=%.2fms p99=%.2fms", p.Latency.P50, p.Latency.P95, p.Latency.P99)
	}
	r.log("phase %-24s %.2fs ops=%d errors=%d rate=%.1f/s%s %s", p.Name, p.Seconds, p.Ops, p.Errors, p.Rate, lat, p.Note)
}

// parallel runs fn(i) for i in [0,n) with the configured concurrency.
func (r *Runner) parallel(n int, fn func(i int)) {
	var wg sync.WaitGroup
	ch := make(chan int)
	for w := 0; w < r.opts.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		ch <- i
	}
	close(ch)
	wg.Wait()
}

// Run executes all phases. The result is returned even on failure.
func (r *Runner) Run(ctx context.Context) *Result {
	if err := r.run(ctx); err != nil {
		r.res.Failure = err.Error()
		r.log("FAILED: %v", err)
	} else {
		r.res.Success = true
	}
	return r.res
}

func (r *Runner) run(ctx context.Context) error {
	o := r.opts
	r.sample("start")
	// 1. Cluster creation.
	start := time.Now()
	nodes := o.NodesPerCluster
	t := true
	batch := 1000
	created := 0
	for created < o.Clusters {
		n := min(batch, o.Clusters-created)
		res, err := r.admin.BulkCreate(apiserver.BulkCreate{Prefix: o.Prefix, Count: n, Start: created, Spec: apiserver.ClusterSpec{Nodes: &nodes, Available: &t}})
		if err != nil {
			return fmt.Errorf("create clusters: %w", err)
		}
		if res.Existing > 0 {
			return fmt.Errorf("%d clusters with prefix %q already exist", res.Existing, o.Prefix)
		}
		created += n
	}
	d := time.Since(start)
	r.addPhase(Phase{Name: "cluster-create", Seconds: d.Seconds(), Ops: int64(o.Clusters), Rate: float64(o.Clusters) / d.Seconds()})
	if err := r.waitIdle(ctx, "cluster bootstrap"); err != nil {
		return err
	}
	r.addPhase(Phase{Name: "cluster-bootstrap-settled", Seconds: time.Since(start).Seconds(), Note: "nodes, namespaces, default ServiceAccounts/ConfigMaps"})
	r.sample("empty-clusters")

	creds, err := r.admin.AllCredentials(o.Prefix + "-")
	if err != nil {
		return err
	}
	if len(creds) != o.Clusters {
		return fmt.Errorf("expected %d credentials, got %d", o.Clusters, len(creds))
	}
	r.creds = creds
	for _, c := range creds {
		cfg := &rest.Config{Host: c.Server, BearerToken: c.Token, TLSClientConfig: rest.TLSClientConfig{CAData: c.CAData}, QPS: -1, Timeout: time.Minute}
		cs, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return err
		}
		r.clients = append(r.clients, cs)
	}

	// 2. Workload creation.
	if o.Workloads > 0 {
		if err := r.createWorkloads(ctx); err != nil {
			return err
		}
		r.sample("workloads-ready")
	}
	// 3. Reads.
	if o.ReadDuration > 0 {
		r.reads(ctx)
		r.sample("after-reads")
	}
	// 4. Watches.
	if o.WatchClusters > 0 && o.Workloads > 0 {
		if err := r.watches(ctx); err != nil {
			return err
		}
	}
	// 5. Idle (steady state) CPU.
	if o.IdleDuration > 0 && o.ServerPID > 0 {
		_, c0, _ := psSample(o.ServerPID)
		time.Sleep(o.IdleDuration)
		_, c1, _ := psSample(o.ServerPID)
		r.addPhase(Phase{Name: "idle", Seconds: o.IdleDuration.Seconds(), Note: fmt.Sprintf("server CPU %.2f%% of one core while idle", 100*(c1-c0)/o.IdleDuration.Seconds())})
		r.sample("after-idle")
	}
	// 6. Steady state: after the watch history TTL, only live objects remain.
	if o.SteadyWait > 0 {
		time.Sleep(o.SteadyWait)
		r.sample("steady-state")
	}
	// 7. Cleanup.
	if o.Cleanup {
		start := time.Now()
		res, err := r.admin.DeleteClusters(false, o.Prefix+"-")
		if err != nil {
			return err
		}
		d := time.Since(start)
		r.addPhase(Phase{Name: "cluster-delete", Seconds: d.Seconds(), Ops: int64(res.Deleted), Rate: float64(res.Deleted) / d.Seconds()})
		time.Sleep(2 * time.Second)
		r.sample("after-cleanup")
	}
	return nil
}

func (r *Runner) waitIdle(ctx context.Context, what string) error {
	deadline := time.Now().Add(r.opts.Timeout)
	stable := 0
	for time.Now().Before(deadline) {
		st, err := r.admin.Stats(false)
		if err == nil && st.QueueDepth == 0 && st.InFlight == 0 {
			stable++
			if stable >= 3 {
				return nil
			}
		} else {
			stable = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("timeout waiting for %s to settle", what)
}

func appName(i int) string { return fmt.Sprintf("app-%d", i) }

func deployment(name string, replicas int32) *appsv1.Deployment {
	labels := map[string]string{"app.kubernetes.io/name": name, "app.kubernetes.io/part-of": "kwoi-bench"}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "app", Image: "registry.example/" + name + ":1.0.0",
					Ports:     []corev1.ContainerPort{{ContainerPort: 8080, Name: "http"}},
					Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{}},
					Env:       []corev1.EnvVar{{Name: "MODE", Value: "simulated"}},
				}}},
			},
		},
	}
}

// workloadsFor returns the app indexes assigned to cluster ci.
func (r *Runner) workloadsFor(ci int) []int {
	var out []int
	for i := ci; i < r.opts.Workloads; i += r.opts.Clusters {
		out = append(out, i)
	}
	return out
}

func (r *Runner) createWorkloads(ctx context.Context) error {
	o := r.opts
	rec := &recorder{}
	start := time.Now()
	r.parallel(o.Clusters, func(ci int) {
		cs := r.clients[ci]
		for _, wi := range r.workloadsFor(ci) {
			name := appName(wi)
			t0 := time.Now()
			_, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name + "-config"}, Data: map[string]string{"app.properties": "replicas=" + strconv.Itoa(o.Replicas)}}, metav1.CreateOptions{})
			rec.observe(time.Since(t0), err)
			t0 = time.Now()
			_, err = cs.CoreV1().Services("default").Create(ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: corev1.ServiceSpec{Selector: map[string]string{"app.kubernetes.io/name": name}, Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromString("http")}}}}, metav1.CreateOptions{})
			rec.observe(time.Since(t0), err)
			t0 = time.Now()
			_, err = cs.AppsV1().Deployments("default").Create(ctx, deployment(name, int32(o.Replicas)), metav1.CreateOptions{})
			rec.observe(time.Since(t0), err)
		}
	})
	d := time.Since(start)
	p := rec.phase("workload-create", d)
	p.Note = fmt.Sprintf("%d workloads (Deployment+Service+ConfigMap), %d replicas each", o.Workloads, o.Replicas)
	r.addPhase(p)
	if p.Errors > 0 {
		return fmt.Errorf("%d workload create errors", p.Errors)
	}
	if err := r.waitIdle(ctx, "workload readiness"); err != nil {
		return err
	}
	// Verify every Deployment is available, as a client would.
	var notReady atomic.Int64
	verifyRec := &recorder{}
	for attempt := 0; ; attempt++ {
		notReady.Store(0)
		r.parallel(o.Clusters, func(ci int) {
			if len(r.workloadsFor(ci)) == 0 {
				return
			}
			t0 := time.Now()
			l, err := r.clients[ci].AppsV1().Deployments("default").List(ctx, metav1.ListOptions{})
			verifyRec.observe(time.Since(t0), err)
			if err != nil {
				notReady.Add(1)
				return
			}
			for _, dep := range l.Items {
				if dep.Status.AvailableReplicas != int32(o.Replicas) || dep.Status.UpdatedReplicas != int32(o.Replicas) || dep.Status.ObservedGeneration != dep.Generation {
					notReady.Add(1)
				}
			}
		})
		if notReady.Load() == 0 {
			break
		}
		if time.Since(start) > o.Timeout {
			return fmt.Errorf("%d deployments not available after %s", notReady.Load(), o.Timeout)
		}
		time.Sleep(500 * time.Millisecond)
	}
	ready := time.Since(start)
	r.addPhase(Phase{Name: "workload-ready", Seconds: ready.Seconds(), Ops: int64(o.Workloads), Rate: float64(o.Workloads) / ready.Seconds(),
		Note: fmt.Sprintf("all %d Deployments available (%d pods Ready), verified by LIST", o.Workloads, o.Workloads*o.Replicas)})
	r.addPhase(verifyRec.phase("list-deployments-verify", 0))
	return nil
}

func (r *Runner) reads(ctx context.Context) {
	o := r.opts
	getRec, listRec := &recorder{}, &recorder{}
	deadline := time.Now().Add(o.ReadDuration)
	var wg sync.WaitGroup
	for w := 0; w < o.Concurrency; w++ {
		wg.Add(1)
		go func(seed uint64) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(seed, 7))
			for time.Now().Before(deadline) {
				ci := rng.IntN(o.Clusters)
				cs := r.clients[ci]
				if rng.IntN(4) == 0 {
					t0 := time.Now()
					_, err := cs.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
					listRec.observe(time.Since(t0), err)
					continue
				}
				name := "kubernetes"
				var err error
				t0 := time.Now()
				if apps := r.workloadsFor(ci); len(apps) > 0 {
					name = appName(apps[rng.IntN(len(apps))])
					_, err = cs.AppsV1().Deployments("default").Get(ctx, name, metav1.GetOptions{})
				} else {
					_, err = cs.CoreV1().Services("default").Get(ctx, name, metav1.GetOptions{})
				}
				getRec.observe(time.Since(t0), err)
			}
		}(uint64(w))
	}
	wg.Wait()
	r.addPhase(getRec.phase("get", o.ReadDuration))
	p := listRec.phase("list-pods", o.ReadDuration)
	r.addPhase(p)
}

// watches opens one Deployment watch per cluster on WatchClusters clusters, then patches one
// Deployment per cluster and measures delivery latency of the resulting MODIFIED events.
func (r *Runner) watches(ctx context.Context) error {
	o := r.opts
	n := min(o.WatchClusters, o.Clusters)
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type pending struct {
		mu   sync.Mutex
		sent map[string]time.Time
	}
	pend := make([]*pending, n)
	rec := &recorder{}
	var wg sync.WaitGroup
	var opened atomic.Int64
	startOpen := time.Now()
	openRec := &recorder{}
	r.parallel(n, func(ci int) {
		if len(r.workloadsFor(ci)) == 0 {
			return
		}
		pend[ci] = &pending{sent: map[string]time.Time{}}
		t0 := time.Now()
		l, err := r.clients[ci].AppsV1().Deployments("default").List(wctx, metav1.ListOptions{})
		if err != nil {
			openRec.observe(time.Since(t0), err)
			return
		}
		w, err := r.clients[ci].AppsV1().Deployments("default").Watch(wctx, metav1.ListOptions{ResourceVersion: l.ResourceVersion})
		openRec.observe(time.Since(t0), err)
		if err != nil {
			return
		}
		opened.Add(1)
		wg.Add(1)
		go func(p *pending) {
			defer wg.Done()
			for ev := range w.ResultChan() {
				if ev.Type != watch.Modified {
					continue
				}
				dep, ok := ev.Object.(*appsv1.Deployment)
				if !ok {
					continue
				}
				tok := dep.Annotations["kwoi.dev/bench-token"]
				p.mu.Lock()
				if t, ok := p.sent[tok]; ok {
					rec.observe(time.Since(t), nil)
					delete(p.sent, tok)
				}
				p.mu.Unlock()
			}
		}(pend[ci])
	})
	op := openRec.phase("watch-open", time.Since(startOpen))
	op.Note = fmt.Sprintf("%d concurrent watches (LIST+WATCH deployments)", opened.Load())
	r.addPhase(op)
	r.sample("watches-open")
	start := time.Now()
	patchRec := &recorder{}
	r.parallel(n, func(ci int) {
		if pend[ci] == nil {
			return
		}
		tok := strconv.Itoa(ci) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		pend[ci].mu.Lock()
		pend[ci].sent[tok] = time.Now()
		pend[ci].mu.Unlock()
		patch := fmt.Sprintf(`{"metadata":{"annotations":{"kwoi.dev/bench-token":%q}}}`, tok)
		t0 := time.Now()
		_, err := r.clients[ci].AppsV1().Deployments("default").Patch(wctx, appName(r.workloadsFor(ci)[0]), types.MergePatchType, []byte(patch), metav1.PatchOptions{})
		patchRec.observe(time.Since(t0), err)
	})
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && rec.ops.Load() < patchRec.ops.Load()-patchRec.errs.Load() {
		time.Sleep(50 * time.Millisecond)
	}
	r.addPhase(patchRec.phase("patch", time.Since(start)))
	p := rec.phase("watch-delivery", time.Since(start))
	p.Note = fmt.Sprintf("client-observed latency from PATCH send to MODIFIED receipt; %d/%d delivered", rec.ops.Load(), patchRec.ops.Load())
	r.addPhase(p)
	cancel()
	wg.Wait()
	if rec.ops.Load() < patchRec.ops.Load()-patchRec.errs.Load() {
		return fmt.Errorf("watch events lost: %d delivered of %d", rec.ops.Load(), patchRec.ops.Load())
	}
	return nil
}

// WriteJSON writes the result.
func (res *Result) WriteJSON(path string) error {
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// Markdown renders a human-readable report.
func (res *Result) Markdown() string {
	var b strings.Builder
	o := res.Options
	fmt.Fprintf(&b, "### Scenario `%s`: %d clusters, %d workloads x %d replicas, %d nodes/cluster\n\n", o.Scenario, o.Clusters, o.Workloads, o.Replicas, o.NodesPerCluster)
	status := "success"
	if !res.Success {
		status = "FAILED: " + res.Failure
	}
	fmt.Fprintf(&b, "Started %s, result: **%s**\n\n", res.Started.Format(time.RFC3339), status)
	b.WriteString("| Phase | Seconds | Ops | Errors | Ops/s | p50 ms | p95 ms | p99 ms | Note |\n|---|---:|---:|---:|---:|---:|---:|---:|---|\n")
	for _, p := range res.Phases {
		p50, p95, p99 := "", "", ""
		if p.Latency != nil {
			p50, p95, p99 = fmt.Sprintf("%.2f", p.Latency.P50), fmt.Sprintf("%.2f", p.Latency.P95), fmt.Sprintf("%.2f", p.Latency.P99)
		}
		rate := ""
		if p.Rate > 0 {
			rate = fmt.Sprintf("%.0f", p.Rate)
		}
		fmt.Fprintf(&b, "| %s | %.2f | %d | %d | %s | %s | %s | %s | %s |\n", p.Name, p.Seconds, p.Ops, p.Errors, rate, p50, p95, p99, p.Note)
	}
	b.WriteString("\n| After | RSS MiB | Heap in use MiB | Goroutines | Objects | Clusters | Watches | TCP conns | FDs | CPU s (cumulative) | GCs | GC pause total ms |\n|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, s := range res.Samples {
		fmt.Fprintf(&b, "| %s | %.1f | %.1f | %d | %d | %d | %d | %d | %d | %.1f | %d | %.1f |\n", s.After, s.RSSMiB, s.HeapInuseMiB, s.Goroutines, s.Objects, s.Clusters, s.WatchConnections, s.TCPConnections, s.OpenFDs, s.CPUSeconds, s.NumGC, s.GCPauseTotalMs)
	}
	b.WriteString("\n")
	return b.String()
}

var _ = apierrors.IsNotFound
