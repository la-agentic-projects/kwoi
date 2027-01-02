package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/lifecycle"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/scenario"
)

// ClusterInfo is the admin API representation of a cluster.
type ClusterInfo struct {
	Name      string    `json:"name"`
	UID       string    `json:"uid"`
	CreatedAt time.Time `json:"createdAt"`
	Server    string    `json:"server"`
	// HostServer is the hostname-routed endpoint (task 21), set with a cluster domain.
	HostServer string         `json:"hostServer,omitempty"`
	Config     cluster.Config `json:"config"`
	Objects    int            `json:"objects"`
	// ResourceVersion is the latest resourceVersion of the cluster.
	ResourceVersion uint64 `json:"resourceVersion"`
}

// Credentials allow a client to connect to a cluster.
type Credentials struct {
	Name   string `json:"name"`
	Server string `json:"server"`
	// HostServer is the hostname-routed endpoint (task 21), set with a cluster domain.
	HostServer string `json:"hostServer,omitempty"`
	CAData     []byte `json:"caData"`
	Token      string `json:"token"`
}

// ClusterSpec is the create/update request body. Nil fields keep defaults/current values.
type ClusterSpec struct {
	Name              string            `json:"name,omitempty"`
	KubernetesVersion *string           `json:"kubernetesVersion,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
	Nodes             *int              `json:"nodes,omitempty"`
	Available         *bool             `json:"available,omitempty"`
	// Faults replaces the fault profile; an empty profile ({}) removes it.
	Faults *cluster.Faults `json:"faults,omitempty"`
	// Workload replaces the workload faults (task 17); an empty value ({}) removes them.
	Workload *cluster.WorkloadFaults `json:"workload,omitempty"`
	// LifecycleRules replaces the lifecycle rules (task 20); an empty list ([]) removes them.
	LifecycleRules *[]lifecycle.Rule `json:"lifecycleRules,omitempty"`
	// SeedProfile names a seed profile loaded by the server (applied on create, reset, restore).
	SeedProfile *string `json:"seedProfile,omitempty"`
}

// BulkCreate creates Count clusters named fmt.Sprintf("%s-%05d", Prefix, Start+i).
type BulkCreate struct {
	Prefix string      `json:"prefix"`
	Count  int         `json:"count"`
	Start  int         `json:"start"`
	Spec   ClusterSpec `json:"spec"`
}

// BulkResult summarizes a bulk operation.
type BulkResult struct {
	Created  int     `json:"created,omitempty"`
	Deleted  int     `json:"deleted,omitempty"`
	Existing int     `json:"existing,omitempty"`
	Seconds  float64 `json:"seconds"`
}

// Stats are aggregate process statistics.
type Stats struct {
	// PID and start time of the server process (`kwoi stop` verifies the process with them).
	PID        int       `json:"pid"`
	StartedAt  time.Time `json:"startedAt"`
	Clusters   int       `json:"clusters"`
	Objects    int       `json:"objects"`
	Goroutines int       `json:"goroutines"`
	HeapAlloc  uint64    `json:"heapAllocBytes"`
	HeapInuse  uint64    `json:"heapInuseBytes"`
	Sys        uint64    `json:"sysBytes"`
	// Where process memory goes (runtime.MemStats): heap spans kept but unused, of which
	// returned to the OS; goroutine stacks; target heap size of the next GC.
	HeapIdle     uint64 `json:"heapIdleBytes"`
	HeapReleased uint64 `json:"heapReleasedBytes"`
	StackSys     uint64 `json:"stackSysBytes"`
	NextGC       uint64 `json:"nextGCBytes"`
	TotalAlloc   uint64 `json:"totalAllocBytes"`
	NumGC        uint32 `json:"numGC"`
	PauseTotalNs uint64 `json:"gcPauseTotalNs"`
	// Simulation and watch state (aggregate).
	QueueDepth       int `json:"queueDepth"`
	InFlight         int `json:"inFlightTransitions"`
	WatchConnections int `json:"watchConnections"`
	TCPConnections   int `json:"tcpConnections"`
}

var processStart = time.Now()

// EngineStats is implemented by the simulation engine.
type EngineStats interface {
	QueueLen() int
	InFlight() int
}

// BulkName returns the name of the i-th bulk cluster.
func BulkName(prefix string, i int) string { return fmt.Sprintf("%s-%05d", prefix, i) }

func (spec *ClusterSpec) apply(cfg *cluster.Config) {
	if spec.KubernetesVersion != nil {
		cfg.KubernetesVersion = *spec.KubernetesVersion
	}
	if spec.Labels != nil {
		cfg.Labels = spec.Labels
	}
	if spec.Annotations != nil {
		cfg.Annotations = spec.Annotations
	}
	if spec.Nodes != nil {
		cfg.Nodes = *spec.Nodes
	}
	if spec.Available != nil {
		cfg.Available = *spec.Available
	}
	if spec.Faults != nil {
		cfg.Faults = spec.Faults
	}
	if spec.Workload != nil {
		cfg.Workload = spec.Workload
	}
	if spec.LifecycleRules != nil {
		cfg.LifecycleRules = *spec.LifecycleRules
	}
	if spec.SeedProfile != nil {
		cfg.SeedProfile = *spec.SeedProfile
	}
}

func (s *Server) info(c *cluster.Cluster) ClusterInfo {
	return ClusterInfo{Name: c.Name, UID: c.UID, CreatedAt: c.CreatedAt, Server: s.ClusterURL(c.Name), HostServer: s.ClusterHostURL(c.Name), Config: c.Config(),
		Objects: c.Store.ObjectCount(), ResourceVersion: c.Store.ResourceVersion()}
}

// Credentials returns the credentials of a cluster.
func (s *Server) Credentials(c *cluster.Cluster) Credentials {
	return Credentials{Name: c.Name, Server: s.ClusterURL(c.Name), HostServer: s.ClusterHostURL(c.Name), CAData: s.CA.CertPEM, Token: c.Token()}
}

// Routing selects the endpoint written into kubeconfigs: path (default) or host (task 21).
const (
	RoutingPath = "path"
	RoutingHost = "host"
)

// ForRouting returns the credentials with Server set to the endpoint of the routing mode.
func (c Credentials) ForRouting(routing string) (Credentials, error) {
	switch routing {
	case "", RoutingPath:
		return c, nil
	case RoutingHost:
		if c.HostServer == "" {
			return c, errors.New("hostname routing is not enabled on the server (kwoi serve --cluster-domain)")
		}
		c.Server = c.HostServer
		return c, nil
	}
	return c, fmt.Errorf("routing %q: want path or host", routing)
}

// Kubeconfig renders a kubeconfig for the cluster.
func (s *Server) Kubeconfig(c *cluster.Cluster, routing string) ([]byte, error) {
	cr, err := s.Credentials(c).ForRouting(routing)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[c.Name] = &clientcmdapi.Cluster{Server: cr.Server, CertificateAuthorityData: s.CA.CertPEM}
	cfg.AuthInfos[c.Name] = &clientcmdapi.AuthInfo{Token: c.Token()}
	cfg.Contexts[c.Name] = &clientcmdapi.Context{Cluster: c.Name, AuthInfo: c.Name, Namespace: "default"}
	cfg.CurrentContext = c.Name
	return clientcmd.Write(*cfg)
}

func adminErr(err error, name string) error {
	switch {
	case errors.Is(err, cluster.ErrNotFound):
		return apierrors.NewNotFound(schema.GroupResource{Resource: "clusters"}, name)
	case errors.Is(err, cluster.ErrExists):
		return apierrors.NewAlreadyExists(schema.GroupResource{Resource: "clusters"}, name)
	}
	return apierrors.NewBadRequest(err.Error())
}

func scenarioErr(err error, id string) error {
	switch {
	case errors.Is(err, scenario.ErrNotFound):
		return apierrors.NewNotFound(schema.GroupResource{Resource: "scenarios"}, id)
	case errors.Is(err, scenario.ErrConflict):
		return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusConflict,
			Reason: metav1.StatusReasonConflict, Message: err.Error()}}
	}
	return apierrors.NewBadRequest(err.Error())
}

func readJSON(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return apierrors.NewBadRequest(err.Error())
	}
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return apierrors.NewBadRequest(err.Error())
	}
	return nil
}

// serveAdmin implements the management API:
//
//	GET    /clusters                    list
//	POST   /clusters                    create (ClusterSpec)
//	POST   /clusters:bulk               bulk create (BulkCreate)
//	DELETE /clusters?all=true|prefix=p  bulk delete
//	GET    /clusters/{name}             describe
//	PATCH  /clusters/{name}             update (ClusterSpec)
//	DELETE /clusters/{name}             delete
//	POST   /clusters/{name}/reset       remove all objects, re-bootstrap
//	POST   /clusters/{name}/watch-reset close all open watches now (task 15)
//	POST   /clusters/{name}/expire-history  drop watch history: old resourceVersions get 410
//	POST   /clusters/{name}/rotate-token
//	GET    /clusters/{name}/kubeconfig
//	GET    /clusters/{name}/credentials
//	GET    /credentials?prefix=p        credentials of many clusters
//	GET    /stats
//	GET    /scenarios                   active scenarios (task 16)
//	POST   /scenarios                   start (scenario.Spec)
//	GET    /scenarios/{id}              describe, with target clusters
//	DELETE /scenarios/{id}              stop and revert
func (s *Server) serveAdmin(w http.ResponseWriter, r *http.Request, path string) {
	if err := s.admin(w, r, strings.Trim(path, "/")); err != nil {
		writeError(w, err)
	}
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request, path string) error {
	parts := strings.Split(path, "/")
	q := r.URL.Query()
	switch {
	case path == "stats" && r.Method == http.MethodGet:
		if q.Get("gc") == "true" {
			runtime.GC()
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		st := Stats{PID: os.Getpid(), StartedAt: processStart, Clusters: s.Clusters.Len(), Goroutines: runtime.NumGoroutine(), HeapAlloc: ms.HeapAlloc, HeapInuse: ms.HeapInuse,
			Sys: ms.Sys, HeapIdle: ms.HeapIdle, HeapReleased: ms.HeapReleased, StackSys: ms.StackSys, NextGC: ms.NextGC,
			TotalAlloc: ms.TotalAlloc, NumGC: ms.NumGC, PauseTotalNs: ms.PauseTotalNs}
		for _, c := range s.Clusters.List() {
			st.Objects += c.Store.ObjectCount()
		}
		if s.Engine != nil {
			st.QueueDepth, st.InFlight = s.Engine.QueueLen(), s.Engine.InFlight()
		}
		st.WatchConnections = int(metrics.Gauge(metrics.WatchConnections))
		st.TCPConnections = int(metrics.Gauge(metrics.TCPConnections))
		writeJSON(w, http.StatusOK, st)
	case path == "credentials" && r.Method == http.MethodGet:
		prefix := q.Get("prefix")
		var out []Credentials
		for _, c := range s.Clusters.List() {
			if strings.HasPrefix(c.Name, prefix) {
				out = append(out, s.Credentials(c))
			}
		}
		writeJSON(w, http.StatusOK, out)
	case path == "clusters" && r.Method == http.MethodGet:
		cs := s.Clusters.List()
		out := make([]ClusterInfo, 0, len(cs))
		for _, c := range cs {
			out = append(out, s.info(c))
		}
		writeJSON(w, http.StatusOK, out)
	case path == "clusters" && r.Method == http.MethodPost:
		var spec ClusterSpec
		if err := readJSON(r, &spec); err != nil {
			return err
		}
		cfg := s.Clusters.Defaults()
		spec.apply(&cfg)
		c, err := s.Clusters.Create(spec.Name, cfg)
		if err != nil {
			return adminErr(err, spec.Name)
		}
		writeJSON(w, http.StatusCreated, s.info(c))
	case path == "clusters:bulk" && r.Method == http.MethodPost:
		var b BulkCreate
		if err := readJSON(r, &b); err != nil {
			return err
		}
		if b.Prefix == "" {
			b.Prefix = "cluster"
		}
		if b.Count <= 0 {
			return apierrors.NewBadRequest("count must be > 0")
		}
		start := time.Now()
		res := BulkResult{}
		cfg := s.Clusters.Defaults()
		b.Spec.apply(&cfg)
		for i := 0; i < b.Count; i++ {
			_, err := s.Clusters.Create(BulkName(b.Prefix, b.Start+i), cfg)
			switch {
			case err == nil:
				res.Created++
			case errors.Is(err, cluster.ErrExists):
				res.Existing++
			default:
				return adminErr(err, BulkName(b.Prefix, b.Start+i))
			}
		}
		res.Seconds = time.Since(start).Seconds()
		writeJSON(w, http.StatusOK, res)
	case path == "clusters" && r.Method == http.MethodDelete:
		all, prefix := q.Get("all") == "true", q.Get("prefix")
		if !all && prefix == "" {
			return apierrors.NewBadRequest("specify all=true or prefix")
		}
		start := time.Now()
		res := BulkResult{}
		for _, c := range s.Clusters.List() {
			if all || strings.HasPrefix(c.Name, prefix) {
				if s.Clusters.Delete(c.Name) == nil {
					res.Deleted++
				}
			}
		}
		res.Seconds = time.Since(start).Seconds()
		writeJSON(w, http.StatusOK, res)
	case parts[0] == "scenarios" && s.Scenarios == nil:
		return notFoundPath()
	case path == "scenarios" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.Scenarios.List())
	case path == "scenarios" && r.Method == http.MethodPost:
		var spec scenario.Spec
		if err := readJSON(r, &spec); err != nil {
			return err
		}
		sc, err := s.Scenarios.Start(spec)
		if err != nil {
			return scenarioErr(err, "")
		}
		writeJSON(w, http.StatusCreated, sc)
	case len(parts) == 2 && parts[0] == "scenarios" && r.Method == http.MethodGet:
		sc, err := s.Scenarios.Get(parts[1])
		if err != nil {
			return scenarioErr(err, parts[1])
		}
		writeJSON(w, http.StatusOK, sc)
	case len(parts) == 2 && parts[0] == "scenarios" && r.Method == http.MethodDelete:
		if err := s.Scenarios.Stop(parts[1]); err != nil {
			return scenarioErr(err, parts[1])
		}
		writeJSON(w, http.StatusOK, map[string]string{"stopped": parts[1]})
	case len(parts) >= 2 && parts[0] == "clusters":
		name := parts[1]
		c, ok := s.Clusters.Get(name)
		if !ok {
			return adminErr(cluster.ErrNotFound, name)
		}
		sub := strings.Join(parts[2:], "/")
		switch {
		case sub == "" && r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, s.info(c))
		case sub == "" && r.Method == http.MethodPatch:
			var spec ClusterSpec
			if err := readJSON(r, &spec); err != nil {
				return err
			}
			c, err := s.Clusters.Update(name, func(cfg *cluster.Config) error { spec.apply(cfg); return nil })
			if err != nil {
				return adminErr(err, name)
			}
			writeJSON(w, http.StatusOK, s.info(c))
		case sub == "" && r.Method == http.MethodDelete:
			if err := s.Clusters.Delete(name); err != nil {
				return adminErr(err, name)
			}
			writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
		case sub == "reset" && r.Method == http.MethodPost:
			if err := s.Clusters.Reset(name); err != nil {
				return adminErr(err, name)
			}
			writeJSON(w, http.StatusOK, s.info(c))
		case sub == "watch-reset" && r.Method == http.MethodPost:
			c.Store.TerminateWatches("admin_reset")
			writeJSON(w, http.StatusOK, s.info(c))
		case sub == "expire-history" && r.Method == http.MethodPost:
			c.Store.ExpireHistory()
			writeJSON(w, http.StatusOK, s.info(c))
		case sub == "rotate-token" && r.Method == http.MethodPost:
			if _, err := s.Clusters.RotateToken(name); err != nil {
				return adminErr(err, name)
			}
			writeJSON(w, http.StatusOK, s.Credentials(c))
		case sub == "kubeconfig" && r.Method == http.MethodGet:
			b, err := s.Kubeconfig(c, r.URL.Query().Get("routing"))
			if apierrors.IsBadRequest(err) {
				return err
			}
			if err != nil {
				return apierrors.NewInternalError(err)
			}
			writeRaw(w, http.StatusOK, "application/yaml", b)
		case sub == "credentials" && r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, s.Credentials(c))
		default:
			return notFoundPath()
		}
	default:
		return notFoundPath()
	}
	return nil
}

var _ = strconv.Itoa
