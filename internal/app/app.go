// Package app wires the API server, cluster registry, storage and simulation engine into a
// running simulator. It is used by `kwoi serve` and by integration tests.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/config"
	"kwoi.dev/kwoi/internal/etcdstore"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/scenario"
	"kwoi.dev/kwoi/internal/simulation"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Config configures the simulator.
type Config struct {
	API        apiserver.Options
	Simulation simulation.Config
	Store      memory.Options
	// Etcd enables the etcd storage profile (binaries built with -tags etcd).
	Etcd            etcdstore.Config
	ClusterDefaults cluster.Config
	// CompactInterval is the period of the shared watch-history sweeper.
	CompactInterval time.Duration
	// SeedProfiles maps profile names to manifest files or directories (see
	// simulation.LoadSeedProfile); clusters reference them by cluster.Config.SeedProfile.
	SeedProfiles map[string][]string
	// PersistClusters keeps cluster identities (name, UID, token, configuration) in
	// <API.DataDir>/clusters.json and restores them at startup. Needs API.DataDir.
	PersistClusters bool
}

// DefaultConfig returns defaults.
func DefaultConfig() Config {
	return Config{
		API:             apiserver.Options{Listen: ":6443"},
		Simulation:      simulation.DefaultConfig(),
		Store:           memory.DefaultOptions(),
		ClusterDefaults: cluster.Config{Nodes: 3, Available: true},
		CompactInterval: 30 * time.Second,
		PersistClusters: true,
		Etcd:            etcdstore.Config{Prefix: "/kwoi", CompactionInterval: 5 * time.Minute, Watch: true},
	}
}

// ApplySimulation overlays a Simulation document onto the configuration.
func (c *Config) ApplySimulation(s *config.Simulation) {
	c.Simulation.Seed = s.Spec.Seed
	if s.Spec.Topology.NodesPerCluster != nil {
		c.ClusterDefaults.Nodes = *s.Spec.Topology.NodesPerCluster
	}
	if s.Spec.Clusters.KubernetesVersion != "" {
		c.ClusterDefaults.KubernetesVersion = s.Spec.Clusters.KubernetesVersion
	}
	if s.Spec.Clusters.Labels != nil {
		c.ClusterDefaults.Labels = s.Spec.Clusters.Labels
	}
	if s.Spec.Clusters.Workload != nil {
		c.ClusterDefaults.Workload = s.Spec.Clusters.Workload
	}
	if s.Spec.Clusters.LifecycleRules != nil {
		c.ClusterDefaults.LifecycleRules = s.Spec.Clusters.LifecycleRules
	}
	if len(s.Spec.SeedProfiles) > 0 && c.SeedProfiles == nil {
		c.SeedProfiles = map[string][]string{}
	}
	for name, paths := range s.Spec.SeedProfiles {
		c.SeedProfiles[name] = paths
	}
	if s.Spec.Clusters.SeedProfile != "" {
		c.ClusterDefaults.SeedProfile = s.Spec.Clusters.SeedProfile
	}
	sim := s.Spec.Simulation
	if sim.Workers > 0 {
		c.Simulation.Workers = sim.Workers
	}
	if sim.SchedulingDelay != nil {
		c.Simulation.SchedulingDelay = sim.SchedulingDelay.Duration
	}
	if sim.PodStartupDelay != nil {
		c.Simulation.PodStartupDelay = sim.PodStartupDelay.Duration
	}
	if sim.ReadinessDelay != nil {
		c.Simulation.ReadinessDelay = sim.ReadinessDelay.Duration
	}
	if sim.TerminationDelay != nil {
		c.Simulation.TerminationDelay = sim.TerminationDelay.Duration
	}
	if sim.JobPodDuration != nil {
		c.Simulation.JobPodDuration = sim.JobPodDuration.Duration
	}
	c.Simulation.PodFailureRate = sim.PodFailureRate
	if sim.PersistentVolumes != nil {
		c.Simulation.PersistentVolumes = *sim.PersistentVolumes
	}
	if sim.DefaultTolerationSeconds != nil {
		c.Simulation.DefaultTolerationSeconds = *sim.DefaultTolerationSeconds
	}
}

