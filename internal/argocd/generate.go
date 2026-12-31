// Package argocd generates standard Argo CD resources (declarative cluster Secrets and
// Applications) for simulated clusters. Nothing here talks to Argo CD; Argo CD itself performs
// synchronization and health assessment.
package argocd

import (
	"encoding/json"
	"fmt"
	"strings"

	"kwoi.dev/kwoi/internal/apiserver"
)

// Obj is an unstructured Kubernetes object.
type Obj = map[string]any

// ClusterSecret returns the Argo CD cluster registration Secret for a simulated cluster.
// serverURL optionally overrides the base URL Argo CD uses to reach KWOI.
func ClusterSecret(cr apiserver.Credentials, namespace, serverURL string, labels map[string]string) Obj {
	server := cr.Server
	if serverURL != "" {
		server = strings.TrimSuffix(serverURL, "/") + "/clusters/" + cr.Name
	}
	cfg, _ := json.Marshal(Obj{"bearerToken": cr.Token, "tlsClientConfig": Obj{"caData": cr.CAData}})
	lbl := Obj{"argocd.argoproj.io/secret-type": "cluster", "kwoi.dev/simulated": "true"}
	for k, v := range labels {
		lbl[k] = v
	}
	return Obj{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   Obj{"name": "kwoi-" + cr.Name, "namespace": namespace, "labels": lbl},
		"type":       "Opaque",
		"stringData": Obj{"name": cr.Name, "server": server, "config": string(cfg)},
	}
}

// AppOptions configure generated Applications.
type AppOptions struct {
	Namespace, Repo, Revision, PathTemplate, Project, ServerURL string
	PerCluster                                                  int
	Automated, Prune, SelfHeal                                  bool
	// RetryLimit > 0 adds syncPolicy.retry (failed syncs are retried with back-off).
	RetryLimit int
}

// AppName is the Application name for cluster c and index i.
func AppName(cluster string, i int) string { return fmt.Sprintf("%s-app-%d", cluster, i) }

// Applications returns the Applications for one cluster.
func Applications(cr apiserver.Credentials, o AppOptions) []Obj {
	server := cr.Server
	if o.ServerURL != "" {
		server = strings.TrimSuffix(o.ServerURL, "/") + "/clusters/" + cr.Name
	}
	var out []Obj
	for i := 0; i < o.PerCluster; i++ {
		path := o.PathTemplate
		if strings.Contains(path, "%d") {
			path = fmt.Sprintf(o.PathTemplate, i)
		}
		sp := Obj{"syncOptions": []any{"CreateNamespace=true"}}
		if o.Automated {
			sp["automated"] = Obj{"prune": o.Prune, "selfHeal": o.SelfHeal}
		}
		if o.RetryLimit > 0 {
			sp["retry"] = Obj{"limit": o.RetryLimit, "backoff": Obj{"duration": "5s", "factor": 2, "maxDuration": "1m"}}
		}
		out = append(out, Obj{
			"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
			"metadata": Obj{"name": AppName(cr.Name, i), "namespace": o.Namespace,
				"labels":     Obj{"kwoi.dev/cluster": cr.Name},
				"finalizers": []any{"resources-finalizer.argocd.argoproj.io/foreground"}}, // cascade like the plain name; kube-apiserver 1.37+ warns about names without a path
			"spec": Obj{
				"project":     o.Project,
				"source":      Obj{"repoURL": o.Repo, "targetRevision": o.Revision, "path": path},
				"destination": Obj{"server": server, "namespace": fmt.Sprintf("app-%d", i)},
				"syncPolicy":  sp,
			},
		})
	}
	return out
}
