package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kwoi.dev/kwoi/internal/apiserver"
)

// FluxStageResult is written to docs/benchmarks/results for each Flux scale stage.
type FluxStageResult struct {
	Stage              int                `json:"stage"`
	Clusters           int                `json:"clusters"`
	Kustomizations     int                `json:"kustomizations"`
	FluxVersion        string             `json:"fluxVersion"`
	KustomizeArgs      []string           `json:"kustomizeControllerArgs"`
	Started            time.Time          `json:"started"`
	RegisterSeconds    float64            `json:"registerSeconds"`
	AllReadySeconds    float64            `json:"allReadySeconds"`
	Ready              int                `json:"ready"`
	NotReady           int                `json:"notReady"`
	Timeline           []string           `json:"timeline"`
	SimulatorStats     *apiserver.Stats   `json:"simulatorStats"`
	ContainerUsage     map[string]Usage   `json:"containerUsage"`
	FluxTotalMiB       float64            `json:"fluxTotalMiB"`
	SimulatorRequests  map[string]float64 `json:"simulatorRequests"`
	Success            bool               `json:"success"`
	FirstNotReadyCause string             `json:"firstNotReadyCause,omitempty"`
}

var fluxStages = map[int]int{1: 1, 2: 10, 3: 100, 4: 1000}

func fluxControllerInfo() (version string, args []string) {
	d, err := mgmt.AppsV1().Deployments(fluxNS).Get(ctx, "kustomize-controller", metav1.GetOptions{})
	if err != nil || len(d.Spec.Template.Spec.Containers) == 0 {
		return "", nil
	}
	c := d.Spec.Template.Spec.Containers[0]
	if i := strings.LastIndex(c.Image, ":"); i > 0 {
		version = "kustomize-controller " + c.Image[i+1:]
	}
	return version, c.Args
}

// TestFluxScale runs Flux scale stage KWOI_E2E_STAGE (1: 1, 2: 10, 3: 100, 4: 1,000 clusters):
// one remote Kustomization (./flux/app-0, wait: true) per simulated cluster; waits until Flux
// reports every Kustomization Ready and records timings and resource usage.
func TestFluxScale(tt *testing.T) {
	setup(tt)
	fluxInstalled(tt)
	stage := 1
	if s := os.Getenv("KWOI_E2E_STAGE"); s != "" {
		stage, _ = strconv.Atoi(s)
	}
	clusters, ok := fluxStages[stage]
	if !ok {
		tt.Fatalf("unknown stage %d", stage)
	}
	prefix := fmt.Sprintf("fx%d", stage)
	sel := "kwoi.dev/flux-scale"
	lbl := map[string]any{sel: prefix}
	ver, args := fluxControllerInfo()
	res := &FluxStageResult{Stage: stage, Clusters: clusters, Kustomizations: clusters, FluxVersion: ver, KustomizeArgs: args, Started: time.Now().UTC()}

	deleteFluxObjects(tt, sel)
	for s := range fluxStages {
		_, _ = admin.DeleteClusters(false, fmt.Sprintf("fx%d-", s))
	}
	applyGitRepository(tt)
	syncSource(tt)

	start := time.Now()
	avail := true
	if _, err := admin.BulkCreate(apiserver.BulkCreate{Prefix: prefix, Count: clusters, Spec: apiserver.ClusterSpec{Available: &avail}}); err != nil {
		tt.Fatal(err)
	}
	creds, err := admin.AllCredentials(prefix + "-")
	if err != nil || len(creds) != clusters {
		tt.Fatalf("credentials: %v %d", err, len(creds))
	}
	parallel(creds, 32, func(cr apiserver.Credentials) {
		secret := fluxKubeconfigSecret(tt, cr, lbl)
		applyKustomization(tt, cr.Name+"-app-0", fluxKsOpts{path: "./flux/app-0", secret: secret, labels: lbl, timeout: "5m"})
	})
	res.RegisterSeconds = time.Since(start).Seconds()
	tt.Logf("registered %d clusters and Kustomizations in %.1fs", clusters, res.RegisterSeconds)

	timeout := time.Duration(10+clusters/10) * time.Minute
	for time.Since(start) < timeout {
		l, err := mgmtDyn.Resource(kustomizationGVR).Namespace(fluxNS).List(ctx, metav1.ListOptions{LabelSelector: sel + "=" + prefix})
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		ready, cause := 0, ""
		for _, it := range l.Items {
			conds, _, _ := unstructured.NestedSlice(it.Object, "status", "conditions")
			isReady := false
			for _, c := range conds {
				m := c.(map[string]any)
				if m["type"] == "Ready" {
					isReady = m["status"] == "True"
					if !isReady && cause == "" && m["status"] == "False" {
						cause = fmt.Sprintf("%s: %v %v", it.GetName(), m["reason"], m["message"])
					}
				}
			}
			if isReady {
				ready++
			}
		}
		res.Ready, res.NotReady, res.FirstNotReadyCause = ready, clusters-ready, cause
		line := fmt.Sprintf("%s ready=%d/%d", time.Since(start).Round(time.Second), ready, clusters)
		res.Timeline = append(res.Timeline, line)
		tt.Log(line)
		if ready == clusters {
			res.AllReadySeconds = time.Since(start).Seconds()
			break
		}
		time.Sleep(10 * time.Second)
	}

	res.SimulatorStats, _ = admin.Stats(true)
	res.ContainerUsage = containerUsage(tt)
	for k, v := range res.ContainerUsage {
		if strings.HasPrefix(k, fluxNS+"/") {
			res.FluxTotalMiB += v.WorkingSetMiB
		}
	}
	res.SimulatorRequests = simulatorRequests()
	res.Success = res.AllReadySeconds > 0
	dir := os.Getenv("KWOI_E2E_RESULTS")
	if dir == "" {
		dir = "../../docs/benchmarks/results"
	}
	_ = os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, fmt.Sprintf("%s-flux-stage%d.json", res.Started.Format("20060102T150405Z"), stage))
	b, _ := json.MarshalIndent(res, "", "  ")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		tt.Fatal(err)
	}
	tt.Logf("result written to %s", p)
	if !res.Success {
		tt.Fatalf("stage %d: %d/%d Kustomizations Ready; first cause: %s", stage, res.Ready, clusters, res.FirstNotReadyCause)
	}
}
