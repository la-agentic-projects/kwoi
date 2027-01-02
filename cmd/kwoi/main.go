// Command kwoi is the KWOI simulator and CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"

	"kwoi.dev/kwoi/internal/adminclient"
	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/app"
	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/config"
	"kwoi.dev/kwoi/internal/kubeconfig"
	"kwoi.dev/kwoi/internal/lifecycle"
	"kwoi.dev/kwoi/internal/scenario"
	"kwoi.dev/kwoi/internal/update"
)

var version = "dev"

func main() {
	root := rootCmd()
	// Update notice like the gh/claude CLIs (internal/update): checked at most once a day in
	// the background while the command runs, printed after it, also after an error, help or
	// --version (cobra skips its post-run hooks there).
	var updates *update.Checker
	if checksUpdates(root, os.Args[1:]) && update.Enabled(version, os.Getenv, update.StderrIsTerminal()) {
		updates = update.NewChecker(version)
		updates.Start(context.Background())
	}
	err := root.Execute()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
	}
	if updates != nil {
		exe, _ := os.Executable()
		if msg := updates.Notice(time.Second, update.UpgradeHint(exe)); msg != "" {
			fmt.Fprint(os.Stderr, msg)
		}
	}
	if err != nil {
		os.Exit(1)
	}
}

// checksUpdates reports whether the command args select gets an update notice: not the
// long-running server and not shell completion (scripts and the completion protocol).
func checksUpdates(root *cobra.Command, args []string) bool {
	if len(args) > 0 && strings.HasPrefix(args[0], "__complete") { // cobra's hidden completion protocol
		return false
	}
	// cobra adds its help and completion commands inside Execute; add them now to find them
	// (both calls are idempotent).
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd(args...)
	cmd, _, err := root.Find(args)
	if err != nil || cmd == nil {
		return true // unknown command: cobra prints an error, the notice still helps
	}
	for c := cmd; c != nil; c = c.Parent() {
		if n := c.Name(); n == "serve" || n == "completion" {
			return false
		}
	}
	return true
}

var dataDir string

func client() (*adminclient.Client, error) { return adminclient.FromDataDir(dataDir) }

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "kwoi",
		Short:         "KWOI - Kubernetes Without Infrastructure: simulate thousands of Kubernetes clusters in one process",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version,
	}
	root.PersistentFlags().StringVar(&dataDir, "data-dir", adminclient.DefaultDataDir(), "directory with CA and admin credentials ($KWOI_DATA_DIR)")
	create := &cobra.Command{Use: "create", Short: "Create simulated clusters"}
	create.AddCommand(createClusterCmd(), createClustersCmd())
	get := &cobra.Command{Use: "get", Short: "List resources"}
	get.AddCommand(getClustersCmd(), statsCmd())
	describe := &cobra.Command{Use: "describe", Short: "Show details"}
	describe.AddCommand(describeClusterCmd())
	del := &cobra.Command{Use: "delete", Short: "Delete simulated clusters"}
	del.AddCommand(deleteClusterCmd(), deleteClustersCmd())
	update := &cobra.Command{Use: "update", Short: "Update cluster configuration"}
	update.AddCommand(updateClusterCmd())
	reset := &cobra.Command{Use: "reset", Short: "Reset cluster state"}
	reset.AddCommand(resetClusterCmd())
	root.AddCommand(simulateCmd())
	root.AddCommand(serveCmd(), create, get, describe, del, update, reset, kubeconfigCmd(), applyCmd(), benchCmd(), argocdCmd(), initCACmd(), stopCmd(), uiCmd())
	return root
}

