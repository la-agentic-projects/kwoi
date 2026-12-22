package kubeconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"kwoi.dev/kwoi/internal/apiserver"
)

func creds(n int) []apiserver.Credentials {
	out := make([]apiserver.Credentials, n)
	for i := range out {
		name := fmt.Sprintf("cluster-%05d", i)
		out[i] = apiserver.Credentials{Name: name, Server: "https://kwoi.example:6443/clusters/" + name,
			CAData: []byte("ca"), Token: "token-" + name}
	}
	return out
}

func TestBuild(t *testing.T) {
	cfg := Build(creds(2), Options{})
	if len(cfg.Contexts) != 2 || cfg.CurrentContext != "cluster-00000" {
		t.Fatalf("contexts %d, current %q", len(cfg.Contexts), cfg.CurrentContext)
	}
	ctx := cfg.Contexts["cluster-00001"]
	if ctx.Cluster != "cluster-00001" || ctx.AuthInfo != "cluster-00001" || ctx.Namespace != "default" {
		t.Fatalf("context %+v", ctx)
	}
	if got := cfg.Clusters["cluster-00001"].Server; got != "https://kwoi.example:6443/clusters/cluster-00001" {
		t.Fatalf("server %q", got)
	}
	if got := cfg.AuthInfos["cluster-00001"].Token; got != "token-cluster-00001" {
		t.Fatalf("token %q", got)
	}

	cfg = Build(creds(1), Options{ServerURL: "https://127.0.0.1:16444/", ContextPrefix: "kwoi-"})
	c, ok := cfg.Clusters["kwoi-cluster-00000"]
	if !ok || c.Server != "https://127.0.0.1:16444/clusters/cluster-00000" {
		t.Fatalf("prefixed cluster %+v", cfg.Clusters)
	}
	if cfg.Contexts["kwoi-cluster-00000"].AuthInfo != "kwoi-cluster-00000" || cfg.CurrentContext != "kwoi-cluster-00000" {
		t.Fatalf("prefixed context %+v current %q", cfg.Contexts, cfg.CurrentContext)
	}
}

func userConfig() *clientcmdapi.Config {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["prod"] = &clientcmdapi.Cluster{Server: "https://prod:6443"}
	cfg.AuthInfos["prod"] = &clientcmdapi.AuthInfo{Token: "prod-token"}
	cfg.Contexts["prod"] = &clientcmdapi.Context{Cluster: "prod", AuthInfo: "prod"}
	cfg.Clusters["cluster-00000"] = &clientcmdapi.Cluster{Server: "https://stale"}
	cfg.CurrentContext = "prod"
	return cfg
}

func TestMerge(t *testing.T) {
	dst := userConfig()
	Merge(dst, Build(creds(2), Options{}))
	if dst.CurrentContext != "prod" {
		t.Fatalf("current context changed to %q", dst.CurrentContext)
	}
	if dst.Clusters["prod"].Server != "https://prod:6443" || dst.AuthInfos["prod"].Token != "prod-token" {
		t.Fatal("existing entries changed")
	}
	if got := dst.Clusters["cluster-00000"].Server; got != "https://kwoi.example:6443/clusters/cluster-00000" {
		t.Fatalf("same-name entry not replaced: %q", got)
	}
	if len(dst.Contexts) != 3 {
		t.Fatalf("contexts %d, want 3", len(dst.Contexts))
	}

	empty := clientcmdapi.NewConfig()
	Merge(empty, Build(creds(1), Options{}))
	if empty.CurrentContext != "cluster-00000" {
		t.Fatalf("empty current context not set: %q", empty.CurrentContext)
	}
}

func TestMergeIntoFile(t *testing.T) {
	dir := t.TempDir()

	// Missing file and directory are created with 0600.
	path := filepath.Join(dir, "new", "config")
	if err := MergeIntoFile(path, Build(creds(1), Options{})); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat %v, err %v", st, err)
	}

	// Existing entries and current context survive.
	path = filepath.Join(dir, "config")
	if err := clientcmd.WriteToFile(*userConfig(), path); err != nil {
		t.Fatal(err)
	}
	if err := MergeIntoFile(path, Build(creds(3), Options{})); err != nil {
		t.Fatal(err)
	}
	got, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentContext != "prod" || got.Clusters["prod"] == nil || len(got.Contexts) != 4 {
		t.Fatalf("current %q, contexts %d", got.CurrentContext, len(got.Contexts))
	}
	if got.Clusters["cluster-00000"].Server == "https://stale" {
		t.Fatal("stale entry not replaced")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".kwoi-kubeconfig-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	// A symlink stays a symlink; its target is updated.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	extra := Build(creds(1), Options{ContextPrefix: "via-link-"})
	if err := MergeIntoFile(link, extra); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink replaced: %v %v", st, err)
	}
	if got, err = clientcmd.LoadFromFile(path); err != nil || got.Contexts["via-link-cluster-00000"] == nil {
		t.Fatalf("target not updated: %v", err)
	}
}

// One read and one write: merging thousands of clusters must not degrade quadratically like
// clientcmd.ModifyConfig (one file rewrite per entry).
func TestMergeIntoFileManyClusters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	start := time.Now()
	if err := MergeIntoFile(path, Build(creds(5000), Options{})); err != nil {
		t.Fatal(err)
	}
	got, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Contexts) != 5000 {
		t.Fatalf("contexts %d", len(got.Contexts))
	}
	t.Logf("merged 5000 clusters in %v", time.Since(start))
}

func TestDefaultFile(t *testing.T) {
	sep := string(filepath.ListSeparator)
	t.Setenv("KUBECONFIG", sep+"/tmp/a"+sep+"/tmp/b")
	if got := DefaultFile(); got != "/tmp/a" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("KUBECONFIG", "")
	if got := DefaultFile(); got != clientcmd.RecommendedHomeFile {
		t.Fatalf("got %q", got)
	}
}
