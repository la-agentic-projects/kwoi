// Package kubara runs kubara (github.com/kubara-io/kubara) against simulated spoke clusters. The
// hub is a real kind cluster bootstrapped by `kubara bootstrap --local` (Argo CD, OpenBao,
// External Secrets, Traefik, kubara's cluster-credential-rotator); the spokes are KWOI clusters
// onboarded with kubara's spoke flow. The test checks what kubara and Argo CD report, never
// KWOI's own view of success: the rotator's ServiceAccount token in the Argo CD cluster secret,
// Application sync state, per-resource health from Argo CD's resource tree, self-heal, token
// rotation and a spoke outage. Run through scripts/kubara-e2e.sh (docs/integrations.md).
//
// Env: KUBARA=1, KWOI_DATA_DIR (data dir of the KWOI container), KUBARA_HUB_KUBECONFIG,
// KUBARA_HUB (hub name), KUBARA_ARGOCD_PASSWORD_FILE (Argo CD user "wizard").
package kubara

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
)

var ctx = context.Background()

var appGVR = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}

const (
	hubNS       = "kubara-system"
	argoNS      = "argocd"
	expiresAnno = "kubara.io/cluster-credential-expires-at"
)

// Kinds whose health comes from a controller that would run inside the spoke (cert-manager,
// External Secrets, Kyverno, Prometheus Operator) or from infrastructure (ingress controller,
// cloud load balancer). Pods in simulated clusters run no processes, so these stay Progressing.
var needsInClusterController = map[string]bool{
	"Certificate": true, "Issuer": true, "ClusterIssuer": true, "ExternalSecret": true,
	"ValidatingPolicy": true, "Prometheus": true, "Alertmanager": true, "Ingress": true,
}

type env struct {
	admin  *adminclient.Client
	hub    kubernetes.Interface
	dyn    dynamic.Interface
	argo   *argoAPI
	spokes map[string]apiserver.Credentials // onboarded spokes by name
	names  []string
}

