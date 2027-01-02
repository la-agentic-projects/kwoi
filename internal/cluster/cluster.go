// Package cluster manages simulated cluster identities: names, UIDs, credentials,
// configuration and the per-cluster store. Creating a cluster allocates only data structures;
// no goroutines, listeners or processes are started.
package cluster

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation"

	"kwoi.dev/kwoi/internal/lifecycle"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Config is the user-configurable part of a cluster.
type Config struct {
	KubernetesVersion string            `json:"kubernetesVersion,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	Nodes             int               `json:"nodes"`
	// Available=false makes the cluster API answer 503 (simulated outage).
	Available bool `json:"available"`
	// Faults injects API latency, errors and timeouts (nil: none).
	Faults *Faults `json:"faults,omitempty"`
	// Workload injects unreachable nodes and image pull failures (nil: none).
	Workload *WorkloadFaults `json:"workload,omitempty"`
	// LifecycleRules are declarative lifecycle rules (task 20); evaluated in order, the first
	// matching rule of a kind applies. Treated as immutable: replace the slice, never modify it.
	LifecycleRules []lifecycle.Rule `json:"lifecycleRules,omitempty"`
	// SeedProfile names the manifests the cluster contains from the start (applied when it is
	// created, reset or restored; empty: none).
	SeedProfile string `json:"seedProfile,omitempty"`
}

// normalize validates the configuration and drops an empty fault profile.
func (cfg *Config) normalize() error {
	if cfg.Nodes < 0 {
		return errors.New("nodes must be >= 0")
	}
	if err := cfg.Faults.Validate(); err != nil {
		return err
	}
	if cfg.Faults.IsZero() {
		cfg.Faults = nil
	}
	if err := cfg.Workload.Validate(); err != nil {
		return err
	}
	if cfg.Workload.IsZero() {
		cfg.Workload = nil
	}
	if len(cfg.LifecycleRules) == 0 {
		cfg.LifecycleRules = nil
	}
	if _, err := compileRules(cfg.LifecycleRules); err != nil {
		return err
	}
	return nil
}

func copyFaults(f *Faults) *Faults {
	if f == nil {
		return nil
	}
	p := *f
	p.Verbs = append([]string(nil), f.Verbs...)
	return &p
}

// Cluster is one simulated cluster.
type Cluster struct {
	Name      string
	UID       string
	CreatedAt time.Time
	Store     *memory.ClusterStore

	mu     sync.RWMutex
	token  string
	config Config

	// PodIPs is a per-cluster address counter used by the simulation engine.
	PodIPs atomic.Uint32

	view atomic.Pointer[resources.View]
	// customIDs keeps storage IDs of custom resources stable across view rebuilds.
	customMu  sync.Mutex
	customIDs map[schema.GroupResource]resources.ID
	nextID    resources.ID

	// faults is the active fault profile with its PRNG (nil: no faults); faultMu guards the PRNG.
	faults  atomic.Pointer[faultState]
	faultMu sync.Mutex

	// workload is an immutable copy of config.Workload for lock-free reads by the engine.
	workload atomic.Pointer[WorkloadFaults]

	// rules is the compiled form of config.LifecycleRules (nil: none), shared between clusters
	// with identical rules.
	rules atomic.Pointer[lifecycle.Set]

	// extNodes holds the names of nodes simulated by KWOK (nil: none), see SetExternalNode.
	extNodes atomic.Pointer[map[string]struct{}]
	extMu    sync.Mutex
}

// Rules returns the cluster's compiled lifecycle rules (nil: none).
func (c *Cluster) Rules() *lifecycle.Set { return c.rules.Load() }

// Resources returns the cluster's current resource view (base + custom resources).
func (c *Cluster) Resources() *resources.View { return c.view.Load() }

// SetResources replaces the resource view (called by the CRD controller).
func (c *Cluster) SetResources(v *resources.View) { c.view.Store(v) }

// CustomIDs returns a copy of the assigned custom resource storage IDs.
func (c *Cluster) CustomIDs() map[schema.GroupResource]resources.ID {
	c.customMu.Lock()
	defer c.customMu.Unlock()
	out := make(map[schema.GroupResource]resources.ID, len(c.customIDs))
	for k, v := range c.customIDs {
		out[k] = v
	}
	return out
}

// CustomID returns the stable storage ID for a custom resource (group/plural).
func (c *Cluster) CustomID(gr schema.GroupResource) resources.ID {
	c.customMu.Lock()
	defer c.customMu.Unlock()
	if id, ok := c.customIDs[gr]; ok {
		return id
	}
	if c.customIDs == nil {
		c.customIDs = map[schema.GroupResource]resources.ID{}
		c.nextID = resources.ID(c.Resources().Base.Len())
	}
	id := c.nextID
	c.nextID++
	c.customIDs[gr] = id
	return id
}

// Config returns a copy of the configuration.
func (c *Cluster) Config() Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cfg := c.config
	cfg.Labels = copyMap(cfg.Labels)
	cfg.Annotations = copyMap(cfg.Annotations)
	cfg.Faults = copyFaults(cfg.Faults)
	cfg.Workload = copyWorkload(cfg.Workload)
	return cfg
}

// Token returns the bearer token.
func (c *Cluster) Token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

// Authenticate checks a bearer token in constant time.
func (c *Cluster) Authenticate(token string) bool {
	c.mu.RLock()
	t := c.token
	c.mu.RUnlock()
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(token)) == 1
}

// Available reports whether the simulated API is reachable.
func (c *Cluster) Available() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.config.Available
}

func copyMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Hooks connect the registry to the simulation engine.
type Hooks struct {
	// Created is called after a cluster is registered (bootstrap objects, nodes).
	Created func(c *Cluster)
	// Updated is called after a configuration change.
	Updated func(c *Cluster, old Config)
	// Deleted is called after a cluster is removed (drop queued work).
	Deleted func(c *Cluster)
	// StoreHook receives storage events of all clusters.
	StoreHook memory.Hook
	// Persister, if set, returns the external store mirror of a new cluster (etcd profile).
	Persister func(c *Cluster) memory.Persister
	// ValidateConfig, if set, rejects configurations the registry cannot check itself (unknown
	// seed profile).
	ValidateConfig func(cfg Config) error
	// IdentityChanged is called after a cluster was created, reconfigured, deleted or got a
	// new token (persisted cluster identities).
	IdentityChanged func()
}

func (r *Registry) identityChanged() {
	if r.hooks.IdentityChanged != nil {
		r.hooks.IdentityChanged()
	}
}

// Registry holds all clusters.
type Registry struct {
	mu         sync.RWMutex
	clusters   map[string]*Cluster
	base       *resources.Catalog
	storeOpts  memory.Options
	hooks      Hooks
	defaultCfg Config
}

// Errors.
var (
	ErrExists   = errors.New("cluster already exists")
	ErrNotFound = errors.New("cluster not found")
)

// NewRegistry creates a registry serving the base resource catalog.
func NewRegistry(base *resources.Catalog, storeOpts memory.Options, defaults Config, hooks Hooks) *Registry {
	return &Registry{clusters: map[string]*Cluster{}, base: base, storeOpts: storeOpts, hooks: hooks, defaultCfg: defaults}
}

// SetHooks replaces hooks; must be called before clusters are created.
func (r *Registry) SetHooks(h Hooks) { r.hooks = h }

// Defaults returns a copy of the default cluster configuration.
func (r *Registry) Defaults() Config {
	d := r.defaultCfg
	d.Labels = copyMap(d.Labels)
	d.Annotations = copyMap(d.Annotations)
	d.Faults = copyFaults(d.Faults)
	d.Workload = copyWorkload(d.Workload)
	return d
}

// ValidateName checks a cluster name (DNS-1123 label, used in URLs and kubeconfigs).
func ValidateName(name string) error {
	if msgs := validation.IsDNS1123Label(name); len(msgs) > 0 {
		return fmt.Errorf("invalid cluster name %q: %v", name, msgs)
	}
	return nil
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "kwoi-" + hex.EncodeToString(b)
}

// Create registers a new cluster with a fully specified configuration (start from Defaults()).
func (r *Registry) Create(name string, cfg Config) (*Cluster, error) {
	return r.create(name, cfg, "", "", time.Time{})
}

// Recreate registers a cluster again with a previous identity (UID and token), e.g. when a
// removed cluster recovers: clients keep working with their old kubeconfig. Its objects are
// gone, it starts bootstrapped like a new cluster.
func (r *Registry) Recreate(name string, cfg Config, uid, token string) (*Cluster, error) {
	if uid == "" || token == "" {
		return nil, errors.New("recreate needs the previous UID and token")
	}
	return r.create(name, cfg, uid, token, time.Time{})
}

// Restore registers a cluster from a persisted identity (UID, token, creation time) after a
// restart. Like Recreate, it starts without objects, bootstrapped like a new cluster.
func (r *Registry) Restore(name string, cfg Config, uid, token string, created time.Time) (*Cluster, error) {
	if uid == "" || token == "" {
		return nil, errors.New("restore needs the persisted UID and token")
	}
	return r.create(name, cfg, uid, token, created)
}

func (r *Registry) create(name string, cfg Config, uid, token string, created time.Time) (*Cluster, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	if r.hooks.ValidateConfig != nil {
		if err := r.hooks.ValidateConfig(cfg); err != nil {
			return nil, err
		}
	}
	cfg.Labels = copyMap(cfg.Labels)
	cfg.Annotations = copyMap(cfg.Annotations)
	cfg.Faults = copyFaults(cfg.Faults)
	cfg.Workload = copyWorkload(cfg.Workload)
	if uid == "" {
		uid, token = string(uuid.NewUUID()), newToken()
	}
	if created.IsZero() {
		created = time.Now()
	}
	c := &Cluster{Name: name, UID: uid, CreatedAt: created, token: token, config: cfg}
	c.setFaultsLocked(cfg.Faults)
	c.workload.Store(copyWorkload(cfg.Workload))
	rs, _ := compileRules(cfg.LifecycleRules) // validated by normalize
	c.rules.Store(rs)
	c.view.Store(r.base.BaseView())
	c.Store = memory.NewClusterStore(r.base.Len(), r.storeOpts, r.hooks.StoreHook, c)
	if r.hooks.Persister != nil {
		c.Store.SetPersister(r.hooks.Persister(c))
	}
	r.mu.Lock()
	if _, ok := r.clusters[name]; ok {
		r.mu.Unlock()
		return nil, ErrExists
	}
	r.clusters[name] = c
	r.mu.Unlock()
	metrics.Clusters.Inc()
	if r.hooks.Created != nil {
		r.hooks.Created(c)
	}
	r.identityChanged()
	return c, nil
}

// Get returns a cluster by name.
func (r *Registry) Get(name string) (*Cluster, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.clusters[name]
	return c, ok
}

// List returns clusters sorted by name.
func (r *Registry) List() []*Cluster {
	r.mu.RLock()
	out := make([]*Cluster, 0, len(r.clusters))
	for _, c := range r.clusters {
		out = append(out, c)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Len returns the number of clusters.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.clusters)
}

// Update applies fn to a copy of the configuration and stores the result.
func (r *Registry) Update(name string, fn func(*Config) error) (*Cluster, error) {
	c, ok := r.Get(name)
	if !ok {
		return nil, ErrNotFound
	}
	c.mu.Lock()
	old := c.config
	cfg := c.config
	cfg.Labels = copyMap(cfg.Labels)
	cfg.Annotations = copyMap(cfg.Annotations)
	cfg.Faults = copyFaults(cfg.Faults)
	cfg.Workload = copyWorkload(cfg.Workload)
	if err := fn(&cfg); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := cfg.normalize(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if r.hooks.ValidateConfig != nil {
		if err := r.hooks.ValidateConfig(cfg); err != nil {
			c.mu.Unlock()
			return nil, err
		}
	}
	if !reflect.DeepEqual(old.Faults, cfg.Faults) {
		c.setFaultsLocked(cfg.Faults)
	}
	c.config = cfg
	c.workload.Store(copyWorkload(cfg.Workload))
	rs, _ := compileRules(cfg.LifecycleRules)
	c.rules.Store(rs)
	c.mu.Unlock()
	if old.Available && !cfg.Available {
		c.Store.TerminateWatches("cluster_unavailable")
	} else if cfg.Faults.hasWatchFaults() && !reflect.DeepEqual(old.Faults, cfg.Faults) {
		// Watch faults are decided when a watch starts: restart open watches so they apply now.
		c.Store.TerminateWatches("fault_profile")
	}
	if r.hooks.Updated != nil {
		r.hooks.Updated(c, old)
	}
	r.identityChanged()
	return c, nil
}

// RotateToken replaces the cluster credential.
func (r *Registry) RotateToken(name string) (*Cluster, error) {
	c, ok := r.Get(name)
	if !ok {
		return nil, ErrNotFound
	}
	c.mu.Lock()
	c.token = newToken()
	c.mu.Unlock()
	r.identityChanged()
	return c, nil
}

// Delete removes a cluster and releases its objects, watchers and credentials.
func (r *Registry) Delete(name string) error {
	r.mu.Lock()
	c, ok := r.clusters[name]
	if ok {
		delete(r.clusters, name)
	}
	r.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
	c.Store.Close()
	metrics.Clusters.Dec()
	if r.hooks.Deleted != nil {
		r.hooks.Deleted(c)
	}
	r.identityChanged()
	return nil
}

// Reset removes all objects of a cluster and re-runs bootstrap.
func (r *Registry) Reset(name string) error {
	c, ok := r.Get(name)
	if !ok {
		return ErrNotFound
	}
	c.Store.Reset()
	c.view.Store(r.base.BaseView())
	if r.hooks.Created != nil {
		r.hooks.Created(c)
	}
	return nil
}

// CompactAll drops expired watch history in all clusters. Called by one shared sweeper.
func (r *Registry) CompactAll(now time.Time) {
	for _, c := range r.List() {
		c.Store.Compact(now)
	}
}

// ClusterName returns the cluster name (used by the registry for deterministic naming).
func (c *Cluster) ClusterName() string { return c.Name }
