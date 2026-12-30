// Package radar runs Skyhook Radar (github.com/skyhook-io/radar), a Kubernetes UI and MCP server
// that reads clusters through a kubeconfig, unmodified against simulated clusters. KWOI's workload
// faults (failing image pulls, unreachable nodes, outages) must show up in Radar's dashboard, issue
// list and MCP tools; switching kubeconfig contexts must switch clusters without mixing them up.
// Run through scripts/radar-e2e.sh (docs/integrations.md).
//
// Env: RADAR=1, RADAR_BIN (kubectl-radar binary), KWOI_DATA_DIR (data dir of a running
// `kwoi serve`), HELM (optional helm binary for the Helm view), RADAR_CONTEXTS (contexts for
// TestRadarFleetSweep, default 100), RADAR_FAULTY (clusters with a failing image there, default 5).
package radar

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/cluster"
)

var ctx = context.Background()

func env(t *testing.T) (*adminclient.Client, string) {
	t.Helper()
	if os.Getenv("RADAR") != "1" {
		t.Skip("RADAR!=1: run scripts/radar-e2e.sh")
	}
	bin := os.Getenv("RADAR_BIN")
	if bin == "" {
		t.Fatal("RADAR_BIN not set")
	}
	admin, err := adminclient.FromDataDir(os.Getenv("KWOI_DATA_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	return admin, bin
}

// fleet creates n clusters named <prefix>-NNNNN and writes one kubeconfig with a context per
// cluster (context name = cluster name, current context = the first).
func fleet(t *testing.T, admin *adminclient.Client, prefix string, n int) ([]apiserver.Credentials, string) {
	t.Helper()
	_, _ = admin.DeleteClusters(false, prefix+"-")
	t.Cleanup(func() { _, _ = admin.DeleteClusters(false, prefix+"-") })
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: prefix, Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix + "-")
	if err != nil || len(creds) != n {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	sort.Slice(creds, func(i, j int) bool { return creds[i].Name < creds[j].Name })
	cfg := clientcmdapi.NewConfig()
	for _, cr := range creds {
		cfg.Clusters[cr.Name] = &clientcmdapi.Cluster{Server: cr.Server, CertificateAuthorityData: cr.CAData}
		cfg.AuthInfos[cr.Name] = &clientcmdapi.AuthInfo{Token: cr.Token}
		cfg.Contexts[cr.Name] = &clientcmdapi.Context{Cluster: cr.Name, AuthInfo: cr.Name, Namespace: "default"}
	}
	cfg.CurrentContext = creds[0].Name
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
	return creds, path
}

func simClient(cr apiserver.Credentials) *kubernetes.Clientset {
	return kubernetes.NewForConfigOrDie(&rest.Config{Host: cr.Server, BearerToken: cr.Token,
		TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}, QPS: 50, Burst: 100})
}

func deploy(t *testing.T, c kubernetes.Interface, ns, name, image string, replicas int32) {
	t.Helper()
	_, _ = c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
	lbl := map[string]string{"app": name}
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}}}}}
	if _, err := c.AppsV1().Deployments(ns).Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// radar is one running Radar process.
type radar struct {
	base string
	cmd  *exec.Cmd
	log  *bytes.Buffer
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startRadar runs Radar with its own HOME (no saved settings) and waits until /api/health answers.
func startRadar(t *testing.T, bin, kubeconfig string) (*radar, time.Duration) {
	t.Helper()
	port := freePort(t)
	r := &radar{base: fmt.Sprintf("http://127.0.0.1:%d", port), log: &bytes.Buffer{}}
	r.cmd = exec.Command(bin, "--kubeconfig", kubeconfig, "--no-browser", "--port", strconv.Itoa(port),
		"--disable-self-upgrade", "--disable-exec")
	r.cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "KUBECONFIG=")
	r.cmd.Stdout, r.cmd.Stderr = r.log, r.log
	start := time.Now()
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { _ = r.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = r.cmd.Process.Kill()
		}
		if t.Failed() {
			t.Logf("radar log (tail):\n%s", tail(r.log.String(), 40))
		}
	})
	eventually(t, 2*time.Minute, "radar /api/health healthy", func() (bool, string) {
		var h map[string]any
		err := r.get("/api/health", &h)
		return err == nil && h["status"] == "healthy", fmt.Sprint(err, h["status"])
	})
	return r, time.Since(start)
}