func setup(t *testing.T) *env {
	t.Helper()
	if os.Getenv("KUBARA") != "1" {
		t.Skip("KUBARA!=1: run scripts/kubara-e2e.sh")
	}
	admin, err := adminclient.FromDataDir(os.Getenv("KWOI_DATA_DIR"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", os.Getenv("KUBARA_HUB_KUBECONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	e := &env{admin: admin, hub: kubernetes.NewForConfigOrDie(cfg), dyn: dynamic.NewForConfigOrDie(cfg), spokes: map[string]apiserver.Credentials{}}

	creds, err := admin.AllCredentials("")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]apiserver.Credentials{}
	for _, c := range creds {
		byName[c.Name] = c
	}
	secrets, err := e.hub.CoreV1().Secrets(hubNS).List(ctx, metav1.ListOptions{FieldSelector: "type=kubara.io/cluster-credentials"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets.Items {
		name := s.Labels["kubara.io/cluster-name"]
		if c, ok := byName[name]; ok {
			e.spokes[name] = c
			e.names = append(e.names, name)
		}
	}
	if len(e.names) == 0 {
		t.Fatal("no onboarded simulated spokes: run scripts/kubara-e2e.sh spokes N")
	}
	sort.Slice(e.names, func(i, j int) bool { return spokeIndex(e.names[i]) < spokeIndex(e.names[j]) })
	e.argo = newArgoAPI(t, e.hub)
	return e
}

func spokeIndex(name string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(name, "spoke-"))
	return n
}

func (e *env) spoke(name string) kubernetes.Interface {
	c := e.spokes[name]
	return kubernetes.NewForConfigOrDie(&rest.Config{Host: c.Server, BearerToken: c.Token, TLSClientConfig: rest.TLSClientConfig{CAData: c.CAData}})
}

// argoAPI talks to the hub's Argo CD API through Traefik's LoadBalancer IP (kubara serves Argo CD
// at https://<ip>.traefik.me/argocd), as user wizard.
type argoAPI struct {
	base, host, token string
	c                 *http.Client
}

func newArgoAPI(t *testing.T, hub kubernetes.Interface) *argoAPI {
	t.Helper()
	svc, err := hub.CoreV1().Services("traefik").Get(ctx, "traefik", metav1.GetOptions{})
	if err != nil || len(svc.Status.LoadBalancer.Ingress) == 0 {
		t.Fatalf("hub traefik LoadBalancer: %v %+v", err, svc.Status)
	}
	ip := svc.Status.LoadBalancer.Ingress[0].IP
	pw, err := os.ReadFile(os.Getenv("KUBARA_ARGOCD_PASSWORD_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	a := &argoAPI{
		base: "https://" + ip + "/argocd/api/v1", host: ip + ".traefik.me",
		c: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // local hub, self-signed
		}},
	}
	body, _ := json.Marshal(map[string]string{"username": "wizard", "password": strings.TrimSpace(string(pw))})
	var sess struct{ Token string }
	if err := a.do(http.MethodPost, "/session", body, &sess); err != nil || sess.Token == "" {
		t.Fatalf("argo cd login: %v", err)
	}
	a.token = sess.Token
	return a
}

func (a *argoAPI) do(method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Host = a.host
	req.Header.Set("Content-Type", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	return json.Unmarshal(b, out)
}

type treeNode struct {
	Kind, Name, Namespace string
	Health                *struct{ Status, Message string }
}

func (a *argoAPI) tree(app string) ([]treeNode, error) {
	var tr struct{ Nodes []treeNode }
	err := a.do(http.MethodGet, "/applications/"+app+"/resource-tree", nil, &tr)
	return tr.Nodes, err
}

func (a *argoAPI) connection(server string) (string, string, error) {
	var l struct {
		Items []struct {
			Server string
			Info   struct {
				ConnectionState struct{ Status, Message string }
			}
		}
	}
	if err := a.do(http.MethodGet, "/clusters", nil, &l); err != nil {
		return "", "", err
	}
	for _, c := range l.Items {
		if c.Server == server {
			return c.Info.ConnectionState.Status, c.Info.ConnectionState.Message, nil
		}
	}
	return "", "", fmt.Errorf("cluster %s not registered in Argo CD", server)
}

func eventually(t *testing.T, timeout time.Duration, what string, cond func() (bool, string)) time.Duration {
	t.Helper()
	start := time.Now()
	last := ""
	for time.Since(start) < timeout {
		ok, msg := cond()
		if ok {
			return time.Since(start).Round(time.Second)
		}
		last = msg
		time.Sleep(5 * time.Second)
	}
	t.Fatalf("%s: not reached after %s: %s", what, timeout, last)
	return 0
}

// spokeApps returns the Applications that target simulated spokes, by spoke.
func (e *env) spokeApps(t *testing.T) map[string][]unstructured.Unstructured {
	t.Helper()
	l, err := e.dyn.Resource(appGVR).Namespace(argoNS).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]unstructured.Unstructured{}
	for _, a := range l.Items {
		dest, _, _ := unstructured.NestedString(a.Object, "spec", "destination", "name")
		if _, ok := e.spokes[dest]; ok {
			out[dest] = append(out[dest], a)
		}
	}
	return out
}

func appState(a unstructured.Unstructured) (sync, health, phase string) {
	sync, _, _ = unstructured.NestedString(a.Object, "status", "sync", "status")
	health, _, _ = unstructured.NestedString(a.Object, "status", "health", "status")
	phase, _, _ = unstructured.NestedString(a.Object, "status", "operationState", "phase")
	return
}

// waitsForInClusterController: the running sync waits for the health of a resource kind from
// needsInClusterController, and the Application is Synced otherwise.
func waitsForInClusterController(a unstructured.Unstructured) bool {
	sync, _, _ := unstructured.NestedString(a.Object, "status", "sync", "status")
	msg, _, _ := unstructured.NestedString(a.Object, "status", "operationState", "message")
	const prefix = "waiting for healthy state of "
	if sync != "Synced" || !strings.HasPrefix(msg, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(msg, prefix), "/") // group/Kind/name or Kind/name
	return len(parts) >= 2 && needsInClusterController[parts[len(parts)-2]]
}

func hasComparisonError(a unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(a.Object, "status", "conditions")
	for _, c := range conds {
		if m, ok := c.(map[string]any); ok && m["type"] == "ComparisonError" {
			return true
		}
	}
	return false
}

// refresh asks Argo CD to compare the Application with the live cluster (what the UI's Refresh
// button does), unless a refresh is already pending.
func (e *env) refresh(t *testing.T, a unstructured.Unstructured) {
	t.Helper()
	if _, pending := a.GetAnnotations()["argocd.argoproj.io/refresh"]; pending {
		return
	}
	patch := []byte(`{"metadata":{"annotations":{"argocd.argoproj.io/refresh":"normal"}}}`)
	if _, err := e.dyn.Resource(appGVR).Namespace(argoNS).Patch(ctx, a.GetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

func argoSecretToken(t *testing.T, hub kubernetes.Interface, spoke string) (string, string, *corev1.Secret) {
	t.Helper()
	s, err := hub.CoreV1().Secrets(argoNS).Get(ctx, spoke+"-cluster-secret", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("argo cd cluster secret for %s: %v", spoke, err)
	}
	var cfg struct {
		BearerToken string `json:"bearerToken"`
	}
	if err := json.Unmarshal(s.Data["config"], &cfg); err != nil {
		t.Fatal(err)
	}
	return string(s.Data["server"]), cfg.BearerToken, s
}

func TestKubara(t *testing.T) {
	e := setup(t)
	t.Logf("%d simulated spokes onboarded", len(e.names))

	t.Run("rotator-credentials", func(t *testing.T) {
		// kubara's rotator replaces the onboarding kubeconfig with a TokenRequest token of the
		// kubara-agent ServiceAccount it created in the spoke.
		for _, name := range e.names {
			hs, err := e.hub.CoreV1().Secrets(hubNS).Get(ctx, name+"-cluster-secret", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if st := hs.Annotations["kubara.io/rotation-status"]; st != "ready" {
				t.Fatalf("%s rotation-status %q (%s)", name, st, hs.Annotations["kubara.io/rotation-error"])
			}
			server, token, _ := argoSecretToken(t, e.hub, name)
			if server != e.spokes[name].Server {
				t.Fatalf("%s: Argo CD server %s, want %s", name, server, e.spokes[name].Server)
			}
			if token == "" || token == e.spokes[name].Token {
				t.Fatalf("%s: Argo CD uses the onboarding credential, not a minted ServiceAccount token", name)
			}
			sim := e.spoke(name)
			if _, err := sim.CoreV1().ServiceAccounts(hubNS).Get(ctx, "kubara-agent", metav1.GetOptions{}); err != nil {
				t.Fatalf("%s: kubara-agent ServiceAccount: %v", name, err)
			}
			crb, err := sim.RbacV1().ClusterRoleBindings().Get(ctx, "kubara-agent", metav1.GetOptions{})
			if err != nil || len(crb.Subjects) != 1 || crb.Subjects[0].Name != "kubara-agent" {
				t.Fatalf("%s: kubara-agent ClusterRoleBinding: %v %+v", name, err, crb)
			}
			tc := kubernetes.NewForConfigOrDie(&rest.Config{Host: server, BearerToken: token, TLSClientConfig: rest.TLSClientConfig{CAData: e.spokes[name].CAData}})
			if _, err := tc.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
				t.Fatalf("%s: minted token rejected: %v", name, err)
			}
		}
	})

	t.Run("platform-apps-synced", func(t *testing.T) {
		// A sync whose earlier wave contains a resource that only an in-cluster controller makes
		// Healthy (cert-manager's ClusterIssuer) waits for it: Argo CD keeps the operation Running
		// ("waiting for healthy state of ..."). Such operations are counted separately.
		timeout := 15*time.Minute + time.Duration(len(e.names))*10*time.Second
		total := 0
		var blocked []string
		took := eventually(t, timeout, "all spoke Applications Synced with a finished sync", func() (bool, string) {
			byspoke := e.spokeApps(t)
			total, blocked = 0, nil
			var bad []string
			for _, name := range e.names {
				if len(byspoke[name]) == 0 {
					bad = append(bad, name+": no Applications")
				}
				for _, a := range byspoke[name] {
					total++
					sync, _, phase := appState(a)
					if phase == "Running" && waitsForInClusterController(a) {
						blocked = append(blocked, a.GetName())
					} else if sync != "Synced" || (phase != "Succeeded" && phase != "") {
						bad = append(bad, fmt.Sprintf("%s=%s/%s", a.GetName(), sync, phase))
					}
				}
			}
			return len(bad) == 0, fmt.Sprintf("%d not ready, e.g. %v", len(bad), bad[:min(len(bad), 5)])
		})
		t.Logf("%d Applications on %d spokes Synced (%s after the check started); %d sync operations wait for a resource an in-cluster controller would make Healthy: %v",
			total, len(e.names), took, len(blocked), blocked)
	})

	t.Run("resource-health", func(t *testing.T) {
		// Built-in workloads must be Healthy in Argo CD's view. Progressing is accepted only for
		// kinds reconciled by a controller inside the spoke and for LoadBalancer Services.
		byspoke := e.spokeApps(t)
		healthy, waiting := map[string]int{}, map[string]int{}
		var uncached []string
		check := e.names[:min(len(e.names), 10)]
		for _, name := range check {
			sim := e.spoke(name)
			for _, a := range byspoke[name] {
				// Argo CD 3 keeps the tree only in redis and writes it only when it changes. After
				// redis lost its cache (OOMKilled at kubara's 128Mi with 25 spokes) the API answers
				// "cache: key is missing" for apps whose resources never change (kyverno-policies:
				// only policies); changing one resource brings the tree back (checked by hand).
				// Such apps are counted as unchecked, not as passed.
				nodes, err := e.argo.tree(a.GetName())
				if err != nil && strings.Contains(err.Error(), "cache: key is missing") {
					uncached = append(uncached, a.GetName())
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range nodes {
					if n.Health == nil {
						continue
					}
					if n.Health.Status == "Healthy" {
						healthy[n.Kind]++
						continue
					}
					allowed := needsInClusterController[n.Kind] && n.Health.Status == "Progressing"
					if n.Kind == "Service" && n.Health.Status == "Progressing" {
						svc, err := sim.CoreV1().Services(n.Namespace).Get(ctx, n.Name, metav1.GetOptions{})
						allowed = err == nil && svc.Spec.Type == corev1.ServiceTypeLoadBalancer
					}
					if !allowed {
						t.Errorf("%s: %s %s/%s is %s: %s", a.GetName(), n.Kind, n.Namespace, n.Name, n.Health.Status, n.Health.Message)
					}
					waiting[n.Kind]++
				}
			}
		}
		t.Logf("checked %d spokes: Healthy by kind %v", len(check), healthy)
		t.Logf("Progressing (needs an in-cluster controller or a load balancer): %v", waiting)
		if len(uncached) > 0 {
			t.Logf("not checked, Argo CD has no cached resource tree: %v", uncached)
		}
		if len(healthy) == 0 {
			t.Fatal("no resource tree could be checked")
		}
	})

	t.Run("self-heal", func(t *testing.T) {
		name := e.names[0]
		sim := e.spoke(name)
		const ns, dep = "oauth2-proxy", "oauth2-proxy"
		old, err := sim.AppsV1().Deployments(ns).Get(ctx, dep, metav1.GetOptions{})
		if err != nil {
			t.Skipf("%s: no %s/%s deployment (service disabled?): %v", name, ns, dep, err)
		}
		if err := sim.AppsV1().Deployments(ns).Delete(ctx, dep, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		took := eventually(t, 5*time.Minute, "Argo CD recreates the deleted deployment", func() (bool, string) {
			d, err := sim.AppsV1().Deployments(ns).Get(ctx, dep, metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			return d.UID != old.UID && d.Status.AvailableReplicas == *d.Spec.Replicas, fmt.Sprintf("%+v", d.Status)
		})
		t.Logf("%s: deployment recreated and available after %s", name, took)
	})

	t.Run("token-rotation", func(t *testing.T) {
		// Pull the expiry forward so the next rotator run mints a new token, and run the rotator
		// CronJob now instead of waiting for its schedule.
		name := e.names[0]
		_, before, _ := argoSecretToken(t, e.hub, name)
		patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:"%d"}}}`, expiresAnno, time.Now().Add(time.Minute).Unix())
		if _, err := e.hub.CoreV1().Secrets(hubNS).Patch(ctx, name+"-cluster-secret", types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		job := runRotator(t, e.hub)
		_, after, s := argoSecretToken(t, e.hub, name)
		if after == before {
			t.Fatalf("token not rotated by job %s", job)
		}
		exp, _ := strconv.ParseInt(s.Annotations[expiresAnno], 10, 64)
		iss, _ := strconv.ParseInt(s.Annotations["kubara.io/cluster-credential-issued-at"], 10, 64)
		if exp-iss < 3600 {
			t.Fatalf("new token lifetime %ds", exp-iss)
		}
		tc := kubernetes.NewForConfigOrDie(&rest.Config{Host: e.spokes[name].Server, BearerToken: after, TLSClientConfig: rest.TLSClientConfig{CAData: e.spokes[name].CAData}})
		if _, err := tc.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
			t.Fatalf("rotated token rejected: %v", err)
		}
		took := eventually(t, 5*time.Minute, "Argo CD connected with the rotated token", func() (bool, string) {
			st, msg, err := e.argo.connection(e.spokes[name].Server)
			return err == nil && st == "Successful", fmt.Sprint(st, msg, err)
		})
		t.Logf("%s: rotated (lifetime %ds), Argo CD connection Successful after %s", name, exp-iss, took)
	})

	t.Run("spoke-outage", func(t *testing.T) {
		// Argo CD serves a synced cluster from its cache and keeps the cluster's connection state
		// "Successful" while watches fail; the outage shows up when Applications are compared
		// against the live cluster (refresh): ComparisonError / sync status Unknown.
		name := e.names[len(e.names)-1]
		clean := func(since time.Time) (bool, string) {
			var bad []string
			for _, a := range e.spokeApps(t)[name] {
				at, _, _ := unstructured.NestedString(a.Object, "status", "reconciledAt")
				rec, _ := time.Parse(time.RFC3339, at)
				if sync, _, _ := appState(a); sync != "Synced" || hasComparisonError(a) || rec.Before(since) {
					bad = append(bad, fmt.Sprintf("%s=%s@%s", a.GetName(), sync, at))
					e.refresh(t, a)
				}
			}
			return len(bad) == 0, fmt.Sprint(bad)
		}
		before := time.Now().Truncate(time.Second)
		eventually(t, 5*time.Minute, "spoke Applications Synced without errors before the outage", func() (bool, string) { return clean(before) })
		f, tr := false, true
		if _, err := e.admin.UpdateCluster(name, apiserver.ClusterSpec{Available: &f}); err != nil {
			t.Fatal(err)
		}
		restored := false
		defer func() {
			if !restored {
				_, _ = e.admin.UpdateCluster(name, apiserver.ClusterSpec{Available: &tr})
			}
		}()
		down := eventually(t, 10*time.Minute, "an Application of the spoke reports the outage", func() (bool, string) {
			var states []string
			for _, a := range e.spokeApps(t)[name] {
				sync, _, _ := appState(a)
				if sync == "Unknown" || hasComparisonError(a) {
					return true, ""
				}
				states = append(states, a.GetName()+"="+sync)
				e.refresh(t, a)
			}
			return false, fmt.Sprint(states)
		})
		if _, err := e.admin.UpdateCluster(name, apiserver.ClusterSpec{Available: &tr}); err != nil {
			t.Fatal(err)
		}
		restored = true
		back := time.Now().Truncate(time.Second)
		up := eventually(t, 10*time.Minute, "all Applications of the spoke reconciled and Synced again", func() (bool, string) { return clean(back) })
		t.Logf("%s: outage reported after %s, all Applications Synced again after %s", name, down, up)
	})

	t.Run("hub-footprint", func(t *testing.T) {
		raw, err := e.hub.CoreV1().RESTClient().Get().AbsPath("/apis/metrics.k8s.io/v1beta1/namespaces/argocd/pods").DoRaw(ctx)
		if err != nil {
			t.Skipf("metrics API: %v", err)
		}
		var pm struct {
			Items []struct {
				Metadata   struct{ Name string }
				Containers []struct{ Usage map[string]string }
			}
		}
		if err := json.Unmarshal(raw, &pm); err != nil {
			t.Fatal(err)
		}
		for _, p := range pm.Items {
			for _, c := range p.Containers {
				t.Logf("hub %s: cpu %s, memory %s", p.Metadata.Name, c.Usage["cpu"], c.Usage["memory"])
			}
		}
		// Restarts of the management plane belong to the result (an OOMKilled redis loses
		// Argo CD's cache, an OOMKilled controller delays every sync).
		pods, err := e.hub.CoreV1().Pods("argocd").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pods.Items {
			for _, c := range p.Status.ContainerStatuses {
				if c.RestartCount == 0 {
					continue
				}
				reason := ""
				if c.LastTerminationState.Terminated != nil {
					reason = c.LastTerminationState.Terminated.Reason
				}
				t.Logf("hub %s: %d restarts, last %s", p.Name, c.RestartCount, reason)
			}
		}
	})
}

// runRotator starts a Job from kubara's cluster-credential-rotator CronJob and waits for it.
func runRotator(t *testing.T, hub kubernetes.Interface) string {
	t.Helper()
	cj, err := hub.BatchV1().CronJobs(hubNS).Get(ctx, "cluster-credential-rotator", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "rotator-e2e-", Namespace: hubNS},
		Spec:       cj.Spec.JobTemplate.Spec,
	}
	created, err := hub.BatchV1().Jobs(hubNS).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bg := metav1.DeletePropagationBackground
	t.Cleanup(func() {
		_ = hub.BatchV1().Jobs(hubNS).Delete(ctx, created.Name, metav1.DeleteOptions{PropagationPolicy: &bg})
	})
	eventually(t, 5*time.Minute, "rotator job "+created.Name+" succeeded", func() (bool, string) {
		j, err := hub.BatchV1().Jobs(hubNS).Get(ctx, created.Name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		if j.Status.Failed > 0 {
			t.Fatalf("rotator job %s failed: %+v", created.Name, j.Status)
		}
		return j.Status.Succeeded > 0, fmt.Sprintf("%+v", j.Status)
	})
	return created.Name
}