func serveCmd() *cobra.Command {
	cfg := app.DefaultConfig()
	var cfgFile, logLevel, memLimit string
	var seedProfiles []string
	var hosts []string
	var initial int
	var uiOn bool
	var uiListen string
	c := &cobra.Command{
		Use:   "serve",
		Short: "Run the simulator (shared HTTPS API server and simulation engine)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			lvl := slog.LevelInfo
			_ = lvl.UnmarshalText([]byte(logLevel))
			log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
			var sim *config.Simulation
			if cfgFile != "" {
				s, err := config.Load(cfgFile)
				if err != nil {
					return err
				}
				sim = s
				// Explicit flags win over the file.
				saved := cfg
				cfg.ApplySimulation(s)
				if cmd.Flags().Changed("workers") {
					cfg.Simulation.Workers = saved.Simulation.Workers
				}
				if cmd.Flags().Changed("seed") {
					cfg.Simulation.Seed = saved.Simulation.Seed
				}
			}
			if memLimit != "" {
				q, err := resource.ParseQuantity(memLimit)
				if err != nil {
					return fmt.Errorf("--memory-limit: %w", err)
				}
				debug.SetMemoryLimit(q.Value())
				log.Info("soft memory limit set", "bytes", q.Value())
			} else if l := debug.SetMemoryLimit(-1); l != math.MaxInt64 { // -1 reads the limit
				log.Info("soft memory limit set", "bytes", l, "source", "GOMEMLIMIT")
			}
			for _, sp := range seedProfiles {
				name, paths, ok := strings.Cut(sp, "=")
				if !ok || name == "" || paths == "" {
					return fmt.Errorf("--seed-profile %q: want NAME=PATH[,PATH...]", sp)
				}
				if cfg.SeedProfiles == nil {
					cfg.SeedProfiles = map[string][]string{}
				}
				cfg.SeedProfiles[name] = strings.Split(paths, ",")
			}
			cfg.API.Hosts = hosts
			cfg.API.DataDir = dataDir
			a, err := app.Start(cfg, log)
			if err != nil {
				return err
			}
			uiURL := ""
			if uiOn || cmd.Flags().Changed("ui-listen") {
				u, err := startUI(a, uiListen, log)
				if err != nil {
					_ = a.Stop(context.Background())
					return err
				}
				defer func() { _ = u.Shutdown(context.Background()) }()
				uiURL = u.URL()
			}
			p, err := a.WriteAdminFileUI(dataDir, uiURL)
			if err != nil {
				return err
			}
			log.Info("admin credentials written", "path", p)
			defer app.RemoveAdminFile(dataDir)
			if sim != nil && sim.Spec.Clusters.Replicas > 0 {
				start := time.Now()
				for i := 0; i < sim.Spec.Clusters.Replicas; i++ {
					// Clusters restored from persisted identities keep their identity and configuration.
					if _, err := a.Clusters.Create(apiserver.BulkName(sim.Spec.Clusters.NamePrefix, i), a.Clusters.Defaults()); err != nil && !errors.Is(err, cluster.ErrExists) {
						return err
					}
				}
				log.Info("clusters created from config", "count", sim.Spec.Clusters.Replicas, "seconds", time.Since(start).Seconds())
			}
			for i := 0; i < initial; i++ {
				if _, err := a.Clusters.Create(apiserver.BulkName("cluster", i), a.Clusters.Defaults()); err != nil && !errors.Is(err, cluster.ErrExists) {
					return err
				}
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			<-ctx.Done()
			log.Info("shutting down")
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return a.Stop(sctx)
		},
	}
	f := c.Flags()
	f.StringVar(&cfg.API.Listen, "listen", cfg.API.Listen, "listen address")
	f.StringVar(&cfg.API.ExternalURL, "external-url", "", "base URL written into kubeconfigs (default https://127.0.0.1:<port>)")
	f.StringSliceVar(&hosts, "host", nil, "additional DNS names/IPs for the serving certificate")
	f.StringVar(&cfg.API.ClusterDomain, "cluster-domain", "", "also serve each cluster at https://<cluster>.<domain> (hostname routing; e.g. kwoi.localhost, which resolves to 127.0.0.1 on most systems)")
	f.StringVar(&cfg.API.AdminToken, "admin-token", os.Getenv("KWOI_ADMIN_TOKEN"), "admin API token (generated if empty; $KWOI_ADMIN_TOKEN)")
	f.BoolVar(&cfg.API.EnablePprof, "pprof", false, "expose /debug/pprof (admin token required)")
	f.Uint32Var(&cfg.API.MaxConcurrentStreams, "http2-max-streams", 1000, "HTTP/2 max concurrent streams per connection")
	f.StringVar(&cfgFile, "config", "", "Simulation configuration file")
	f.StringVar(&logLevel, "log-level", "info", "log level (debug, info, warn, error)")
	f.StringVar(&memLimit, "memory-limit", "", "Go soft memory limit, e.g. 4Gi (trades GC CPU for lower peak RSS; like GOMEMLIMIT)")
	f.BoolVar(&uiOn, "ui", false, "serve the read-only web UI (open it with: kwoi ui)")
	f.StringVar(&uiListen, "ui-listen", "127.0.0.1:6480", "web UI listen address (implies --ui; the UI has no authentication, keep it on loopback)")
	f.IntVar(&initial, "clusters", 0, "number of clusters (cluster-00000...) to create at startup")
	f.StringArrayVar(&seedProfiles, "seed-profile", nil, "seed profile NAME=PATH[,PATH...]: YAML/JSON manifests (files or directories) that clusters created with --seed-profile NAME contain from the start (repeatable)")
	f.BoolVar(&cfg.PersistClusters, "persist-clusters", cfg.PersistClusters, "keep cluster identities (names, tokens, configuration; not objects) in <data-dir>/clusters.json and restore them at startup")
	f.IntVar(&cfg.ClusterDefaults.Nodes, "default-nodes", cfg.ClusterDefaults.Nodes, "default nodes per cluster")
	f.StringVar(&cfg.ClusterDefaults.KubernetesVersion, "default-kubernetes-version", "", "default reported Kubernetes version")
	f.IntVar(&cfg.Simulation.Workers, "workers", cfg.Simulation.Workers, "simulation worker goroutines (shared by all clusters)")
	f.Int64Var(&cfg.Simulation.Seed, "seed", cfg.Simulation.Seed, "random seed")
	f.DurationVar(&cfg.Simulation.SchedulingDelay, "scheduling-delay", cfg.Simulation.SchedulingDelay, "pod scheduling delay")
	f.DurationVar(&cfg.Simulation.PodStartupDelay, "pod-startup-delay", cfg.Simulation.PodStartupDelay, "delay from scheduled to running")
	f.DurationVar(&cfg.Simulation.ReadinessDelay, "readiness-delay", cfg.Simulation.ReadinessDelay, "delay from running to ready")
	f.DurationVar(&cfg.Simulation.TerminationDelay, "termination-delay", cfg.Simulation.TerminationDelay, "delay before a terminating pod is removed")
	f.Float64Var(&cfg.Simulation.PodFailureRate, "pod-failure-rate", 0, "probability [0,1] that a container start fails")
	f.DurationVar(&cfg.Simulation.JobPodDuration, "job-pod-duration", cfg.Simulation.JobPodDuration, "how long a pod of a Job runs before it succeeds")
	f.BoolVar(&cfg.Simulation.PersistentVolumes, "persistent-volumes", cfg.Simulation.PersistentVolumes, "create a PersistentVolume for every PersistentVolumeClaim the simulation binds")
	f.Int64Var(&cfg.Simulation.DefaultTolerationSeconds, "default-toleration-seconds", cfg.Simulation.DefaultTolerationSeconds,
		"not-ready/unreachable NoExecute toleration added to new pods (how long pods stay on an unreachable node)")
	f.IntVar(&cfg.Store.HistorySize, "watch-history-size", cfg.Store.HistorySize, "retained watch events per cluster")
	f.DurationVar(&cfg.Store.HistoryTTL, "watch-history-ttl", cfg.Store.HistoryTTL, "max age of retained watch events")
	f.IntVar(&cfg.Store.WatchBuffer, "watch-buffer", cfg.Store.WatchBuffer, "max undelivered events per watch before it is terminated")
	f.BoolVar(&cfg.Store.Compress, "compress-objects", cfg.Store.Compress, "store objects compressed (zstd with a built-in dictionary): less memory, slightly more CPU per read and write")
	f.StringSliceVar(&cfg.Etcd.Endpoints, "etcd-endpoints", nil, "etcd storage profile: also write every change to this etcd (binaries built with -tags etcd; see docs/storage-etcd.md)")
	f.StringVar(&cfg.Etcd.Prefix, "etcd-prefix", cfg.Etcd.Prefix, "etcd storage profile: key prefix")
	f.BoolVar(&cfg.Etcd.Reset, "etcd-reset", false, "etcd storage profile: delete all keys under --etcd-prefix at startup")
	f.DurationVar(&cfg.Etcd.CompactionInterval, "etcd-compaction-interval", cfg.Etcd.CompactionInterval, "etcd storage profile: compaction interval like kube-apiserver (0 disables)")
	f.BoolVar(&cfg.Etcd.Watch, "etcd-watch", cfg.Etcd.Watch, "etcd storage profile: consume an etcd watch over all keys like a kube-apiserver watch cache")
	return c
}

