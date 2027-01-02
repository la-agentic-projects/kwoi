// Package config defines the declarative Simulation configuration file (SPECIFICATION §16).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/lifecycle"
)

const (
	APIVersion = "simulation.kwoi.dev/v1alpha1"
	Kind       = "Simulation"
)

// Duration accepts Go duration strings ("500ms").
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	s := string(b)
	if len(s) >= 2 && s[0] == '"' {
		s = s[1 : len(s)-1]
	}
	if s == "" || s == "null" {
		d.Duration = 0
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return []byte(`"` + d.String() + `"`), nil }

// Simulation is the top-level configuration document.
type Simulation struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       Spec     `json:"spec"`
}

type Metadata struct {
	Name string `json:"name"`
}

type Spec struct {
	Seed       int64          `json:"seed"`
	Clusters   ClustersSpec   `json:"clusters"`
	Topology   TopologySpec   `json:"topology"`
	Storage    StorageSpec    `json:"storage"`
	Simulation SimulationSpec `json:"simulation"`
	Metrics    MetricsSpec    `json:"metrics"`
	// SeedProfiles maps a profile name to manifest files or directories (relative paths are
	// relative to the configuration file); clusters use one with clusters.seedProfile.
	SeedProfiles map[string][]string `json:"seedProfiles,omitempty"`
}

type ClustersSpec struct {
	Replicas          int               `json:"replicas"`
	NamePrefix        string            `json:"namePrefix"`
	KubernetesVersion string            `json:"kubernetesVersion,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	// Workload faults of every cluster (task 17): notReadyNodes, failingImages,
	// imagePullFailureRate, seed.
	Workload *cluster.WorkloadFaults `json:"workload,omitempty"`
	// LifecycleRules of every cluster (task 20): [{name, resourceRef, selector, delay, next}].
	LifecycleRules []lifecycle.Rule `json:"lifecycleRules,omitempty"`
	// SeedProfile of every cluster (a key of spec.seedProfiles or of kwoi serve --seed-profile).
	SeedProfile string `json:"seedProfile,omitempty"`
}

type TopologySpec struct {
	NodesPerCluster *int `json:"nodesPerCluster,omitempty"`
}

type StorageSpec struct {
	Backend string `json:"backend"`
}

type SimulationSpec struct {
	Workers          int       `json:"workers,omitempty"`
	SchedulingDelay  *Duration `json:"schedulingDelay,omitempty"`
	PodStartupDelay  *Duration `json:"podStartupDelay,omitempty"`
	ReadinessDelay   *Duration `json:"readinessDelay,omitempty"`
	TerminationDelay *Duration `json:"terminationDelay,omitempty"`
	// JobPodDuration is how long a pod of a Job runs before it succeeds (default 1s).
	JobPodDuration *Duration `json:"jobPodDuration,omitempty"`
	PodFailureRate float64   `json:"podFailureRate,omitempty"`
	// PersistentVolumes creates a PersistentVolume for every bound claim (default true).
	PersistentVolumes *bool `json:"persistentVolumes,omitempty"`
	// DefaultTolerationSeconds is added to new pods for the not-ready/unreachable NoExecute
	// taints (kube-apiserver default 300): how long pods stay on an unreachable node.
	DefaultTolerationSeconds *int64 `json:"defaultTolerationSeconds,omitempty"`
}

type MetricsSpec struct {
	Enabled bool `json:"enabled"`
}

// Load reads and validates a configuration file.
func Load(path string) (*Simulation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := Parse(b)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	for name, paths := range s.Spec.SeedProfiles {
		for i, p := range paths {
			if !filepath.IsAbs(p) {
				paths[i] = filepath.Join(dir, p)
			}
		}
		s.Spec.SeedProfiles[name] = paths
	}
	return s, nil
}

// Parse decodes and validates a configuration document (unknown fields are rejected).
func Parse(b []byte) (*Simulation, error) {
	s := &Simulation{}
	if err := yaml.UnmarshalStrict(b, s); err != nil {
		return nil, fmt.Errorf("invalid simulation config: %w", err)
	}
	if s.Spec.Clusters.NamePrefix == "" {
		s.Spec.Clusters.NamePrefix = "cluster"
	}
	if s.Spec.Storage.Backend == "" {
		s.Spec.Storage.Backend = "memory"
	}
	return s, s.Validate()
}

// Validate checks the configuration before a simulation starts.
func (s *Simulation) Validate() error {
	var errs []string
	if s.APIVersion != APIVersion {
		errs = append(errs, fmt.Sprintf("apiVersion must be %s", APIVersion))
	}
	if s.Kind != Kind {
		errs = append(errs, fmt.Sprintf("kind must be %s", Kind))
	}
	c := s.Spec.Clusters
	if c.Replicas < 0 {
		errs = append(errs, "spec.clusters.replicas must be >= 0")
	}
	for _, m := range validation.IsDNS1123Label(c.NamePrefix + "-00000") {
		errs = append(errs, "spec.clusters.namePrefix: "+m)
	}
	if n := s.Spec.Topology.NodesPerCluster; n != nil && *n < 0 {
		errs = append(errs, "spec.topology.nodesPerCluster must be >= 0")
	}
	if s.Spec.Storage.Backend != "memory" {
		errs = append(errs, fmt.Sprintf("spec.storage.backend %q is not supported (only \"memory\")", s.Spec.Storage.Backend))
	}
	sim := s.Spec.Simulation
	for name, d := range map[string]*Duration{"schedulingDelay": sim.SchedulingDelay, "podStartupDelay": sim.PodStartupDelay, "readinessDelay": sim.ReadinessDelay, "terminationDelay": sim.TerminationDelay, "jobPodDuration": sim.JobPodDuration} {
		if d != nil && d.Duration < 0 {
			errs = append(errs, "spec.simulation."+name+" must be >= 0")
		}
	}
	if sim.PodFailureRate < 0 || sim.PodFailureRate > 1 {
		errs = append(errs, "spec.simulation.podFailureRate must be within [0,1]")
	}
	if sim.Workers < 0 {
		errs = append(errs, "spec.simulation.workers must be >= 0")
	}
	if t := sim.DefaultTolerationSeconds; t != nil && *t < 0 {
		errs = append(errs, "spec.simulation.defaultTolerationSeconds must be >= 0")
	}
	if err := c.Workload.Validate(); err != nil {
		errs = append(errs, "spec.clusters."+err.Error())
	}
	if _, err := lifecycle.Compile(c.LifecycleRules); err != nil {
		errs = append(errs, "spec.clusters.lifecycleRules: "+err.Error())
	}
	for name, paths := range s.Spec.SeedProfiles {
		for _, m := range validation.IsDNS1123Label(name) {
			errs = append(errs, "spec.seedProfiles."+name+": "+m)
		}
		if len(paths) == 0 {
			errs = append(errs, "spec.seedProfiles."+name+": at least one path")
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid simulation config: %v", errs)
	}
	return nil
}
