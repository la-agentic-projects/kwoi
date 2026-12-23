package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/ui"
)

type fakeScenarios []ui.ScenarioInfo

func (f fakeScenarios) Active() []ui.ScenarioInfo { return f }

// TestUI checks the read-only web UI API (ADR 0025) against live clusters: status
// classification, counts, search, the detail view and the guards (loopback Host only, GET only,
// no credentials in answers).
func TestUI(t *testing.T) {
	prefix := fmt.Sprintf("ui-%d-", os.Getpid()%1000)
	mk := func(name string, mut func(*cluster.Config)) *cluster.Cluster {
		cfg := sim.Clusters.Defaults()
		cfg.Nodes = 2
		if mut != nil {
			mut(&cfg)
		}
		c, err := sim.Clusters.Create(prefix+name, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sim.Clusters.Delete(c.Name) })
		return c
	}
	work := mk("work", nil)
	mk("down", func(c *cluster.Config) { c.Available = false })
	mk("slow", func(c *cluster.Config) {
		c.Faults = &cluster.Faults{Latency: metav1.Duration{Duration: time.Millisecond}}
	})
	mk("scen", nil)

	cs := kubernetes.NewForConfigOrDie(restConfig(work))
	ctx := context.Background()
	for name, image := range map[string]string{"good": "nginx:1.27", "broken": "registry.invalid/bad:1"} {
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: appsv1.DeploymentSpec{
			Replicas: new(int32(2)),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: image}}}},
		}}
		if _, err := cs.AppsV1().Deployments("default").Create(ctx, d, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	u := ui.New(ui.Options{Listen: "127.0.0.1:0", Version: "test", APIServer: sim.Server.URL(), Clusters: sim.Clusters,
		Scenarios: fakeScenarios{{ID: "sc-1", Type: "http-503", Count: 1, Targets: []string{prefix + "scen"}}}})
	if err := u.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.Shutdown(context.Background()) })
	base := u.URL()

	get := func(path string, v any) string {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
		}
		if v != nil {
			if err := json.Unmarshal(b, v); err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
		}
		return string(b)
	}

	type row struct {
		Name, Status, StatusText string
		Counts                   ui.Counts
	}
	var list struct {
		Total int
		Items []row
	}
	status := map[string]row{}
	deadline := time.Now().Add(20 * time.Second)
	for {
		get("/api/clusters?q="+prefix, &list)
		for _, r := range list.Items {
			status[strings.TrimPrefix(r.Name, prefix)] = r
		}
		w := status["work"].Counts
		if w.Pods == 4 && w.PodsRunning == 2 && w.PodsFailing == 2 && w.DeploymentsAvailable == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("counts of %swork did not converge: %+v", prefix, w)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if list.Total != 4 {
		t.Fatalf("search %q: total %d, want 4", prefix, list.Total)
	}
	want := map[string]string{"down": ui.StatusOutage, "scen": ui.StatusScenario, "slow": ui.StatusFaults, "work": ui.StatusDegraded}
	for name, st := range want {
		if status[name].Status != st {
			t.Errorf("%s: status %q (%s), want %q", name, status[name].Status, status[name].StatusText, st)
		}
	}
	if list.Items[0].Status != ui.StatusOutage {
		t.Errorf("list not sorted by status, first item %+v", list.Items[0])
	}
	if w := status["work"].Counts; w.Nodes != 2 || w.NodesReady != 2 || w.Deployments != 2 {
		t.Errorf("work counts %+v", w)
	}

	var outage struct{ Total int }
	get("/api/clusters?status=outage&q="+prefix, &outage)
	if outage.Total != 1 {
		t.Errorf("status=outage: total %d, want 1", outage.Total)
	}

	var detail struct {
		Name        string
		Deployments []struct {
			Name            string
			Ready, Replicas int32
			Image           string
		}
		Nodes []struct {
			Name  string
			Ready bool
			Pods  int
		}
	}
	body := get("/api/clusters/"+work.Name, &detail)
	if len(detail.Deployments) != 2 || len(detail.Nodes) != 2 {
		t.Fatalf("detail: %+v", detail)
	}
	pods := 0
	for _, n := range detail.Nodes {
		pods += n.Pods
	}
	if pods != 4 {
		t.Errorf("pods on nodes: %d, want 4", pods)
	}

	var sum struct {
		Clusters struct{ Total, Outage int }
		Map      struct {
			ClustersPerCell int
			Cells           []string
		}
	}
	sumBody := get("/api/summary", &sum)
	if sum.Clusters.Total < 4 || sum.Clusters.Outage < 1 || len(sum.Map.Cells) == 0 {
		t.Errorf("summary: %+v", sum)
	}

	tok := sim.Server.Credentials(work).Token
	for _, b := range []string{body, sumBody} {
		if strings.Contains(b, tok) {
			t.Fatal("UI answer contains a cluster token")
		}
	}
	if !strings.Contains(get("/", nil), "app.js") {
		t.Error("index page not served")
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/api/summary", nil)
	req.Host = "attacker.example"
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host: %v %v, want 403", resp.StatusCode, err)
	}
	if resp, err := http.Post(base+"/api/summary", "application/json", nil); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %v %v, want 405", resp.StatusCode, err)
	}
	if resp, err := http.Get(base + "/api/clusters/" + prefix + "missing"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing cluster: %v %v, want 404", resp.StatusCode, err)
	}
}
