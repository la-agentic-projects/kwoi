package apiserver

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
)

// statusRecorder captures the response code for metrics while preserving streaming.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func isPublicPath(p string) bool {
	switch {
	case p == "/version", p == "/healthz", p == "/livez", p == "/readyz":
		return true
	case strings.HasPrefix(p, "/healthz/"), strings.HasPrefix(p, "/livez/"), strings.HasPrefix(p, "/readyz/"):
		return true
	}
	return false
}

func (s *Server) serveCluster(w http.ResponseWriter, r *http.Request, name, path string) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w}
	verb := "other"
	defer func() {
		code := rec.code
		if code == 0 {
			code = http.StatusOK
		}
		metrics.APIRequests.WithLabelValues(verb, strconv.Itoa(code)).Inc()
		if verb != "watch" {
			metrics.APIRequestDuration.WithLabelValues(verb).Observe(time.Since(start).Seconds())
		}
	}()
	c, ok := s.Clusters.Get(name)
	if !ok {
		verb = "unknown-cluster"
		s.log.Debug("request for unknown cluster", "cluster", name, "method", r.Method, "path", path, "userAgent", r.UserAgent())
		writeError(rec, apierrors.NewNotFound(schema.GroupResource{Resource: "clusters"}, name))
		return
	}
	if !c.Available() {
		writeError(rec, apierrors.NewServiceUnavailable(fmt.Sprintf("cluster %q is unavailable (simulated outage)", name)))
		return
	}
	if !isPublicPath(path) && !s.authenticate(c, bearer(r)) {
		writeError(rec, apierrors.NewUnauthorized("Unauthorized"))
		return
	}
	if c.HasFaults() && s.injectFault(rec, r, c, faultVerb(r, path)) {
		return
	}
	switch {
	case isPublicPath(path):
		if path == "/version" {
			verb = "get"
			writeJSON(rec, http.StatusOK, s.versionInfo(c))
			return
		}
		writeRaw(rec, http.StatusOK, "text/plain; charset=utf-8", []byte("ok"))
		return
	case strings.HasPrefix(path, "/openapi/"):
		verb = "get"
		if s.serveOpenAPI(rec, r, path, s.openapiFor(c)) {
			return
		}
	case isDiscoveryPath(path):
		verb = "get"
		if !s.serveDiscovery(rec, r, path, s.discoveryFor(c.Resources())) {
			writeError(rec, notFoundPath())
		}
		return
	}
	if strings.HasPrefix(path, "/apis/authorization.k8s.io/v1/") && r.Method == http.MethodPost {
		verb = "create"
		s.serveAccessReview(rec, r, path)
		return
	}
	ri := parseRequestInfo(r.Method, path, r.URL.Query().Get("watch") == "true" || r.URL.Query().Get("watch") == "1")
	if ri.Verb != "" {
		verb = ri.Verb
	}
	if !ri.IsResource {
		writeError(rec, notFoundPath())
		return
	}
	s.serveResource(rec, r, c, ri)
}

func isDiscoveryPath(p string) bool {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch parts[0] {
	case "api":
		return len(parts) <= 2
	case "apis":
		return len(parts) <= 3
	}
	return false
}

func (s *Server) versionInfo(c *cluster.Cluster) map[string]any {
	ref := s.Catalog.ReferenceVersion()
	out := make(map[string]any, len(ref))
	for k, v := range ref {
		out[k] = v
	}
	if v := c.Config().KubernetesVersion; v != "" {
		out["gitVersion"] = v
		if maj, min, ok := splitVersion(v); ok {
			out["major"], out["minor"] = maj, min
		}
	}
	out["platform"] = runtime.GOOS + "/" + runtime.GOARCH
	return out
}

func splitVersion(v string) (string, string, bool) {
	v = strings.TrimPrefix(v, "v")
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// faultVerb is the request verb used to match fault profiles (discovery, OpenAPI and health
// endpoints count as get).
func faultVerb(r *http.Request, path string) string {
	if isPublicPath(path) || strings.HasPrefix(path, "/openapi/") || isDiscoveryPath(path) {
		return "get"
	}
	q := r.URL.Query()
	return parseRequestInfo(r.Method, path, q.Get("watch") == "true" || q.Get("watch") == "1").Verb
}

// injectFault applies the cluster's fault profile (task 14). It returns true when the request
// was answered (error) or aborted (timeout, client gone). The delay runs on the request
// goroutine; no timers or goroutines exist for clusters without a profile.
func (s *Server) injectFault(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, verb string) bool {
	d, ok := c.DecideFault(verb)
	if !ok {
		return false
	}
	if d.Delay > 0 {
		metrics.InjectedFaults.WithLabelValues("latency").Inc()
		if !sleepCtx(r, d.Delay) {
			return true
		}
	}
	switch {
	case d.Timeout:
		metrics.InjectedFaults.WithLabelValues("timeout").Inc()
		sleepCtx(r, d.TimeoutAfter)
		// Recorded as 504 in kwoi_api_requests_total; nothing is sent to the client.
		if sr, ok := w.(*statusRecorder); ok && sr.code == 0 {
			sr.code = http.StatusGatewayTimeout
		}
		// Abort without a response, as a hung or dropped upstream would (closes the stream).
		panic(http.ErrAbortHandler)
	case d.ErrorCode != 0:
		metrics.InjectedFaults.WithLabelValues("error_" + strconv.Itoa(d.ErrorCode)).Inc()
		msg := fmt.Sprintf("simulated fault injected by cluster %q fault profile", c.Name)
		switch d.ErrorCode {
		case http.StatusTooManyRequests:
			w.Header().Set("Retry-After", "1")
			writeError(w, apierrors.NewTooManyRequests(msg, 1))
		case http.StatusInternalServerError:
			writeError(w, apierrors.NewInternalError(errors.New(msg)))
		default:
			w.Header().Set("Retry-After", "1")
			writeError(w, apierrors.NewServiceUnavailable(msg))
		}
		return true
	}
	return false
}

// sleepCtx waits for d or until the client disconnects; false means the client is gone.
func sleepCtx(r *http.Request, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
		return false
	}
}
