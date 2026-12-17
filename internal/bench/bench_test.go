package bench

import "testing"

func TestParseCPUTime(t *testing.T) {
	cases := map[string]float64{"0:01.50": 1.5, "1:02.00": 62, "01:00:00": 3600, "2-00:00:01": 2*86400 + 1}
	for in, want := range cases {
		if got := parseCPUTime(in); got != want {
			t.Errorf("%s: got %v want %v", in, got, want)
		}
	}
}

func TestWorkloadsDistribution(t *testing.T) {
	r := &Runner{opts: Options{Clusters: 3, Workloads: 7}}
	total := 0
	for c := 0; c < 3; c++ {
		total += len(r.workloadsFor(c))
	}
	if total != 7 || len(r.workloadsFor(0)) != 3 || len(r.workloadsFor(2)) != 2 {
		t.Fatalf("distribution: %d %v %v", total, r.workloadsFor(0), r.workloadsFor(2))
	}
}