func parseLabels(ls []string) (map[string]string, error) {
	if len(ls) == 0 {
		return nil, nil
	}
	m := map[string]string{}
	for _, l := range ls {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			return nil, fmt.Errorf("invalid label %q (want key=value)", l)
		}
		m[k] = v
	}
	return m, nil
}

func specFlags(c *cobra.Command, spec *apiserver.ClusterSpec, labels *[]string, nodesFlag string) func() error {
	var nodes int
	var ver string
	var avail bool
	c.Flags().IntVar(&nodes, nodesFlag, 3, "number of simulated nodes")
	c.Flags().StringVar(&ver, "kubernetes-version", "", "reported Kubernetes version (e.g. v1.34.0)")
	c.Flags().StringSliceVar(labels, "label", nil, "cluster label key=value (repeatable)")
	c.Flags().BoolVar(&avail, "available", true, "whether the cluster API is reachable")
	var f cluster.Faults
	var latency, jitter, timeoutAfter time.Duration
	var clearFaults bool
	c.Flags().DurationVar(&latency, "latency", 0, "fault profile: latency added to every API request")
	c.Flags().DurationVar(&jitter, "jitter", 0, "fault profile: uniform latency variation (±)")
	c.Flags().Float64Var(&f.ErrorRate, "error-rate", 0, "fault profile: probability (0-1) that a request fails")
	c.Flags().IntVar(&f.ErrorCode, "error-code", 503, "fault profile: status of failed requests (429, 500, 503)")
	c.Flags().Float64Var(&f.TimeoutRate, "timeout-rate", 0, "fault profile: probability (0-1) that a request hangs and is aborted")
	c.Flags().DurationVar(&timeoutAfter, "timeout-after", cluster.DefaultTimeoutAfter, "fault profile: how long a timed-out request hangs at most")
	c.Flags().StringSliceVar(&f.Verbs, "fault-verbs", nil, "fault profile: only these verbs (get,list,watch,create,update,patch,delete,deletecollection)")
	c.Flags().Int64Var(&f.Seed, "fault-seed", 0, "fault profile: PRNG seed (0: derived from the cluster name)")
	var watchAfter, watchJitter time.Duration
	c.Flags().DurationVar(&watchAfter, "watch-disconnect-after", 0, "fault profile: close open watches cleanly after this time")
	c.Flags().DurationVar(&watchJitter, "watch-disconnect-jitter", 0, "fault profile: uniform variation (±) of --watch-disconnect-after")
	c.Flags().Float64Var(&f.WatchDropRate, "watch-drop-rate", 0, "fault profile: probability (0-1) that a watch is cut abruptly")
	c.Flags().BoolVar(&clearFaults, "clear-faults", false, "remove the fault profile")
	var w cluster.WorkloadFaults
	var clearWorkload bool
	c.Flags().IntVar(&w.NotReadyNodes, "not-ready-nodes", 0, "workload faults: this many nodes lose their kubelet (NotReady, tainted, pods evicted)")
	c.Flags().StringSliceVar(&w.FailingImages, "failing-images", nil, "workload faults: image patterns whose pulls fail (ImagePullBackOff), e.g. 'nginx:1.99,*/bad:*'")
	c.Flags().Float64Var(&w.ImagePullFailureRate, "image-pull-failure-rate", 0, "workload faults: probability (0-1) that an image pull fails")
	c.Flags().Float64Var(&w.PodFailureRate, "pod-failure-rate", 0, "workload faults: probability (0-1) that a container start fails (CrashLoopBackOff, Failed for restartPolicy Never)")
	c.Flags().BoolVar(&clearWorkload, "clear-workload-faults", false, "remove the workload faults")
	var rulesFile string
	var clearRules bool
	c.Flags().StringVar(&rulesFile, "lifecycle-rules", "", "file with LifecycleRule (or KWOK Stage) documents; replaces the cluster's lifecycle rules (examples/lifecycle-rules.yaml)")
	c.Flags().BoolVar(&clearRules, "clear-lifecycle-rules", false, "remove the lifecycle rules")
	faultFlags := []string{"latency", "jitter", "error-rate", "error-code", "timeout-rate", "timeout-after", "fault-verbs", "fault-seed",
		"watch-disconnect-after", "watch-disconnect-jitter", "watch-drop-rate"}
	// Only explicitly set flags are sent; the server applies its defaults otherwise.
	return func() error {
		if rulesFile != "" {
			b, err := os.ReadFile(rulesFile)
			if err != nil {
				return err
			}
			rules, err := lifecycle.Parse(b)
			if err != nil {
				return fmt.Errorf("%s: %w", rulesFile, err)
			}
			spec.LifecycleRules = &rules
		}
		if clearRules {
			empty := []lifecycle.Rule{}
			spec.LifecycleRules = &empty
		}
		for _, n := range faultFlags {
			if c.Flags().Changed(n) {
				// Fault flags replace the whole profile.
				f.Latency.Duration, f.Jitter.Duration, f.TimeoutAfter.Duration = latency, jitter, timeoutAfter
				f.WatchDisconnectAfter.Duration, f.WatchDisconnectJitter.Duration = watchAfter, watchJitter
				spec.Faults = &f
				break
			}
		}
		if clearFaults {
			spec.Faults = &cluster.Faults{}
		}
		for _, n := range []string{"not-ready-nodes", "failing-images", "image-pull-failure-rate", "pod-failure-rate"} {
			if c.Flags().Changed(n) {
				spec.Workload = &w // workload flags replace all workload faults
				break
			}
		}
		if clearWorkload {
			spec.Workload = &cluster.WorkloadFaults{}
		}
		if c.Flags().Changed(nodesFlag) {
			spec.Nodes = &nodes
		}
		if ver != "" {
			spec.KubernetesVersion = &ver
		}
		if c.Flags().Changed("available") {
			spec.Available = &avail
		}
		return nil
	}
}