// App is a running simulator.
type App struct {
	Server   *apiserver.Server
	Engine   *simulation.Engine
	Clusters *cluster.Registry
	// Scenarios holds active failure/latency scenarios (in memory: a restart ends them).
	Scenarios *scenario.Manager
	Catalog   *resources.Catalog
	cancel    context.CancelFunc
	log       *slog.Logger
	etcd      *etcdstore.Backend
	etcdCfg   etcdstore.Config
	ids       *identityStore
	// Restored is the number of clusters restored from persisted identities at startup.
	Restored int
}

// EtcdConfig returns the etcd storage profile configuration (zero if disabled).
func (a *App) EtcdConfig() etcdstore.Config { return a.etcdCfg }

// Start builds and starts the simulator.
func Start(cfg Config, log *slog.Logger) (*App, error) {
	if log == nil {
		log = slog.Default()
	}
	if err := storage.SetCompression(cfg.Store.Compress); err != nil {
		return nil, err
	}
	cat := resources.DefaultCatalog()
	reg := registry.New(cat)
	reg.Seed = cfg.Simulation.Seed
	reg.NotReadyTolerationSeconds = cfg.Simulation.DefaultTolerationSeconds
	reg.UnreachableTolerationSeconds = cfg.Simulation.DefaultTolerationSeconds
	eng := simulation.New(cfg.Simulation, reg, log)
	profiles, err := loadSeedProfiles(cfg.SeedProfiles)
	if err != nil {
		return nil, err
	}
	eng.SetSeedProfiles(profiles)
	hooks := eng.ClusterHooks()
	var etcd *etcdstore.Backend
	if cfg.Etcd.Enabled() {
		cfg.Etcd.Log = log
		var err error
		if etcd, err = etcdstore.Open(cfg.Etcd); err != nil {
			return nil, err
		}
		hooks.Persister = etcd.ForCluster
		log.Info("etcd storage profile", "endpoints", cfg.Etcd.Endpoints, "prefix", cfg.Etcd.Prefix)
	}
	var ids *identityStore
	if cfg.PersistClusters && cfg.API.DataDir != "" {
		if err := os.MkdirAll(cfg.API.DataDir, 0o700); err != nil {
			return nil, err
		}
		ids = newIdentityStore(cfg.API.DataDir, log)
		hooks.IdentityChanged = ids.changed
	}
	clusters := cluster.NewRegistry(cat, cfg.Store, cfg.ClusterDefaults, hooks)
	cfg.API.Logger = log
	closeEtcd := func() {
		if etcd != nil {
			_ = etcd.Close()
		}
	}
	srv, err := apiserver.New(cfg.API, cat, reg, clusters)
	if err != nil {
		closeEtcd()
		return nil, err
	}
	simulation.RootCA = string(srv.CA.CertPEM)
	srv.Engine = eng
	scenarios := scenario.NewManager(clusters, log)
	scenarios.SetChurner(eng)
	srv.Scenarios = scenarios
	ctx, cancel := context.WithCancel(context.Background())
	eng.Start(ctx)
	for _, p := range profiles {
		if err := checkSeedProfile(cat, cfg.Store, eng, p); err != nil {
			cancel()
			eng.Wait()
			closeEtcd()
			return nil, err
		}
		log.Info("seed profile loaded", "profile", p.Name, "objects", p.Len())
	}
	restored := 0
	if ids != nil {
		ids.clusters, ids.scenarios = clusters, scenarios
		if restored, err = ids.restore(); err != nil {
			cancel()
			eng.Wait()
			closeEtcd()
			return nil, err
		}
		if restored > 0 {
			log.Info("cluster identities restored", "count", restored, "path", ids.path)
		}
		go ids.run(ctx, time.Second)
	}
	if err := srv.Start(); err != nil {
		cancel()
		closeEtcd()
		return nil, err
	}
	a := &App{Server: srv, Engine: eng, Clusters: clusters, Scenarios: scenarios, Catalog: cat, cancel: cancel, log: log, etcd: etcd, ids: ids, Restored: restored}
	if etcd != nil {
		a.etcdCfg = cfg.Etcd
	}
	metrics.WatchQueuedFunc = func() int {
		n := 0
		for _, c := range clusters.List() {
			n += c.Store.PendingWatchEvents()
		}
		return n
	}
	if cfg.CompactInterval > 0 {
		go a.sweep(ctx, cfg.CompactInterval)
	}
	return a, nil
}

