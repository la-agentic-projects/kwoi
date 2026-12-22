package integration

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/cluster"
)

// Task 14: per-cluster API fault injection, exercised over real HTTPS with client-go and a plain
// HTTP client (to see status codes and headers without client-go's retry logic).

func setFaults(t *testing.T, c *cluster.Cluster, f *cluster.Faults) {
	t.Helper()
	if _, err := sim.Clusters.Update(c.Name, func(cfg *cluster.Config) error { cfg.Faults = f; return nil }); err != nil {
		t.Fatal(err)
	}
}

func ms(d time.Duration) metav1.Duration { return metav1.Duration{Duration: d} }

// rawGet performs one GET without retries and returns status, Retry-After and decoded Status reason.
func rawGet(t *testing.T, c *cluster.Cluster, path string) (int, string, metav1.StatusReason) {
	t.Helper()
	cr := sim.Server.Credentials(c)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cr.CAData)
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, _ := http.NewRequest(http.MethodGet, cr.Server+path, nil)
	req.Header.Set("Authorization", "Bearer "+cr.Token)
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var st metav1.Status
	_ = json.Unmarshal(body, &st)
	return resp.StatusCode, resp.Header.Get("Retry-After"), st.Reason
}

func median(ds []time.Duration) time.Duration {
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	return ds[len(ds)/2]
}

func TestFaultLatencyAndIsolation(t *testing.T) {
	slow, rcSlow := newCluster(t, 0)
	_, rcFast := newCluster(t, 0)
	csSlow, _ := clients(t, rcSlow)
	csFast, _ := clients(t, rcFast)
	ctx := context.Background()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "probe"}}
	if _, err := csSlow.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := csFast.CoreV1().ConfigMaps("default").Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	setFaults(t, slow, &cluster.Faults{Latency: ms(100 * time.Millisecond)})

	var slowD, fastD []time.Duration
	for i := 0; i < 15; i++ {
		s := time.Now()
		if _, err := csSlow.CoreV1().ConfigMaps("default").Get(ctx, "probe", metav1.GetOptions{}); err != nil {
			t.Fatal(err)
		}
		slowD = append(slowD, time.Since(s))
		s = time.Now()
		if _, err := csFast.CoreV1().ConfigMaps("default").Get(ctx, "probe", metav1.GetOptions{}); err != nil {
			t.Fatal(err)
		}
		fastD = append(fastD, time.Since(s))
	}
	medSlow, mf := median(slowD), median(fastD)
	t.Logf("median GET latency: faulty cluster %s, other cluster %s", medSlow, mf)
	if medSlow < 100*time.Millisecond || medSlow > 120*time.Millisecond {
		t.Fatalf("median %s outside configured 100ms +20%%", medSlow)
	}
	if mf > 20*time.Millisecond {
		t.Fatalf("other cluster affected: median %s", mf)
	}

	// Watches are delayed before the stream is established.
	s := time.Now()
	w, err := csSlow.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w.Stop()
	if d := time.Since(s); d < 100*time.Millisecond {
		t.Fatalf("watch established after %s, want >= latency", d)
	}

	// Removing the profile restores normal behavior immediately.
	setFaults(t, slow, &cluster.Faults{})
	s = time.Now()
	if _, err := csSlow.CoreV1().ConfigMaps("default").Get(ctx, "probe", metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(s); d > 50*time.Millisecond {
		t.Fatalf("latency after removal: %s", d)
	}
}

func TestFaultErrorCodes(t *testing.T) {
	c, rc := newCluster(t, 0)
	path := "/api/v1/namespaces/default/configmaps"
	for _, tc := range []struct {
		code       int
		reason     metav1.StatusReason
		retryAfter bool
	}{
		{http.StatusTooManyRequests, metav1.StatusReasonTooManyRequests, true},
		{http.StatusInternalServerError, metav1.StatusReasonInternalError, false},
		{http.StatusServiceUnavailable, metav1.StatusReasonServiceUnavailable, true},
	} {
		setFaults(t, c, &cluster.Faults{ErrorRate: 1, ErrorCode: tc.code})
		code, ra, reason := rawGet(t, c, path)
		if code != tc.code || reason != tc.reason || (ra != "") != tc.retryAfter {
			t.Fatalf("want %d %s retryAfter=%t, got %d %s Retry-After=%q", tc.code, tc.reason, tc.retryAfter, code, reason, ra)
		}
	}
	// client-go maps the injected 500 to a typed API error (no automatic retry for 500).
	setFaults(t, c, &cluster.Faults{ErrorRate: 1, ErrorCode: http.StatusInternalServerError})
	cs, _ := clients(t, rc)
	if _, err := cs.CoreV1().ConfigMaps("default").List(context.Background(), metav1.ListOptions{}); !apierrors.IsInternalError(err) {
		t.Fatalf("client-go error: %v", err)
	}
	// Health endpoints are part of the API and fail too.
	setFaults(t, c, &cluster.Faults{ErrorRate: 1})
	if code, _, _ := rawGet(t, c, "/version"); code != http.StatusServiceUnavailable {
		t.Fatalf("/version with error profile: %d", code)
	}
}

func TestFaultTimeout(t *testing.T) {
	c, rc := newCluster(t, 0)
	setFaults(t, c, &cluster.Faults{TimeoutRate: 1, TimeoutAfter: ms(300 * time.Millisecond)})
	cs, _ := clients(t, rc)

	// The server aborts the request after TimeoutAfter without a response.
	s := time.Now()
	_, err := cs.CoreV1().ConfigMaps("default").List(context.Background(), metav1.ListOptions{})
	d := time.Since(s)
	if err == nil {
		t.Fatal("expected the aborted request to fail")
	}
	if _, isStatus := err.(apierrors.APIStatus); isStatus {
		t.Fatalf("expected a transport error, got an API status: %v", err)
	}
	if d < 300*time.Millisecond || d > 3*time.Second {
		t.Fatalf("aborted after %s, want ~300ms", d)
	}
	t.Logf("aborted request: %v after %s", err, d.Round(time.Millisecond))

	// A client with a shorter timeout gives up first.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); err == nil {
		t.Fatal("expected client timeout")
	}
}

func TestFaultVerbFilterAndDeterminism(t *testing.T) {
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	ctx := context.Background()
	if _, err := cs.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	setFaults(t, c, &cluster.Faults{ErrorRate: 1, ErrorCode: http.StatusInternalServerError, Verbs: []string{"list"}})
	if _, err := cs.CoreV1().ConfigMaps("default").Get(ctx, "x", metav1.GetOptions{}); err != nil {
		t.Fatalf("get must not be affected by a list-only profile: %v", err)
	}
	if _, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); !apierrors.IsInternalError(err) {
		t.Fatalf("list should fail: %v", err)
	}

	// Same seed, same sequential request sequence, same outcomes.
	pattern := func() []int {
		setFaults(t, c, &cluster.Faults{})
		setFaults(t, c, &cluster.Faults{ErrorRate: 0.5, ErrorCode: http.StatusInternalServerError, Seed: 9})
		var out []int
		for i := 0; i < 40; i++ {
			code, _, _ := rawGet(t, c, "/api/v1/namespaces/default/configmaps/x")
			out = append(out, code)
		}
		return out
	}
	a, b := pattern(), pattern()
	fails := 0
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("request %d: %d vs %d with the same seed", i, a[i], b[i])
		}
		if a[i] != http.StatusOK {
			fails++
		}
	}
	if fails == 0 || fails == len(a) {
		t.Fatalf("errorRate 0.5 produced %d/%d failures", fails, len(a))
	}
}