// seedProfileFlag adds --seed-profile to a create command.
func seedProfileFlag(c *cobra.Command, spec *apiserver.ClusterSpec) func() {
	var name string
	c.Flags().StringVar(&name, "seed-profile", "", "seed profile loaded by the server (kwoi serve --seed-profile NAME=PATH): manifests every new cluster contains from the start")
	return func() {
		if c.Flags().Changed("seed-profile") {
			spec.SeedProfile = &name
		}
	}
}

func createClusterCmd() *cobra.Command {
	spec := apiserver.ClusterSpec{}
	var labels []string
	c := &cobra.Command{Use: "cluster NAME", Short: "Create a simulated cluster", Args: cobra.ExactArgs(1)}
	finish := specFlags(c, &spec, &labels, "nodes")
	seed := seedProfileFlag(c, &spec)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if err := finish(); err != nil {
			return err
		}
		seed()
		l, err := parseLabels(labels)
		if err != nil {
			return err
		}
		spec.Name, spec.Labels = args[0], l
		cl, err := client()
		if err != nil {
			return err
		}
		info, err := cl.CreateCluster(spec)
		if err != nil {
			return err
		}
		fmt.Printf("cluster/%s created (%s)\n", info.Name, info.Server)
		return nil
	}
	return c
}

func createClustersCmd() *cobra.Command {
	b := apiserver.BulkCreate{}
	var labels []string
	c := &cobra.Command{Use: "clusters", Short: "Create clusters in bulk (<prefix>-00000 ...)", Args: cobra.NoArgs}
	finish := specFlags(c, &b.Spec, &labels, "nodes-per-cluster")
	c.Flags().IntVar(&b.Count, "replicas", 1, "number of clusters")
	c.Flags().IntVar(&b.Start, "start", 0, "first index")
	c.Flags().StringVar(&b.Prefix, "prefix", "cluster", "name prefix")
	seed := seedProfileFlag(c, &b.Spec)
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		if err := finish(); err != nil {
			return err
		}
		seed()
		l, err := parseLabels(labels)
		if err != nil {
			return err
		}
		b.Spec.Labels = l
		cl, err := client()
		if err != nil {
			return err
		}
		res, err := cl.BulkCreate(b)
		if err != nil {
			return err
		}
		fmt.Printf("%d clusters created (%d already existed) in %.3fs\n", res.Created, res.Existing, res.Seconds)
		return nil
	}
	return c
}

func getClustersCmd() *cobra.Command {
	var output string
	c := &cobra.Command{Use: "clusters", Aliases: []string{"cluster"}, Short: "List clusters", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		infos, err := cl.ListClusters()
		if err != nil {
			return err
		}
		if output == "json" {
			return printJSON(infos)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "NAME\tVERSION\tNODES\tAVAILABLE\tOBJECTS\tAGE\tSERVER")
		for _, i := range infos {
			fmt.Fprintf(w, "%s\t%s\t%d\t%v\t%d\t%s\t%s\n", i.Name, orDefault(i.Config.KubernetesVersion, "default"), i.Config.Nodes, i.Config.Available, i.Objects, time.Since(i.CreatedAt).Round(time.Second), i.Server)
		}
		return w.Flush()
	}}
	c.Flags().StringVarP(&output, "output", "o", "", "output format (json)")
	return c
}

