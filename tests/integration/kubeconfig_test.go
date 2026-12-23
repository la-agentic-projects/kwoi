package integration

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/kubeconfig"
)

// TestMergedKubeconfig builds one kubeconfig for several clusters from the admin API, merges
// it into a file and checks that every context reaches its own cluster.
func TestMergedKubeconfig(t *testing.T) {
	a, _ := newCluster(t, 1)
	b, _ := newCluster(t, 2)
	ac, err := adminclient.New(sim.Server.URL(), sim.Server.CA.CertPEM, sim.Server.AdminToken())
	if err != nil {
		t.Fatal(err)
	}
	prefix := a.Name[:strings.LastIndex(a.Name, "-")+1] // it-<pid>-
	creds, err := ac.AllCredentials(prefix)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config")
	if err := kubeconfig.MergeIntoFile(path, kubeconfig.Build(creds, kubeconfig.Options{ContextPrefix: "kwoi-"})); err != nil {
		t.Fatal(err)
	}
	for name, wantNodes := range map[string]int{a.Name: 1, b.Name: 2} {
		rc, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			&clientcmd.ClientConfigLoadingRules{ExplicitPath: path},
			&clientcmd.ConfigOverrides{CurrentContext: "kwoi-" + name}).ClientConfig()
		if err != nil {
			t.Fatal(err)
		}
		cs, err := kubernetes.NewForConfig(rc)
		if err != nil {
			t.Fatal(err)
		}
		// Nodes are created asynchronously after the cluster; a context that reaches the
		// other cluster never shows the expected count.
		eventually(t, 10*time.Second, name+": node count of its own cluster (context reached the wrong cluster?)", func() (bool, error) {
			nodes, err := cs.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{})
			if err != nil {
				return false, err
			}
			return len(nodes.Items) == wantNodes, fmt.Errorf("%d nodes, want %d", len(nodes.Items), wantNodes)
		})
	}
}
