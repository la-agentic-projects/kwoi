package integration

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/scenario"
)

// TestScenarioOnHundredClusters runs scenarios over the admin API (real HTTPS) on 100 clusters
// and checks what standard clients observe (task 16).
func TestScenarioOnHundredClusters(t *testing.T) {
	prefix := fmt.Sprintf("sc-%d-", os.Getpid()%1000)
	cs := make([]*cluster.Cluster, 100)
	for i := range cs {
		cfg := sim.Clusters.Defaults()
		cfg.Nodes = 0
		cfg.Labels = map[string]string{"half": fmt.Sprint(i % 2)}
		c, err := sim.Clusters.Create(fmt.Sprintf("%s%03d", prefix, i), cfg)
		if err != nil {
			t.Fatal(err)
		}
		cs[i] = c
	}
	t.Cleanup(func() {
		for _, c := range cs {
			_ = sim.Clusters.Delete(c.Name)
		}
	})
	ac, err := adminclient.New(sim.Server.URL(), sim.Server.CA.CertPEM, sim.Server.AdminToken())
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/namespaces/default/configmaps"

	// 1. http-503 on 40 of the 100 clusters, chosen by seed, expiring after 1.5 s.
	sc, err := ac.StartScenario(scenario.Spec{Type: scenario.HTTP503, Prefix: prefix, Clusters: "40", Seed: 1,
		Duration: metav1.Duration{Duration: 1500 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	again, err := ac.GetScenario(sc.ID)
	if err != nil || len(again.Targets) != 40 {
		t.Fatalf("describe: %v %+v", err, again)
	}
	target := map[string]bool{}
	for _, n := range again.Targets {
		target[n] = true
	}
	for _, c := range cs {
		code, _, _ := rawGet(t, c, path)
		want := http.StatusOK
		if target[c.Name] {
			want = http.StatusServiceUnavailable
		}
		if code != want {
			t.Fatalf("%s: got %d, want %d", c.Name, code, want)
		}
	}
	// Same seed and cluster set select the same clusters (checked via a second scenario
	// after the first has ended).
	eventually(t, 5*time.Second, "scenario expiry", func() (bool, error) {
		l, err := ac.ListScenarios()
		return len(l) == 0, err
	})
	for _, c := range cs {
		if code, _, _ := rawGet(t, c, path); code != http.StatusOK {
			t.Fatalf("%s after expiry: %d", c.Name, code)
		}
	}
	sc2, err := ac.StartScenario(scenario.Spec{Type: scenario.Timeout, Prefix: prefix, Clusters: "40", Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := ac.GetScenario(sc2.ID)
	if strings.Join(d2.Targets, ",") != strings.Join(again.Targets, ",") {
		t.Fatal("same seed selected different clusters")
	}
	// Overlap is a 409 Conflict.
	_, err = ac.StartScenario(scenario.Spec{Type: scenario.HTTP429, Prefix: prefix})
	if !apierrors.IsConflict(err) {
		t.Fatalf("overlap: %v", err)
	}
	if err := ac.StopScenario(sc2.ID); err != nil {
		t.Fatal(err)
	}
	if err := ac.StopScenario(sc2.ID); !apierrors.IsNotFound(err) {
		t.Fatalf("stop twice: %v", err)
	}
	// Invalid spec is a 400.
	if _, err := ac.StartScenario(scenario.Spec{Type: "nope"}); !apierrors.IsBadRequest(err) {
		t.Fatalf("invalid: %v", err)
	}

	// 2. api-unreachable by label selector: client-go sees 503, the other half is unaffected.
	sc3, err := ac.StartScenario(scenario.Spec{Type: scenario.APIUnreachable, Prefix: prefix, Selector: "half=1"})
	if err != nil || sc3.Count != 50 {
		t.Fatalf("selector scenario: %v %+v", err, sc3)
	}
	csDown, _ := clients(t, restConfig(cs[1]))
	csUp, _ := clients(t, restConfig(cs[0]))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := csDown.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); !apierrors.IsServiceUnavailable(err) {
		t.Fatalf("unreachable cluster: %v", err)
	}
	if _, err := csUp.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); err != nil {
		t.Fatalf("unaffected cluster: %v", err)
	}
	_ = ac.StopScenario(sc3.ID)
	if _, err := csDown.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); err != nil {
		t.Fatalf("after stop: %v", err)
	}

	// 3. cluster-removal with recovery: the old kubeconfig works again, objects are gone.
	victim := cs[7]
	before := restConfig(victim)
	cv, _ := clients(t, before)
	if _, err := cv.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "before-removal"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	sc4, err := ac.StartScenario(scenario.Spec{Type: scenario.ClusterRemoval, Names: []string{victim.Name}, Recover: true,
		Duration: metav1.Duration{Duration: 500 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cv.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); err == nil {
		t.Fatal("removed cluster still answers")
	}
	eventually(t, 5*time.Second, "cluster recovery", func() (bool, error) {
		_, err := cv.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
		return err == nil, nil
	})
	if _, err := cv.CoreV1().ConfigMaps("default").Get(ctx, "before-removal", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("recovered cluster should start empty: %v", err)
	}
	if _, err := ac.GetScenario(sc4.ID); !apierrors.IsNotFound(err) {
		t.Fatalf("scenario not ended: %v", err)
	}
}