func statsCmd() *cobra.Command {
	return &cobra.Command{Use: "stats", Short: "Show simulator process statistics", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		st, err := cl.Stats(true)
		if err != nil {
			return err
		}
		return printJSON(st)
	}}
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func describeClusterCmd() *cobra.Command {
	return &cobra.Command{Use: "cluster NAME", Short: "Show cluster details", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		info, err := cl.GetCluster(args[0])
		if err != nil {
			return err
		}
		fmt.Printf("Name:               %s\nUID:                %s\nServer:             %s\nCreated:            %s\nKubernetes version: %s\nNodes:              %d\nAvailable:          %v\nObjects:            %d\nResourceVersion:    %d\n",
			info.Name, info.UID, info.Server, info.CreatedAt.Format(time.RFC3339), orDefault(info.Config.KubernetesVersion, "default"),
			info.Config.Nodes, info.Config.Available, info.Objects, info.ResourceVersion)
		keys := make([]string, 0, len(info.Config.Labels))
		for k := range info.Config.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Println("Labels:")
		for _, k := range keys {
			fmt.Printf("  %s=%s\n", k, info.Config.Labels[k])
		}
		return nil
	}}
}

func deleteClusterCmd() *cobra.Command {
	return &cobra.Command{Use: "cluster NAME...", Short: "Delete clusters", Args: cobra.MinimumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		for _, n := range args {
			if err := cl.DeleteCluster(n); err != nil {
				return err
			}
			fmt.Printf("cluster/%s deleted\n", n)
		}
		return nil
	}}
}

func deleteClustersCmd() *cobra.Command {
	var all bool
	var prefix string
	c := &cobra.Command{Use: "clusters", Short: "Delete clusters in bulk", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if !all && prefix == "" {
			return fmt.Errorf("specify --all or --prefix")
		}
		cl, err := client()
		if err != nil {
			return err
		}
		res, err := cl.DeleteClusters(all, prefix)
		if err != nil {
			return err
		}
		fmt.Printf("%d clusters deleted in %.3fs\n", res.Deleted, res.Seconds)
		return nil
	}}
	c.Flags().BoolVar(&all, "all", false, "delete all clusters")
	c.Flags().StringVar(&prefix, "prefix", "", "delete clusters with this name prefix")
	return c
}

func updateClusterCmd() *cobra.Command {
	spec := apiserver.ClusterSpec{}
	var labels []string
	c := &cobra.Command{Use: "cluster NAME", Short: "Update a cluster (nodes, version, labels, availability)", Args: cobra.ExactArgs(1)}
	finish := specFlags(c, &spec, &labels, "nodes")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if err := finish(); err != nil {
			return err
		}
		if c.Flags().Changed("label") {
			l, err := parseLabels(labels)
			if err != nil {
				return err
			}
			spec.Labels = l
		}
		cl, err := client()
		if err != nil {
			return err
		}
		info, err := cl.UpdateCluster(args[0], spec)
		if err != nil {
			return err
		}
		fmt.Printf("cluster/%s updated (nodes=%d available=%v%s%s%s)\n", info.Name, info.Config.Nodes, info.Config.Available,
			faultSummary(info.Config.Faults), workloadSummary(info.Config.Workload), rulesSummary(info.Config.LifecycleRules))
		return nil
	}
	return c
}

func rulesSummary(rules []lifecycle.Rule) string {
	if len(rules) == 0 {
		return ""
	}
	names := make([]string, len(rules))
	for i, r := range rules {
		names[i] = r.Name
	}
	return " lifecycleRules=" + strings.Join(names, ",")
}

func workloadSummary(w *cluster.WorkloadFaults) string {
	if w == nil {
		return ""
	}
	var parts []string
	if w.NotReadyNodes > 0 {
		parts = append(parts, fmt.Sprintf("notReadyNodes=%d", w.NotReadyNodes))
	}
	if len(w.FailingImages) > 0 {
		parts = append(parts, "failingImages="+strings.Join(w.FailingImages, ","))
	}
	if w.ImagePullFailureRate > 0 {
		parts = append(parts, fmt.Sprintf("imagePullFailureRate=%g", w.ImagePullFailureRate))
	}
	if w.PodFailureRate > 0 {
		parts = append(parts, fmt.Sprintf("podFailureRate=%g", w.PodFailureRate))
	}
	return " " + strings.Join(parts, " ")
}

func resetClusterCmd() *cobra.Command {
	return &cobra.Command{Use: "cluster NAME", Short: "Remove all objects and re-bootstrap the cluster", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		if err := cl.ResetCluster(args[0]); err != nil {
			return err
		}
		fmt.Printf("cluster/%s reset\n", args[0])
		return nil
	}}
}

