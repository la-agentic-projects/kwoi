package config

import (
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
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}
