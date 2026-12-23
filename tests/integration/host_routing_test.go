package integration

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/cluster"
)

// hostConfig is a client config for the hostname-routed endpoint of a cluster.
func hostConfig(t *testing.T, c *cluster.Cluster) *rest.Config {
	t.Helper()
	cr, err := sim.Server.Credentials(c).ForRouting(apiserver.RoutingHost)
	if err != nil {
		t.Fatal(err)
	}
	return &rest.Config{Host: cr.Server, BearerToken: cr.Token, TLSClientConfig: rest.TLSClientConfig{CAData: cr.CAData}}
}

func TestHostRouting(t *testing.T) {
	a, rcA := newCluster(t, 1)
	b, _ := newCluster(t, 1)
	hostA := hostConfig(t, a)
	port := sim.Server.Addr().String()[strings.LastIndex(sim.Server.Addr().String(), ":"):]
	if want := "https://" + a.Name + ".kwoi.localhost" + port; hostA.Host != want {
		t.Fatalf("host URL %s, want %s", hostA.Host, want)
	}

	t.Run("client-go", func(t *testing.T) {
		csHost, err := kubernetes.NewForConfig(hostA)
		if err != nil {
			t.Fatal(err)
		}
		csPath, _ := clients(t, rcA)
		// Discovery, OpenAPI v3 (serverRelativeURL without prefix) and CRUD through the host.
		if _, err := csHost.Discovery().ServerVersion(); err != nil {
			t.Fatal(err)
		}
		paths, err := csHost.Discovery().OpenAPIV3().Paths()
		if err != nil || paths["api/v1"] == nil {
			t.Fatalf("openapi v3: %v %d paths", err, len(paths))
		}
		if _, err := paths["api/v1"].Schema("application/json"); err != nil {
			t.Fatalf("openapi v3 schema through the host: %v", err)
		}
		w, err := csPath.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=via-host"})
		if err != nil {
			t.Fatal(err)
		}
		defer w.Stop()
		if _, err := csHost.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "via-host"}, Data: map[string]string{"k": "v"}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		// The same cluster: visible through the path endpoint and its watch.
		select {
		case ev := <-w.ResultChan():
			if ev.Type != watch.Added {
				t.Fatalf("event %v", ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no watch event on the path endpoint")
		}
		cm, err := csPath.CoreV1().ConfigMaps("default").Get(ctx, "via-host", metav1.GetOptions{})
		if err != nil || cm.Data["k"] != "v" {
			t.Fatalf("%v %+v", err, cm)
		}
		// A watch through the host endpoint.
		hw, err := csHost.CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=via-path", AllowWatchBookmarks: true})
		if err != nil {
			t.Fatal(err)
		}
		defer hw.Stop()
		if _, err := csPath.CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "via-path"}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		select {
		case ev := <-hw.ResultChan():
			if ev.Type != watch.Added {
				t.Fatalf("event %v", ev.Type)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no watch event on the host endpoint")
		}
	})

	t.Run("kubectl", func(t *testing.T) {
		out, err := kubectlRouting(t, a, apiserver.RoutingHost, "get", "configmap", "via-host", "-o", "jsonpath={.data.k}")
		if err != nil || out != "v" {
			t.Fatalf("%v: %s", err, out)
		}
		out, err = kubectlRouting(t, a, apiserver.RoutingHost, "config", "view", "-o", "jsonpath={.clusters[0].cluster.server}")
		if err != nil || !strings.HasPrefix(out, "https://"+a.Name+".kwoi.localhost:") {
			t.Fatalf("%v: %s", err, out)
		}
		if out, err := kubectlRouting(t, a, apiserver.RoutingHost, "api-resources", "--api-group=apps", "-o", "name"); err != nil || !strings.Contains(out, "deployments.apps") {
			t.Fatalf("%v: %s", err, out)
		}
	})

	t.Run("isolation", func(t *testing.T) {
		// Cluster A's token on cluster B's hostname is rejected.
		hb := hostConfig(t, b)
		hb.BearerToken = a.Token()
		cs, _ := kubernetes.NewForConfig(hb)
		if _, err := cs.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); !apierrors.IsUnauthorized(err) {
			t.Fatalf("A's token on B's host: %v", err)
		}
		// Cluster B does not see A's object.
		csB, _ := kubernetes.NewForConfig(hostConfig(t, b))
		if _, err := csB.CoreV1().ConfigMaps("default").Get(ctx, "via-host", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("B sees A's configmap: %v", err)
		}
		// Unknown cluster hostname: 404.
		unknown := *hostA
		unknown.Host = strings.Replace(hostA.Host, a.Name, "does-not-exist", 1)
		cu, _ := kubernetes.NewForConfig(&unknown)
		if _, err := cu.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("unknown cluster host: %v", err)
		}
		// A path prefix on a cluster host stays in that cluster: /clusters/<B>/... on A's host.
		code, _ := tlsGet(t, hostA, "/clusters/"+b.Name+"/api/v1/namespaces/default/configmaps", b.Token())
		if code != http.StatusUnauthorized && code != http.StatusNotFound {
			t.Fatalf("B's path on A's host with B's token: %d", code)
		}
		code, _ = tlsGet(t, hostA, "/clusters/"+b.Name+"/api/v1/namespaces/default/configmaps", a.Token())
		if code != http.StatusNotFound {
			t.Fatalf("B's path on A's host with A's token: %d", code)
		}
		// The admin API is not served through a cluster hostname.
		code, body := tlsGet(t, hostA, "/kwoi/v1/clusters", sim.Server.AdminToken())
		if code == http.StatusOK {
			t.Fatalf("admin API reachable through a cluster host: %s", body)
		}
	})

	t.Run("admin-api-and-kubeconfig", func(t *testing.T) {
		ac, err := adminclient.New(sim.Server.URL(), sim.Server.CA.CertPEM, sim.Server.AdminToken())
		if err != nil {
			t.Fatal(err)
		}
		cr, err := ac.Credentials(a.Name)
		if err != nil || cr.HostServer != hostA.Host || !strings.Contains(cr.Server, "/clusters/"+a.Name) {
			t.Fatalf("%v %+v", err, cr)
		}
		info, err := ac.GetCluster(a.Name)
		if err != nil || info.HostServer != hostA.Host {
			t.Fatalf("%v %+v", err, info)
		}
		code, body := tlsGet(t, &rest.Config{Host: sim.Server.URL(), TLSClientConfig: rest.TLSClientConfig{CAData: sim.Server.CA.CertPEM}},
			"/kwoi/v1/clusters/"+a.Name+"/kubeconfig?routing=host", sim.Server.AdminToken())
		if code != http.StatusOK {
			t.Fatalf("kubeconfig: %d %s", code, body)
		}
		kc, err := clientcmd.Load([]byte(body))
		if err != nil || kc.Clusters[a.Name].Server != hostA.Host {
			t.Fatalf("%v %s", err, body)
		}
		code, _ = tlsGet(t, &rest.Config{Host: sim.Server.URL(), TLSClientConfig: rest.TLSClientConfig{CAData: sim.Server.CA.CertPEM}},
			"/kwoi/v1/clusters/"+a.Name+"/kubeconfig?routing=bogus", sim.Server.AdminToken())
		if code != http.StatusBadRequest {
			t.Fatalf("bad routing: %d", code)
		}
	})
}

// tlsGet sends a GET to path on the config's host with a bearer token, verifying TLS against
// the config's CA (so the wildcard certificate is checked).
func tlsGet(t *testing.T, rc *rest.Config, path, token string) (int, string) {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(rc.TLSClientConfig.CAData)
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	defer hc.CloseIdleConnections()
	req, _ := http.NewRequest(http.MethodGet, rc.Host+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}