func tail(s string, n int) string {
	l := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

func (r *radar) get(path string, out any) error {
	resp, err := http.Get(r.base + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return fmt.Errorf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	return json.Unmarshal(b, out)
}

// switchTo switches Radar's context and returns how long the switch call took.
func (r *radar) switchTo(t *testing.T, name string) time.Duration {
	t.Helper()
	start := time.Now()
	resp, err := http.Post(r.base+"/api/contexts/"+name, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("switch to %s: %d %s", name, resp.StatusCode, b)
	}
	d := time.Since(start)
	eventually(t, time.Minute, "radar serving "+name, func() (bool, string) {
		var c struct {
			Context, State string
		}
		err := r.get("/api/connection", &c)
		return err == nil && c.Context == name && c.State == "connected", fmt.Sprint(c, err)
	})
	return d
}

type issue struct {
	Kind, Namespace, Name, Category, Severity, Message string
}

func (r *radar) issues(t *testing.T) []issue {
	t.Helper()
	var l struct{ Issues []issue }
	if err := r.get("/api/issues", &l); err != nil {
		t.Fatal(err)
	}
	return l.Issues
}

func hasIssue(l []issue, kind, name, category string) bool {
	for _, i := range l {
		if i.Kind == kind && i.Name == name && i.Category == category {
			return true
		}
	}
	return false
}

type dashboard struct {
	Cluster struct {
		Name      string
		Version   string
		Connected bool
	}
	ResourceCounts struct {
		Nodes struct{ Total, Ready, NotReady int }
		Pods  struct{ Total, Running, Pending int }
	}
}

func eventually(t *testing.T, timeout time.Duration, what string, cond func() (bool, string)) time.Duration {
	t.Helper()
	start := time.Now()
	last := ""
	for time.Since(start) < timeout {
		if ok, detail := cond(); ok {
			if what != "" {
				t.Logf("%s after %s", what, time.Since(start).Round(time.Millisecond))
			}
			return time.Since(start)
		} else {
			last = detail
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("timeout (%s) waiting for %s: %s", timeout, what, last)
	return 0
}

// mcp is a minimal streamable-HTTP MCP client (JSON-RPC over POST, SSE or JSON responses).
type mcp struct {
	url, session string
	id           int
}

func (m *mcp) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	m.id++
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.id, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, m.url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if m.session != "" {
		req.Header.Set("Mcp-Session-Id", m.session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		m.session = s
	}
	raw, _ := io.ReadAll(resp.Body)
	payload := raw
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(bytes.NewReader(raw))
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				payload = []byte(d)
			}
		}
	}
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatalf("%s: %v: %s", method, err, tail(string(raw), 5))
	}
	if e, ok := out["error"]; ok {
		t.Fatalf("%s: %v", method, e)
	}
	res, _ := out["result"].(map[string]any)
	return res
}

