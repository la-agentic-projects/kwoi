package ui

import (
	"testing"
)

func TestBuildMap(t *testing.T) {
	mk := func(statuses ...string) []*clusterState {
		out := make([]*clusterState, len(statuses))
		for i, s := range statuses {
			out[i] = &clusterState{status: s}
		}
		return out
	}
	if m := buildMap(nil); len(m.Cells) != 0 {
		t.Fatalf("empty fleet: %+v", m)
	}
	m := buildMap(mk(StatusHealthy, StatusOutage, StatusHealthy))
	if m.ClustersPerCell != 1 || len(m.Cells) != 3 || m.Cells[1] != StatusOutage {
		t.Fatalf("small fleet: %+v", m)
	}
	// 1,000 clusters: 400 cells of 2-3 clusters; the worst status of a cell wins.
	states := make([]string, 1000)
	for i := range states {
		states[i] = StatusHealthy
	}
	states[0], states[1] = StatusDegraded, StatusScenario
	states[999] = StatusFaults
	m = buildMap(mk(states...))
	if len(m.Cells) != MapCells || m.ClustersPerCell != 3 {
		t.Fatalf("cells %d, per cell %d", len(m.Cells), m.ClustersPerCell)
	}
	if m.Cells[0] != StatusScenario || m.Cells[MapCells-1] != StatusFaults || m.Cells[1] != StatusHealthy {
		t.Fatalf("worst state per cell: %v … %v", m.Cells[:2], m.Cells[MapCells-1])
	}
	if m.Share[0] != 100 || m.Share[1] != 0 || m.Share[MapCells-1] != 34 {
		t.Fatalf("share: %d %d %d", m.Share[0], m.Share[1], m.Share[MapCells-1])
	}
}

func TestLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1:6480": true, "localhost:6480": true, "[::1]:6480": true, "localhost": true,
		"evil.example:6480": false, "10.0.0.1:6480": false, "127.0.0.1.nip.io:6480": false,
	} {
		if got := loopbackHost(host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
}