func (a *App) sweep(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			a.Clusters.CompactAll(now)
		}
	}
}

// Stop shuts the simulator down.
func (a *App) Stop(ctx context.Context) error {
	a.Scenarios.Close()
	err := a.Server.Shutdown(ctx)
	a.cancel()
	a.Engine.Wait()
	if a.ids != nil {
		<-a.ids.done
		err = errors.Join(err, a.ids.flush())
	}
	if a.etcd != nil {
		err = errors.Join(err, a.etcd.Close())
	}
	return err
}

// AdminFile is the content of <data-dir>/admin.json used by the CLI.
type AdminFile struct {
	Server string `json:"server"`
	CAData []byte `json:"caData"`
	Token  string `json:"token"`
	// PID of the `kwoi serve` process that wrote the file.
	PID int `json:"pid,omitempty"`
	// UI is the address of the read-only web UI (kwoi serve --ui), empty without it.
	UI string `json:"ui,omitempty"`
}

// WriteAdminFile stores admin credentials for the CLI.
func (a *App) WriteAdminFile(dir string) (string, error) {
	return a.WriteAdminFileUI(dir, "")
}

// WriteAdminFileUI stores admin credentials and the web UI address for the CLI.
func (a *App) WriteAdminFileUI(dir, ui string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(AdminFile{Server: a.Server.URL(), CAData: a.Server.CA.CertPEM, Token: a.Server.AdminToken(), PID: os.Getpid(), UI: ui}, "", "  ")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "admin.json")
	return p, os.WriteFile(p, b, 0o600)
}

// RemoveAdminFile deletes <dir>/admin.json if this process wrote it (another server may have
// replaced it since).
func RemoveAdminFile(dir string) {
	p := filepath.Join(dir, "admin.json")
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var f AdminFile
	if json.Unmarshal(b, &f) == nil && f.PID == os.Getpid() {
		_ = os.Remove(p)
	}
}

func loadSeedProfiles(specs map[string][]string) (map[string]*simulation.SeedProfile, error) {
	out := make(map[string]*simulation.SeedProfile, len(specs))
	for name, paths := range specs {
		p, err := simulation.LoadSeedProfile(name, paths)
		if err != nil {
			return nil, err
		}
		out[name] = p
	}
	return out, nil
}

// checkSeedProfile applies a profile to a throwaway cluster so a broken profile (unserved
// kinds, invalid objects) stops the server at startup instead of failing in every cluster.
func checkSeedProfile(cat *resources.Catalog, store memory.Options, eng *simulation.Engine, p *simulation.SeedProfile) error {
	tmp := cluster.NewRegistry(cat, store, cluster.Config{Available: true}, eng.ClusterHooks())
	c, err := tmp.Create("kwoi-seed-check", cluster.Config{Available: true})
	if err != nil {
		return err
	}
	defer func() { _ = tmp.Delete(c.Name) }()
	if _, err := eng.ApplySeed(c, p); err != nil {
		return fmt.Errorf("seed profile %s: %w", p.Name, err)
	}
	return nil
}
