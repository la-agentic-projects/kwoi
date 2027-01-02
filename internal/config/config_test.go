package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const valid = `apiVersion: simulation.kwoi.dev/v1alpha1
kind: Simulation
metadata: {name: t}
spec:
  seed: 42
  clusters: {replicas: 10, namePrefix: edge, kubernetesVersion: v1.34.0}
  topology: {nodesPerCluster: 3}
  storage: {backend: memory}
  simulation: {schedulingDelay: 100ms, podStartupDelay: 500ms, readinessDelay: 200ms}
  metrics: {enabled: true}
`

func TestParseValid(t *testing.T) {
	s, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if s.Spec.Seed != 42 || s.Spec.Clusters.Replicas != 10 || *s.Spec.Topology.NodesPerCluster != 3 || s.Spec.Simulation.PodStartupDelay.Duration != 500*time.Millisecond {
		t.Fatalf("%+v", s.Spec)
	}
}

func TestParseInvalid(t *testing.T) {
	cases := map[string]string{
		"backend":  strings.Replace(valid, "backend: memory", "backend: etcd", 1),
		"prefix":   strings.Replace(valid, "namePrefix: edge", "namePrefix: Edge_", 1),
		"negative": strings.Replace(valid, "replicas: 10", "replicas: -1", 1),
		"unknown":  strings.Replace(valid, "seed: 42", "seed: 42\n  bogus: 1", 1),
		"kind":     strings.Replace(valid, "kind: Simulation", "kind: Other", 1),
		"duration": strings.Replace(valid, "schedulingDelay: 100ms", "schedulingDelay: soon", 1),
		"workload": strings.Replace(valid, "kubernetesVersion: v1.34.0}", "kubernetesVersion: v1.34.0, workload: {imagePullFailureRate: 2}}", 1),
		"tolerate": strings.Replace(valid, "readinessDelay: 200ms}", "readinessDelay: 200ms, defaultTolerationSeconds: -1}", 1),
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestParseWorkloadFaults(t *testing.T) {
	doc := strings.Replace(valid, "kubernetesVersion: v1.34.0}",
		"kubernetesVersion: v1.34.0, workload: {notReadyNodes: 1, failingImages: ['nginx:1.99']}}", 1)
	doc = strings.Replace(doc, "readinessDelay: 200ms}", "readinessDelay: 200ms, defaultTolerationSeconds: 30}", 1)
	s, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	w := s.Spec.Clusters.Workload
	if w == nil || w.NotReadyNodes != 1 || !w.ImageFails("nginx:1.99") || *s.Spec.Simulation.DefaultTolerationSeconds != 30 {
		t.Fatalf("%+v %+v", w, s.Spec.Simulation)
	}
}

func TestLifecycleRulesInSimulation(t *testing.T) {
	doc := `apiVersion: simulation.kwoi.dev/v1alpha1
kind: Simulation
metadata: {name: t}
spec:
  clusters:
    replicas: 1
    lifecycleRules:
    - name: widget-ready
      resourceRef: {apiGroup: example.com/v1, kind: Widget}
      delay: {durationMilliseconds: 500}
      next: {statusTemplate: "phase: Ready"}
`
	s, err := Parse([]byte(doc))
	if err != nil || len(s.Spec.Clusters.LifecycleRules) != 1 || s.Spec.Clusters.LifecycleRules[0].ResourceRef.Kind != "Widget" {
		t.Fatalf("%v %+v", err, s.Spec.Clusters.LifecycleRules)
	}
	if _, err := Parse([]byte(strings.Replace(doc, `next: {statusTemplate: "phase: Ready"}`, `next: {}`, 1))); err == nil || !strings.Contains(err.Error(), "lifecycleRules") {
		t.Fatalf("invalid rule accepted: %v", err)
	}
}

func TestSeedProfilesRelativeToFile(t *testing.T) {
	dir := t.TempDir()
	doc := strings.Replace(valid, "  metrics: {enabled: true}\n", "  metrics: {enabled: true}\n  seedProfiles: {realistic: [profiles/realistic, /abs/extra.yaml]}\n", 1)
	doc = strings.Replace(doc, "kubernetesVersion: v1.34.0}", "kubernetesVersion: v1.34.0, seedProfile: realistic}", 1)
	p := filepath.Join(dir, "sim.yaml")
	if err := os.WriteFile(p, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	got := s.Spec.SeedProfiles["realistic"]
	if len(got) != 2 || got[0] != filepath.Join(dir, "profiles/realistic") || got[1] != "/abs/extra.yaml" || s.Spec.Clusters.SeedProfile != "realistic" {
		t.Fatalf("%v %q", got, s.Spec.Clusters.SeedProfile)
	}
	if _, err := Parse([]byte(strings.Replace(doc, "realistic: [", "Bad_Name: [", 1))); err == nil {
		t.Error("invalid profile name accepted")
	}
}
