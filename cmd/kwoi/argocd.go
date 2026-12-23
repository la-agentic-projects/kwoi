package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/argocd"
	"kwoi.dev/kwoi/internal/pki"
)

func initCACmd() *cobra.Command {
	var from string
	c := &cobra.Command{
		Use:   "init-ca",
		Short: "Create (or copy from --from) the CA in --data-dir",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if from != "" {
				if err := os.MkdirAll(dataDir, 0o700); err != nil {
					return err
				}
				for _, f := range []string{"ca.crt", "ca.key"} {
					b, err := os.ReadFile(filepath.Join(from, f))
					if err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(dataDir, f), b, 0o600); err != nil {
						return err
					}
				}
			}
			ca, err := pki.LoadOrCreateCA(dataDir)
			if err != nil {
				return err
			}
			fmt.Printf("CA %s ready in %s\n", ca.Cert.Subject.CommonName, dataDir)
			return nil
		},
	}
	c.Flags().StringVar(&from, "from", "", "directory containing ca.crt and ca.key to copy")
	return c
}

func argocdCmd() *cobra.Command {
	c := &cobra.Command{Use: "argocd", Short: "Generate Argo CD cluster registrations and Applications for simulated clusters"}
	c.AddCommand(argocdClustersCmd(), argocdAppsCmd())
	return c
}

func writeYAMLDocs(docs []argocd.Obj) error {
	for _, d := range docs {
		b, err := yaml.Marshal(d)
		if err != nil {
			return err
		}
		fmt.Printf("---\n%s", b)
	}
	return nil
}

func argocdClustersCmd() *cobra.Command {
	var ns, prefix, serverOverride, routing string
	var labels []string
	c := &cobra.Command{
		Use:   "clusters",
		Short: "Print Argo CD cluster Secrets (declarative cluster registration) for simulated clusters",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl, err := client()
			if err != nil {
				return err
			}
			creds, err := cl.AllCredentials(prefix)
			if err != nil {
				return err
			}
			if creds, err = withRouting(creds, routing, serverOverride); err != nil {
				return err
			}
			extra, err := parseLabels(labels)
			if err != nil {
				return err
			}
			var docs []argocd.Obj
			for _, cr := range creds {
				docs = append(docs, argocd.ClusterSecret(cr, ns, serverOverride, extra))
			}
			return writeYAMLDocs(docs)
		},
	}
	c.Flags().StringVar(&ns, "namespace", "argocd", "Argo CD namespace")
	c.Flags().StringVar(&prefix, "prefix", "", "only clusters with this name prefix")
	c.Flags().StringVar(&serverOverride, "server-url", "", "base URL Argo CD uses to reach KWOI (default: the server's external URL)")
	c.Flags().StringSliceVar(&labels, "label", nil, "extra Secret labels key=value")
	c.Flags().StringVar(&routing, "routing", apiserver.RoutingPath, "endpoint style: path or host (needs kwoi serve --cluster-domain)")
	return c
}

func argocdAppsCmd() *cobra.Command {
	o := argocd.AppOptions{}
	var prefix, routing string
	c := &cobra.Command{
		Use:   "apps",
		Short: "Print Argo CD Applications targeting simulated clusters",
		Long:  "--path is a template: %d is replaced by the application index within the cluster.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl, err := client()
			if err != nil {
				return err
			}
			creds, err := cl.AllCredentials(prefix)
			if err != nil {
				return err
			}
			if creds, err = withRouting(creds, routing, o.ServerURL); err != nil {
				return err
			}
			var docs []argocd.Obj
			for _, cr := range creds {
				docs = append(docs, argocd.Applications(cr, o)...)
			}
			return writeYAMLDocs(docs)
		},
	}
	f := c.Flags()
	f.StringVar(&o.Namespace, "namespace", "argocd", "Argo CD namespace")
	f.StringVar(&prefix, "prefix", "", "only clusters with this name prefix")
	f.StringVar(&routing, "routing", apiserver.RoutingPath, "endpoint style: path or host (needs kwoi serve --cluster-domain)")
	f.StringVar(&o.Repo, "repo", "", "Git repository URL")
	f.StringVar(&o.Revision, "revision", "HEAD", "target revision")
	f.StringVar(&o.PathTemplate, "path", "apps/app-%d", "path template within the repository")
	f.StringVar(&o.Project, "project", "default", "Argo CD project")
	f.IntVar(&o.PerCluster, "apps-per-cluster", 5, "Applications per cluster")
	f.BoolVar(&o.Automated, "automated", true, "enable automated sync")
	f.BoolVar(&o.Prune, "prune", true, "automated prune")
	f.BoolVar(&o.SelfHeal, "self-heal", true, "automated self-heal")
	f.StringVar(&o.ServerURL, "server-url", "", "base URL Argo CD uses to reach KWOI")
	_ = c.MarkFlagRequired("repo")
	return c
}