func kubeconfigCmd() *cobra.Command {
	var all, merge bool
	var prefix, file, routing string
	var o kubeconfig.Options
	c := &cobra.Command{
		Use:   "kubeconfig [NAME...]",
		Short: "Print a kubeconfig for one or more clusters, or merge them into your kubeconfig",
		Long: `Prints one kubeconfig with a cluster, user and context per simulated cluster.

With --merge the entries are merged into the kubeconfig kubectl uses (first file in
$KUBECONFIG, else ~/.kube/config) or into --file. Entries with the same name are replaced,
all other entries and the current context are kept.`,
		Example: `  kwoi kubeconfig demo > demo.kubeconfig        # one cluster
  kwoi kubeconfig --all > all.kubeconfig         # all clusters in one file
  kwoi kubeconfig --all --merge                  # all clusters into ~/.kube/config
  kwoi kubeconfig --prefix team- --merge --context-prefix kwoi-
  kwoi kubeconfig --all --server-url https://127.0.0.1:16444   # in-cluster KWOI via port-forward`,
		RunE: func(cmd *cobra.Command, args []string) error {
			selectMany := all || prefix != ""
			switch {
			case len(args) == 0 && !selectMany:
				return errors.New("give cluster names, --all or --prefix")
			case len(args) > 0 && selectMany:
				return errors.New("give either cluster names or --all/--prefix, not both")
			case file != "" && !merge:
				return errors.New("--file needs --merge")
			}
			cl, err := client()
			if err != nil {
				return err
			}
			var creds []apiserver.Credentials
			if selectMany {
				if creds, err = cl.AllCredentials(prefix); err != nil {
					return err
				}
				if len(creds) == 0 {
					return errors.New("no clusters match")
				}
			} else {
				for _, name := range args {
					cr, err := cl.Credentials(name)
					if err != nil {
						return err
					}
					creds = append(creds, *cr)
				}
			}
			if creds, err = withRouting(creds, routing, o.ServerURL); err != nil {
				return err
			}
			cfg := kubeconfig.Build(creds, o)
			if !merge {
				b, err := clientcmd.Write(*cfg)
				if err != nil {
					return err
				}
				_, err = os.Stdout.Write(b)
				return err
			}
			if file == "" {
				file = kubeconfig.DefaultFile()
			}
			if err := kubeconfig.MergeIntoFile(file, cfg); err != nil {
				return err
			}
			fmt.Printf("merged %d cluster(s) into %s\n", len(creds), file)
			return nil
		},
	}
	f := c.Flags()
	f.BoolVar(&all, "all", false, "all clusters")
	f.StringVar(&prefix, "prefix", "", "all clusters with this name prefix")
	f.BoolVar(&merge, "merge", false, "merge into a kubeconfig file instead of printing")
	f.StringVar(&file, "file", "", "kubeconfig file for --merge (default: first file in $KUBECONFIG, else ~/.kube/config)")
	f.StringVar(&o.ContextPrefix, "context-prefix", "", "prefix for cluster, user and context names, e.g. kwoi-")
	f.StringVar(&o.ServerURL, "server-url", "", "base URL clients use to reach KWOI (default: the server's external URL)")
	f.StringVar(&routing, "routing", apiserver.RoutingPath, "endpoint style: path (https://host/clusters/NAME) or host (https://NAME.<cluster-domain>, needs kwoi serve --cluster-domain)")
	return c
}

// withRouting selects the endpoint of each cluster for the routing mode.
func withRouting(creds []apiserver.Credentials, routing, serverURL string) ([]apiserver.Credentials, error) {
	if routing == apiserver.RoutingHost && serverURL != "" {
		return nil, errors.New("--server-url applies to path routing only")
	}
	out := make([]apiserver.Credentials, len(creds))
	for i, cr := range creds {
		c, err := cr.ForRouting(routing)
		if err != nil {
			return nil, err
		}
		out[i] = c
	}
	return out, nil
}

func applyCmd() *cobra.Command {
	var file string
	c := &cobra.Command{Use: "apply", Short: "Create the clusters declared in a Simulation file on a running server", RunE: func(cmd *cobra.Command, _ []string) error {
		s, err := config.Load(file)
		if err != nil {
			return err
		}
		cl, err := client()
		if err != nil {
			return err
		}
		spec := apiserver.ClusterSpec{Labels: s.Spec.Clusters.Labels, Nodes: s.Spec.Topology.NodesPerCluster, Workload: s.Spec.Clusters.Workload}
		if r := s.Spec.Clusters.LifecycleRules; r != nil {
			spec.LifecycleRules = &r
		}
		if v := s.Spec.Clusters.KubernetesVersion; v != "" {
			spec.KubernetesVersion = &v
		}
		if v := s.Spec.Clusters.SeedProfile; v != "" {
			spec.SeedProfile = &v // must be loaded by the running server
		}
		t := true
		spec.Available = &t
		res, err := cl.BulkCreate(apiserver.BulkCreate{Prefix: s.Spec.Clusters.NamePrefix, Count: s.Spec.Clusters.Replicas, Spec: spec})
		if err != nil {
			return err
		}
		fmt.Printf("simulation %q: %d clusters created (%d already existed) in %.3fs\n", s.Metadata.Name, res.Created, res.Existing, res.Seconds)
		fmt.Println("note: spec.simulation settings (delays, seed, workers) apply at server start: kwoi serve --config", file)
		return nil
	}}
	c.Flags().StringVarP(&file, "filename", "f", "", "Simulation file")
	_ = c.MarkFlagRequired("filename")
	return c
}

func faultSummary(f *cluster.Faults) string {
	if f == nil {
		return ""
	}
	out := fmt.Sprintf(" faults: latency=%s jitter=%s", f.Latency.Duration, f.Jitter.Duration)
	if f.ErrorRate > 0 {
		code := f.ErrorCode
		if code == 0 {
			code = 503
		}
		out += fmt.Sprintf(" errors=%g×%d", f.ErrorRate, code)
	}
	if f.TimeoutRate > 0 {
		out += fmt.Sprintf(" timeouts=%g", f.TimeoutRate)
	}
	if f.WatchDisconnectAfter.Duration > 0 {
		out += fmt.Sprintf(" watchDisconnect=%s±%s", f.WatchDisconnectAfter.Duration, f.WatchDisconnectJitter.Duration)
	}
	if f.WatchDropRate > 0 {
		out += fmt.Sprintf(" watchDrops=%g", f.WatchDropRate)
	}
	if len(f.Verbs) > 0 {
		out += " verbs=" + strings.Join(f.Verbs, ",")
	}
	return out
}

