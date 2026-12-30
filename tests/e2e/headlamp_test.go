package e2e

// Headlamp (github.com/kubernetes-sigs/headlamp) with simulated clusters (docs/integrations.md).
// The Headlamp backend runs unmodified in the management cluster with one kubeconfig that holds a
// context per simulated cluster. Headlamp's views run in the browser; the test checks what the
// backend does: the cluster list from the kubeconfig, the per-cluster API proxy (isolation) and
// the Helm release list (computed in the backend from the release Secrets). The test reaches
// Headlamp through the management cluster's service proxy.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"kwoi.dev/kwoi/internal/apiserver"
)

const headlampNS = "headlamp-e2e"

func headlampImage() string {
	if v := os.Getenv("HEADLAMP_IMAGE"); v != "" {
		return v
	}
	return "ghcr.io/headlamp-k8s/headlamp:v0.47.0"
}

// deployHeadlamp writes one kubeconfig for all clusters (shared CA file, so 1,000 contexts fit
// into a Secret) and runs the Headlamp backend with it.
func deployHeadlamp(t *testing.T, creds []apiserver.Credentials) {
	t.Helper()
	cfg := clientcmdapi.NewConfig()
	for _, cr := range creds {
		cfg.Clusters[cr.Name] = &clientcmdapi.Cluster{Server: cr.Server, CertificateAuthority: "/config/ca.crt"}
		cfg.AuthInfos[cr.Name] = &clientcmdapi.AuthInfo{Token: cr.Token}
		cfg.Contexts[cr.Name] = &clientcmdapi.Context{Cluster: cr.Name, AuthInfo: cr.Name}
	}
	cfg.CurrentContext = creds[0].Name
	kc, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = mgmt.CoreV1().Namespaces().Delete(ctx, headlampNS, metav1.DeleteOptions{})
	eventually(t, 3*time.Minute, "old headlamp namespace gone", func() (bool, string) {
		_, err := mgmt.CoreV1().Namespaces().Get(ctx, headlampNS, metav1.GetOptions{})
		return err != nil, fmt.Sprint(err)
	})
	if _, err := mgmt.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: headlampNS}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgmt.CoreV1().Secrets(headlampNS).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kubeconfig"},
		Data: map[string][]byte{"kubeconfig": kc, "ca.crt": creds[0].CAData}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	lbl := map[string]string{"app": "headlamp"}
	one := int32(1)
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "headlamp"},
		Spec: appsv1.DeploymentSpec{Replicas: &one, Selector: &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lbl}, Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "headlamp", Image: headlampImage(),
					Args:         []string{"-kubeconfig", "/config/kubeconfig", "-enable-helm", "-port", "4466"},
					Env:          []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}},
					Ports:        []corev1.ContainerPort{{ContainerPort: 4466}},
					VolumeMounts: []corev1.VolumeMount{{Name: "config", MountPath: "/config", ReadOnly: true}}}},
				Volumes: []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "kubeconfig"}}}},
			}}}}
	if _, err := mgmt.AppsV1().Deployments(headlampNS).Create(ctx, d, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgmt.CoreV1().Services(headlampNS).Create(ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "headlamp"},
		Spec: corev1.ServiceSpec{Selector: lbl, Ports: []corev1.ServicePort{{Port: 4466, TargetPort: intstr.FromInt32(4466)}}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Minute, "headlamp available", func() (bool, string) {
		d, err := mgmt.AppsV1().Deployments(headlampNS).Get(ctx, "headlamp", metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return d.Status.AvailableReplicas == 1, fmt.Sprint(d.Status)
	})
}

// headlampGet calls the Headlamp backend through the service proxy.
func headlampGet(path string, out any) error {
	b, err := mgmt.CoreV1().Services(headlampNS).ProxyGet("http", "headlamp", "4466", path, nil).DoRaw(ctx)
	if err != nil {
		return fmt.Errorf("%s: %v %s", path, err, b)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

type headlampConfig struct {
	Clusters []struct{ Name, Server string }
}

func TestHeadlamp(t *testing.T) {
	setup(t)
	n := 3
	if v, err := strconv.Atoi(os.Getenv("KWOI_HEADLAMP_CLUSTERS")); err == nil && v > 3 {
		n = v
	}
	const prefix = "hlp-e2e-"
	_, _ = admin.DeleteClusters(false, prefix)
	t.Cleanup(func() {
		_ = mgmt.CoreV1().Namespaces().Delete(ctx, headlampNS, metav1.DeleteOptions{})
		_, _ = admin.DeleteClusters(false, prefix)
	})
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: "hlp-e2e", Count: n, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		t.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix)
	if err != nil || len(creds) != n {
		t.Fatalf("credentials: %v %d", err, len(creds))
	}
	a, b := creds[0], creds[1]
	for i, cr := range creds[:2] {
		if _, err := simClientFor(cr).CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "who"}, Data: map[string]string{"cluster": cr.Name, "i": strconv.Itoa(i)}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	deployHeadlamp(t, creds)
	t.Logf("headlamp available %.0fs after deployment with %d contexts", time.Since(start).Seconds(), n)

	t.Run("cluster-list-from-kubeconfig", func(t *testing.T) {
		var c headlampConfig
		eventually(t, time.Minute, fmt.Sprintf("/config lists %d clusters", n), func() (bool, string) {
			err := headlampGet("/config", &c)
			return err == nil && len(c.Clusters) == n, fmt.Sprint(len(c.Clusters), err)
		})
	})

	t.Run("proxy-keeps-clusters-apart", func(t *testing.T) {
		for _, cr := range []apiserver.Credentials{a, b} {
			var cm corev1.ConfigMap
			if err := headlampGet("/clusters/"+cr.Name+"/api/v1/namespaces/default/configmaps/who", &cm); err != nil {
				t.Fatal(err)
			}
			if cm.Data["cluster"] != cr.Name {
				t.Fatalf("cluster %s answered with %v", cr.Name, cm.Data)
			}
		}
		var nodes corev1.NodeList
		if err := headlampGet("/clusters/"+creds[n-1].Name+"/api/v1/nodes", &nodes); err != nil || len(nodes.Items) != 3 {
			t.Fatalf("nodes of the last cluster: %d %v", len(nodes.Items), err)
		}
	})

	t.Run("proxy-reaches-every-cluster", func(t *testing.T) {
		start := time.Now()
		for _, cr := range creds {
			var ns corev1.Namespace
			if err := headlampGet("/clusters/"+cr.Name+"/api/v1/namespaces/kube-system", &ns); err != nil || ns.Name != "kube-system" {
				t.Fatalf("%s through headlamp: %v", cr.Name, err)
			}
		}
		t.Logf("one request through headlamp to each of %d clusters in %.1fs", n, time.Since(start).Seconds())
	})

	t.Run("helm-release-list", func(t *testing.T) {
		helm, err := exec.LookPath("helm")
		if err != nil {
			t.Skip("helm not on PATH")
		}
		kc := filepath.Join(t.TempDir(), "kubeconfig")
		if err := os.WriteFile(kc, kubeconfigFor(apiserver.Credentials{Name: a.Name, Server: admin.Server + "/clusters/" + a.Name,
			Token: a.Token, CAData: a.CAData}), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(helm, "--kubeconfig", kc, "install", "podinfo", "podinfo", "--repo", "https://stefanprodan.github.io/podinfo",
			"--version", "7.1.0", "-n", "podinfo", "--create-namespace", "--wait", "--timeout", "2m").CombinedOutput()
		if err != nil {
			t.Fatalf("helm install: %v\n%s", err, out)
		}
		eventually(t, time.Minute, "headlamp lists the podinfo release of "+a.Name, func() (bool, string) {
			var l struct {
				Releases []struct {
					Name, Namespace string
					Info            struct{ Status string }
					Chart           struct{ Metadata struct{ Version string } }
				}
			}
			if err := headlampGet("/clusters/"+a.Name+"/helm/releases/list", &l); err != nil {
				return false, err.Error()
			}
			for _, r := range l.Releases {
				if r.Name == "podinfo" && r.Info.Status == "deployed" && r.Chart.Metadata.Version == "7.1.0" {
					return true, ""
				}
			}
			return false, fmt.Sprintf("%+v", l)
		})
		var l struct{ Releases []any }
		if err := headlampGet("/clusters/"+b.Name+"/helm/releases/list", &l); err != nil || len(l.Releases) != 0 {
			t.Fatalf("release of %s listed for %s: %v %v", a.Name, b.Name, l.Releases, err)
		}
	})

	for k, u := range containerUsage(t) {
		if strings.HasPrefix(k, headlampNS+"/") {
			t.Logf("  %s %.0f MiB %.2f cores", k, u.WorkingSetMiB, u.CPUCores)
		}
	}
}
