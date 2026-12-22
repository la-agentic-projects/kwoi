// Package kubeconfig builds one kubeconfig for many simulated clusters and merges it into an
// existing kubeconfig file.
package kubeconfig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Options control the generated entries.
type Options struct {
	// ServerURL replaces the server's external URL; "/clusters/<name>" is appended.
	ServerURL string
	// ContextPrefix is prepended to the cluster, user and context names.
	ContextPrefix string
}

// Build returns a kubeconfig with one cluster, user and context per credential, named like
// the cluster (plus ContextPrefix). The current context is the first cluster.
func Build(creds []apiserver.Credentials, o Options) *clientcmdapi.Config {
	cfg := clientcmdapi.NewConfig()
	for _, cr := range creds {
		name := o.ContextPrefix + cr.Name
		server := cr.Server
		if o.ServerURL != "" {
			server = strings.TrimSuffix(o.ServerURL, "/") + "/clusters/" + cr.Name
		}
		cfg.Clusters[name] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: cr.CAData}
		cfg.AuthInfos[name] = &clientcmdapi.AuthInfo{Token: cr.Token}
		cfg.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name, Namespace: "default"}
		if cfg.CurrentContext == "" {
			cfg.CurrentContext = name
		}
	}
	return cfg
}

// Merge copies all clusters, users and contexts of src into dst and replaces entries with the
// same name. dst keeps its current context; only an empty one is taken from src.
func Merge(dst, src *clientcmdapi.Config) {
	for k, v := range src.Clusters {
		dst.Clusters[k] = v
	}
	for k, v := range src.AuthInfos {
		dst.AuthInfos[k] = v
	}
	for k, v := range src.Contexts {
		dst.Contexts[k] = v
	}
	if dst.CurrentContext == "" {
		dst.CurrentContext = src.CurrentContext
	}
}

// DefaultFile returns the file kubectl writes new entries to: the first path in $KUBECONFIG,
// otherwise ~/.kube/config.
func DefaultFile() string {
	for _, p := range filepath.SplitList(os.Getenv(clientcmd.RecommendedConfigPathEnvVar)) {
		if p != "" {
			return p
		}
	}
	return clientcmd.RecommendedHomeFile
}

// MergeIntoFile merges src into the kubeconfig at path (created if missing) with one read and
// one atomic write, so merging thousands of clusters stays fast and an interrupted write
// cannot leave a truncated file. A symlinked path is written through to its target.
func MergeIntoFile(path string, src *clientcmdapi.Config) error {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	dst, err := clientcmd.LoadFromFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		dst = clientcmdapi.NewConfig()
	} else if err != nil {
		return err
	}
	Merge(dst, src)
	b, err := clientcmd.Write(*dst)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".kwoi-kubeconfig-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