// simulateCmd groups one-shot disruption actions (task 15; scenarios with durations: task 16).
func simulateCmd() *cobra.Command {
	sim := &cobra.Command{Use: "simulate", Short: "Inject one-shot disruptions into simulated clusters"}
	action := func(use, short, action, done string) *cobra.Command {
		var names []string
		var prefix string
		c := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
			cl, err := client()
			if err != nil {
				return err
			}
			targets := append([]string(nil), names...)
			if prefix != "" {
				all, err := cl.ListClusters()
				if err != nil {
					return err
				}
				for _, ci := range all {
					if strings.HasPrefix(ci.Name, prefix) {
						targets = append(targets, ci.Name)
					}
				}
			}
			if len(targets) == 0 {
				return fmt.Errorf("no clusters selected (use --clusters or --prefix)")
			}
			for _, n := range targets {
				if err := cl.ClusterAction(n, action); err != nil {
					return fmt.Errorf("cluster/%s: %w", n, err)
				}
			}
			fmt.Printf("%s on %d cluster(s)\n", done, len(targets))
			return nil
		}}
		c.Flags().StringSliceVar(&names, "clusters", nil, "cluster names (comma-separated)")
		c.Flags().StringVar(&prefix, "prefix", "", "all clusters whose name starts with this prefix")
		return c
	}
	sim.Short = "Run failure and latency scenarios, or inject one-shot disruptions"
	sim.AddCommand(
		action("watch-reset", "Close all open watches immediately (clients rewatch)", "watch-reset", "watches closed"),
		action("expire-history", "Drop watch history: resuming from an older resourceVersion gets 410 Gone (clients relist)", "expire-history", "history expired"),
		scenarioStartCmd("failure"), scenarioStartCmd("latency"), scenarioStartCmd("churn"), scenarioListCmd(), scenarioDescribeCmd(), scenarioStopCmd(),
	)
	return sim
}

// scenarioStartCmd builds "simulate failure" and "simulate latency" (task 16).
func scenarioStartCmd(kind string) *cobra.Command {
	var spec scenario.Spec
	var clusters string
	var duration, latency, jitter time.Duration
	c := &cobra.Command{Args: cobra.NoArgs}
	if kind == "failure" {
		c.Use = "failure --type TYPE [--clusters N|all|NAMES] [--duration D]"
		c.Short = "Start a time-limited failure scenario on many clusters"
		c.Long = `Start a failure scenario. Types:
  api-unreachable   cluster API answers 503, open watches end
  http-429|500|503  requests fail with this status (429/503 with Retry-After) at --rate
  timeout           requests hang and the connection is aborted, at --rate
  watch-disconnect  open and new watches are cut abruptly, at --rate
  cluster-removal   clusters are deleted; --recover recreates them (same name, UID and token,
                    fresh state) when the duration ends
  node-not-ready    --nodes N nodes per cluster lose their kubelet: nodes Unknown and tainted,
                    pods NotReady, evicted after their tolerationSeconds (default 300 s)
  image-pull-failure  pulls of --images patterns (or --rate of all pulls) fail: new pods stay
                    in ErrImagePull/ImagePullBackOff, rollouts stall
  pod-failure       --rate (default 1) of container starts fail: CrashLoopBackOff, Job pods
                    (restartPolicy Never) fail and count against backoffLimit

The scenario is reverted when --duration ends or by "kwoi simulate stop ID". Scenarios live in
the server's memory: a KWOI restart ends them (faults are gone, removed clusters stay removed).
Overlapping scenarios on the same cluster are rejected.`
		c.Example = `  kwoi simulate failure --type http-503 --clusters 100 --duration 2m --seed 1
  kwoi simulate failure --type api-unreachable --selector env=prod --duration 5m
  kwoi simulate failure --type cluster-removal --clusters sim-00001,sim-00002 --duration 1m --recover
  kwoi simulate failure --type node-not-ready --nodes 1 --clusters 10 --duration 10m
  kwoi simulate failure --type image-pull-failure --images 'nginx:*' --selector env=dev --duration 5m`
		c.Flags().StringVar(&spec.Type, "type", "", "failure type (see above)")
		c.Flags().Float64Var(&spec.Rate, "rate", 0, "share of affected requests or watches for http-*, timeout, watch-disconnect, of image pulls for image-pull-failure, of container starts for pod-failure (0-1, default 1)")
		c.Flags().BoolVar(&spec.Recover, "recover", false, "cluster-removal: recreate the clusters when the duration ends")
		c.Flags().IntVar(&spec.Nodes, "nodes", 0, "node-not-ready: unreachable nodes per cluster (default 1)")
		c.Flags().StringSliceVar(&spec.Images, "images", nil, "image-pull-failure: image patterns whose pulls fail (default: all pulls, or --rate of them)")
		_ = c.MarkFlagRequired("type")
	} else if kind == "churn" {
		c.Use = "churn --updates-per-second N [--object configmap|lease|node-status] [--clusters N|all|NAMES] [--duration D]"
		c.Short = "Change objects continuously, like heartbeats and status updates of real clusters"
		c.Long = `Start a churn scenario: every selected cluster gets --updates-per-second updates of --object.
  configmap    ConfigMap kube-system/kwoi-churn (a type Argo CD and most hubs watch)
  lease        node Leases in kube-node-lease, renewed like kubelet heartbeats
               (Argo CD excludes Leases by default)
  node-status  the nodes' Ready heartbeat, like kubelet status reports (at most one effective
               change per node and second)

Churn changes no cluster configuration, so it can run together with failure scenarios. One
goroutine drives the whole scenario; if the server falls behind, the missed updates are
counted (updatesBehind in "kwoi simulate describe") and dropped.`
		c.Example = `  kwoi simulate churn --updates-per-second 1 --clusters all --duration 30m
  kwoi simulate churn --updates-per-second 0.1 --object node-status --selector env=prod`
		c.Flags().Float64Var(&spec.UpdatesPerSecond, "updates-per-second", 0, "updates per second per cluster (fractions allowed, at most 100)")
		c.Flags().StringVar(&spec.Object, "object", scenario.ChurnConfigMap, "object to change: configmap, lease or node-status")
		_ = c.MarkFlagRequired("updates-per-second")
	} else {
		c.Use = "latency --latency D [--jitter D] [--clusters N|all|NAMES] [--duration D]"
		c.Short = "Start a time-limited latency scenario (every request delayed by latency ± jitter)"
		c.Example = `  kwoi simulate latency --clusters all --latency 200ms --jitter 50ms --duration 10m`
		c.Flags().DurationVar(&latency, "latency", 0, "added to every request")
		c.Flags().DurationVar(&jitter, "jitter", 0, "varies the latency uniformly within ±jitter")
	}
	c.Flags().StringVar(&clusters, "clusters", "all", `"all", a number N (chosen from the seed) or comma-separated cluster names`)
	c.Flags().StringVar(&spec.Prefix, "prefix", "", "only clusters whose name starts with this prefix")
	c.Flags().StringVarP(&spec.Selector, "selector", "l", "", "only clusters with matching labels (e.g. env=sim,team!=a)")
	c.Flags().DurationVar(&duration, "duration", 0, "revert after this time (0: until stopped)")
	c.Flags().Int64Var(&spec.Seed, "seed", 0, "seed for cluster choice and fault decisions (0: random, printed)")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		switch kind {
		case "latency":
			spec.Type = scenario.Latency
		case "churn":
			spec.Type = scenario.Churn
		}
		if _, err := strconv.Atoi(clusters); err == nil || clusters == "all" {
			spec.Clusters = clusters
		} else {
			spec.Names = strings.Split(clusters, ",")
		}
		spec.Duration = metav1.Duration{Duration: duration}
		spec.Latency, spec.Jitter = metav1.Duration{Duration: latency}, metav1.Duration{Duration: jitter}
		cl, err := client()
		if err != nil {
			return err
		}
		sc, err := cl.StartScenario(spec)
		if err != nil {
			return err
		}
		ends := "until stopped"
		if !sc.EndsAt.IsZero() {
			ends = "ends " + sc.EndsAt.Local().Format(time.TimeOnly)
		}
		fmt.Printf("scenario %s started: %s on %d cluster(s), seed %d, %s\n", sc.ID, sc.Spec.Type, sc.Count, sc.Spec.Seed, ends)
		fmt.Printf("stop it with: kwoi simulate stop %s\n", sc.ID)
		return nil
	}
	return c
}