func (m *mcp) notify(t *testing.T, method string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	req, _ := http.NewRequest(http.MethodPost, m.url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", m.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// toolText calls an MCP tool and returns the concatenated text content.
func (m *mcp) toolText(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	res := m.call(t, "tools/call", map[string]any{"name": name, "arguments": args})
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("tool %s returned an error: %v", name, res["content"])
	}
	var sb strings.Builder
	content, _ := res["content"].([]any)
	for _, c := range content {
		if m, ok := c.(map[string]any); ok {
			s, _ := m["text"].(string)
			sb.WriteString(s)
		}
	}
	return sb.String()
}

func TestRadar(t *testing.T) {
	admin, bin := env(t)
	creds, kc := fleet(t, admin, "rdr", 3)
	a, b := creds[0], creds[1]
	simA := simClient(a)

	// Cluster a: a healthy Deployment and one whose image pull fails (KWOI workload fault).
	if _, err := admin.UpdateCluster(a.Name, apiserver.ClusterSpec{Workload: &cluster.WorkloadFaults{FailingImages: []string{"nginx:1.99"}}}); err != nil {
		t.Fatal(err)
	}
	deploy(t, simA, "shop", "web", "nginx:1.27", 2)
	deploy(t, simA, "shop", "broken", "nginx:1.99", 1)
	deploy(t, simClient(b), "shop", "web", "nginx:1.27", 2)

	r, startup := startRadar(t, bin, kc)
	t.Logf("radar healthy %.1fs after start (3 contexts)", startup.Seconds())

	t.Run("dashboard-shows-simulated-cluster", func(t *testing.T) {
		eventually(t, time.Minute, "dashboard counts", func() (bool, string) {
			var d dashboard
			if err := r.get("/api/dashboard", &d); err != nil {
				return false, err.Error()
			}
			ok := d.Cluster.Name == a.Name && d.Cluster.Connected && d.ResourceCounts.Nodes.Total == 3 &&
				d.ResourceCounts.Nodes.Ready == 3 && d.ResourceCounts.Pods.Total == 3 && d.ResourceCounts.Pods.Running == 2
			return ok, fmt.Sprintf("%+v", d)
		})
	})

	t.Run("image-pull-failure-is-an-issue", func(t *testing.T) {
		eventually(t, time.Minute, "issue image_pull_failed for Deployment broken", func() (bool, string) {
			l := r.issues(t)
			return hasIssue(l, "Deployment", "broken", "image_pull_failed"), fmt.Sprint(l)
		})
		if l := r.issues(t); hasIssue(l, "Deployment", "web", "image_pull_failed") {
			t.Errorf("healthy Deployment web reported: %v", l)
		}
	})

	t.Run("not-ready-node-is-an-issue", func(t *testing.T) {
		if _, err := admin.UpdateCluster(a.Name, apiserver.ClusterSpec{Workload: &cluster.WorkloadFaults{
			FailingImages: []string{"nginx:1.99"}, NotReadyNodes: 1}}); err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, "node kwoi-node-2 NotReady in dashboard and issues", func() (bool, string) {
			var d dashboard
			if err := r.get("/api/dashboard", &d); err != nil {
				return false, err.Error()
			}
			l := r.issues(t)
			return d.ResourceCounts.Nodes.NotReady == 1 && hasIssue(l, "Node", "kwoi-node-2", "node_not_ready"),
				fmt.Sprintf("nodes %+v issues %v", d.ResourceCounts.Nodes, l)
		})
		if _, err := admin.UpdateCluster(a.Name, apiserver.ClusterSpec{Workload: &cluster.WorkloadFaults{FailingImages: []string{"nginx:1.99"}}}); err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, "node issue cleared after recovery", func() (bool, string) {
			l := r.issues(t)
			return !hasIssue(l, "Node", "kwoi-node-2", "node_not_ready"), fmt.Sprint(l)
		})
	})

	t.Run("outage-marks-api-unreachable", func(t *testing.T) {
		off, on := false, true
		if _, err := admin.UpdateCluster(a.Name, apiserver.ClusterSpec{Available: &off}); err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, "apiUnreachableSince set", func() (bool, string) {
			var c map[string]any
			err := r.get("/api/connection", &c)
			return err == nil && c["apiUnreachableSince"] != nil && c["apiUnreachableSince"] != "", fmt.Sprint(c["apiUnreachableSince"], err)
		})
		if _, err := admin.UpdateCluster(a.Name, apiserver.ClusterSpec{Available: &on}); err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, "apiUnreachableSince cleared after recovery", func() (bool, string) {
			var c map[string]any
			err := r.get("/api/connection", &c)
			return err == nil && (c["apiUnreachableSince"] == nil || c["apiUnreachableSince"] == ""), fmt.Sprint(c["apiUnreachableSince"], err)
		})
	})

	t.Run("helm-release-view", func(t *testing.T) {
		helm := os.Getenv("HELM")
		if helm == "" {
			t.Skip("HELM not set")
		}
		out, err := exec.Command(helm, "--kubeconfig", kc, "--kube-context", a.Name, "install", "podinfo", "podinfo",
			"--repo", "https://stefanprodan.github.io/podinfo", "--version", "7.1.0", "-n", "podinfo",
			"--create-namespace", "--set", "replicaCount=2", "--wait", "--timeout", "2m").CombinedOutput()
		if err != nil {
			t.Fatalf("helm install: %v\n%s", err, out)
		}
		eventually(t, time.Minute, "podinfo release deployed and healthy in Radar", func() (bool, string) {
			var l []struct{ Name, Namespace, ChartVersion, Status, ResourceHealth, HealthSummary string }
			if err := r.get("/api/helm/releases", &l); err != nil {
				return false, err.Error()
			}
			for _, x := range l {
				if x.Name == "podinfo" && x.ChartVersion == "7.1.0" && x.Status == "deployed" && x.ResourceHealth == "healthy" {
					return true, ""
				}
			}
			return false, fmt.Sprintf("%+v", l)
		})
	})

	t.Run("mcp-readonly-issues-and-diagnose", func(t *testing.T) {
		m := &mcp{url: r.base + "/mcp-readonly"}
		m.call(t, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "kwoi-e2e", "version": "1"}})
		m.notify(t, "notifications/initialized")
		tools := m.call(t, "tools/list", map[string]any{})
		names := map[string]bool{}
		list, _ := tools["tools"].([]any)
		for _, x := range list {
			if tm, ok := x.(map[string]any); ok {
				names[fmt.Sprint(tm["name"])] = true
			}
		}
		for _, want := range []string{"issues", "diagnose", "list_resources"} {
			if !names[want] {
				t.Fatalf("MCP tool %s missing: %v", want, names)
			}
		}
		if txt := m.toolText(t, "issues", map[string]any{}); !strings.Contains(txt, "broken") || !strings.Contains(txt, "image_pull_failed") {
			t.Fatalf("issues tool does not report the failing Deployment: %s", tail(txt, 5))
		}
		txt := m.toolText(t, "diagnose", map[string]any{"kind": "Deployment", "namespace": "shop", "name": "broken"})
		if !strings.Contains(txt, "simulated image pull failure") {
			t.Fatalf("diagnose does not carry the pod's pull error: %.600s", txt)
		}
	})

	t.Run("context-switch-isolation", func(t *testing.T) {
		d := r.switchTo(t, b.Name)
		t.Logf("switch to %s took %s", b.Name, d.Round(time.Millisecond))
		eventually(t, time.Minute, "dashboard of "+b.Name, func() (bool, string) {
			var db dashboard
			if err := r.get("/api/dashboard", &db); err != nil {
				return false, err.Error()
			}
			return db.Cluster.Name == b.Name && db.ResourceCounts.Pods.Running == 2, fmt.Sprintf("%+v", db)
		})
		if l := r.issues(t); hasIssue(l, "Deployment", "broken", "image_pull_failed") {
			t.Fatalf("issue of %s shown for %s: %v", a.Name, b.Name, l)
		}
		r.switchTo(t, a.Name)
		eventually(t, time.Minute, "issue back after switching to "+a.Name, func() (bool, string) {
			l := r.issues(t)
			return hasIssue(l, "Deployment", "broken", "image_pull_failed"), fmt.Sprint(l)
		})
	})
}

