package config

import "testing"

func TestExampleSimulationLoads(t *testing.T) {
	s, err := Load("../../examples/simulation.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if d := s.Spec.Simulation.JobPodDuration; d == nil || d.Seconds() != 1 {
		t.Fatalf("jobPodDuration: %v", d)
	}
}