func scenarioListCmd() *cobra.Command {
	return &cobra.Command{Use: "list", Short: "List active scenarios", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		list, err := cl.ListScenarios()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("no active scenarios")
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "ID\tTYPE\tCLUSTERS\tSEED\tSTARTED\tENDS")
		for _, sc := range list {
			ends := "-"
			if !sc.EndsAt.IsZero() {
				ends = time.Until(sc.EndsAt).Round(time.Second).String()
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\t%s\n", sc.ID, scenarioLabel(sc.Spec), sc.Count, sc.Spec.Seed,
				sc.StartedAt.Local().Format(time.TimeOnly), ends)
		}
		return w.Flush()
	}}
}

// scenarioLabel is the type plus its parameters, e.g. "http-503 (rate 0.5)".
func scenarioLabel(s scenario.Spec) string {
	switch {
	case s.Type == scenario.Churn:
		return fmt.Sprintf("churn (%s %g/s)", s.Object, s.UpdatesPerSecond)
	case s.Type == scenario.Latency:
		return fmt.Sprintf("latency (%v±%v)", s.Latency.Duration, s.Jitter.Duration)
	case s.Rate > 0 && s.Rate < 1:
		return fmt.Sprintf("%s (rate %g)", s.Type, s.Rate)
	case s.Recover:
		return s.Type + " (recover)"
	case s.Nodes > 0:
		return fmt.Sprintf("%s (%d nodes)", s.Type, s.Nodes)
	case len(s.Images) > 0:
		return fmt.Sprintf("%s (%s)", s.Type, strings.Join(s.Images, ","))
	}
	return s.Type
}

func scenarioDescribeCmd() *cobra.Command {
	return &cobra.Command{Use: "describe ID", Short: "Show a scenario and its clusters", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := client()
		if err != nil {
			return err
		}
		sc, err := cl.GetScenario(args[0])
		if err != nil {
			return err
		}
		return printJSON(sc)
	}}
}

func scenarioStopCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{Use: "stop ID... | --all", Short: "Stop scenarios and revert their clusters", RunE: func(cmd *cobra.Command, args []string) error {
		if all == (len(args) > 0) {
			return errors.New("give scenario IDs or --all")
		}
		cl, err := client()
		if err != nil {
			return err
		}
		ids := args
		if all {
			list, err := cl.ListScenarios()
			if err != nil {
				return err
			}
			for _, sc := range list {
				ids = append(ids, sc.ID)
			}
		}
		for _, id := range ids {
			if err := cl.StopScenario(id); err != nil {
				return err
			}
			fmt.Printf("scenario %s stopped\n", id)
		}
		return nil
	}}
	c.Flags().BoolVar(&all, "all", false, "stop all active scenarios")
	return c
}
