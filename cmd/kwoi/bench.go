package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"kwoi.dev/kwoi/internal/bench"
)

// scenarios are the benchmark matrix of SPECIFICATION §19 plus independent-scaling variants.
var scenarios = map[string][2]int{
	"smoke": {1, 5}, "small": {10, 50}, "baseline": {100, 500}, "medium": {500, 2500},
	"initial": {1000, 5000}, "large": {5000, 25000}, "extended": {10000, 50000}, "primary": {15000, 75000},
	// Independent variation of cluster count and workload count.
	"empty-1000": {1000, 0}, "dense-1000": {1000, 25000}, "wide-5000": {5000, 5000}, "empty-15000": {15000, 0},
}

func benchCmd() *cobra.Command {
	o := bench.Options{}
	var out string
	c := &cobra.Command{
		Use:   "bench",
		Short: "Run a simulator-only benchmark against a running `kwoi serve` (load generator)",
		Long: "Scenarios: smoke, small, baseline, medium, initial, large, extended, primary, empty-1000,\n" +
			"dense-1000, wide-5000, empty-15000. --clusters/--workloads override the scenario.\n" +
			"Pass --server-pid to sample the server's RSS and CPU via ps(1).",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if sc, ok := scenarios[o.Scenario]; ok {
				if !cmd.Flags().Changed("clusters") {
					o.Clusters = sc[0]
				}
				if !cmd.Flags().Changed("workloads") {
					o.Workloads = sc[1]
				}
			} else if o.Scenario != "custom" {
				return fmt.Errorf("unknown scenario %q", o.Scenario)
			}
			if o.Clusters <= 0 {
				return fmt.Errorf("--clusters must be > 0")
			}
			if !cmd.Flags().Changed("watch-clusters") {
				o.WatchClusters = min(o.Clusters, 1000)
			}
			cl, err := client()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, time.Now().Format("15:04:05 ")+f+"\n", a...) }
			res := bench.New(o, cl, logf).Run(ctx)
			if out != "" {
				if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
					return err
				}
				if err := res.WriteJSON(out); err != nil {
					return err
				}
				if err := os.WriteFile(out[:len(out)-len(filepath.Ext(out))]+".md", []byte(res.Markdown()), 0o644); err != nil {
					return err
				}
			}
			fmt.Print(res.Markdown())
			if !res.Success {
				return fmt.Errorf("benchmark failed: %s", res.Failure)
			}
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&o.Scenario, "scenario", "smoke", "scenario name or 'custom'")
	f.IntVar(&o.Clusters, "clusters", 0, "number of clusters")
	f.IntVar(&o.Workloads, "workloads", 0, "total application workloads (Deployment+Service+ConfigMap)")
	f.IntVar(&o.Replicas, "replicas", 3, "replicas per workload")
	f.IntVar(&o.NodesPerCluster, "nodes-per-cluster", 3, "nodes per cluster")
	f.IntVar(&o.Concurrency, "concurrency", 64, "client concurrency")
	f.DurationVar(&o.ReadDuration, "read-duration", 10*time.Second, "duration of the GET/LIST phase (0 disables)")
	f.IntVar(&o.WatchClusters, "watch-clusters", 0, "clusters with an open Deployment watch (default min(clusters,1000))")
	f.DurationVar(&o.IdleDuration, "idle-duration", 10*time.Second, "steady-state idle CPU measurement (needs --server-pid)")
	f.DurationVar(&o.SteadyWait, "steady-wait", 0, "wait before the steady-state sample (use > watch history TTL, e.g. 90s)")
	f.DurationVar(&o.Timeout, "timeout", 30*time.Minute, "readiness timeout")
	f.BoolVar(&o.Cleanup, "cleanup", true, "delete benchmark clusters at the end")
	f.StringVar(&o.Prefix, "prefix", "bench", "cluster name prefix")
	f.IntVar(&o.ServerPID, "server-pid", 0, "PID of the kwoi serve process for RSS/CPU sampling")
	f.StringVarP(&out, "output", "o", "", "write JSON result (and .md next to it)")
	return c
}