// TestRadarFleetSweep: one kubeconfig with RADAR_CONTEXTS simulated clusters, each with a
// Deployment; RADAR_FAULTY random clusters get a failing image. Radar switches through every
// context and must find exactly the faulty clusters. Measures startup, switch times and Radar's
// resident memory.
func TestRadarFleetSweep(t *testing.T) {
	admin, bin := env(t)
	n, faulty := 100, 5
	if v, err := strconv.Atoi(os.Getenv("RADAR_CONTEXTS")); err == nil && v > 0 {
		n = v
	}
	if v, err := strconv.Atoi(os.Getenv("RADAR_FAULTY")); err == nil && v >= 0 && v <= n {
		faulty = v
	}
	creds, kc := fleet(t, admin, "rds", n)
	rng := rand.New(rand.NewSource(1))
	want := map[string]bool{}
	for _, i := range rng.Perm(n)[:faulty] {
		want[creds[i].Name] = true
	}
	for _, cr := range creds {
		image := "nginx:1.27"
		if want[cr.Name] {
			if _, err := admin.UpdateCluster(cr.Name, apiserver.ClusterSpec{Workload: &cluster.WorkloadFaults{FailingImages: []string{"nginx:1.99"}}}); err != nil {
				t.Fatal(err)
			}
			image = "nginx:1.99"
		}
		deploy(t, simClient(cr), "shop", "web", image, 2)
	}
	r, startup := startRadar(t, bin, kc)
	var ctxs []map[string]any
	if err := r.get("/api/contexts", &ctxs); err != nil || len(ctxs) != n {
		t.Fatalf("contexts: %v %d", err, len(ctxs))
	}
	t.Logf("radar healthy %.1fs after start with %d contexts", startup.Seconds(), n)

	found := map[string]bool{}
	var switches []time.Duration
	sweep := time.Now()
	for i, cr := range creds {
		if i > 0 {
			switches = append(switches, r.switchTo(t, cr.Name))
		}
		// A switch rebuilds the caches; wait until the Deployment is listed before judging.
		eventually(t, time.Minute, "", func() (bool, string) {
			var d dashboard
			err := r.get("/api/dashboard", &d)
			return err == nil && d.Cluster.Name == cr.Name && d.ResourceCounts.Pods.Total == 2, fmt.Sprintf("%+v %v", d, err)
		})
		if want[cr.Name] {
			eventually(t, time.Minute, "", func() (bool, string) {
				return hasIssue(r.issues(t), "Deployment", "web", "image_pull_failed"), ""
			})
		}
		if hasIssue(r.issues(t), "Deployment", "web", "image_pull_failed") {
			found[cr.Name] = true
		}
	}
	elapsed := time.Since(sweep)
	sort.Slice(switches, func(i, j int) bool { return switches[i] < switches[j] })
	p := func(q float64) time.Duration {
		if len(switches) == 0 {
			return 0
		}
		return switches[int(q*float64(len(switches)-1))].Round(time.Millisecond)
	}
	t.Logf("swept %d contexts in %.0fs; switch call p50 %s p95 %s max %s; faulty found %d/%d",
		n, elapsed.Seconds(), p(0.5), p(0.95), p(1), len(found), len(want))
	if out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(r.cmd.Process.Pid)).Output(); err == nil {
		if kb, err := strconv.Atoi(strings.TrimSpace(string(out))); err == nil {
			t.Logf("radar RSS after the sweep: %d MiB", kb/1024)
		}
	}
	for name := range want {
		if !found[name] {
			t.Errorf("faulty cluster %s not reported", name)
		}
	}
	for name := range found {
		if !want[name] {
			t.Errorf("healthy cluster %s reported as faulty", name)
		}
	}
}
