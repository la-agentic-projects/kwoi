// Package apiserver implements the shared HTTPS server exposing every simulated cluster's
// Kubernetes-compatible API under /clusters/{name}, plus the KWOI admin API.
package apiserver

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/net/http2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/pki"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/scenario"
)

// ClusterPathPrefix prefixes every cluster's API (ADR 0002).
const ClusterPathPrefix = "/clusters/"

// Options configure the server.
type Options struct {
	// Listen is the TCP listen address, e.g. ":6443".
	Listen string
	// ExternalURL is the base URL written into kubeconfigs (default https://127.0.0.1:<port>).
	ExternalURL string
	// Hosts are additional certificate SANs.
	Hosts []string
	// ClusterDomain enables hostname routing (task 21): https://<cluster>.<ClusterDomain> serves
	// the cluster's API without a path prefix, in addition to /clusters/<name>. The serving
	// certificate gets *.<ClusterDomain>; DNS (or /etc/hosts) is up to the user.
	ClusterDomain string
	// DataDir persists the CA and admin credentials (empty: memory only).
	DataDir string
	// AdminToken protects the admin API (generated when empty).
	AdminToken string
	// MaxConcurrentStreams per HTTP/2 connection.
	MaxConcurrentStreams uint32
	// EnablePprof exposes /debug/pprof (admin token required).
	EnablePprof bool
	// WatchTimeout is the default watch duration when the client does not set timeoutSeconds.
	WatchTimeout time.Duration
	// BookmarkInterval is the period of BOOKMARK events when requested.
	BookmarkInterval time.Duration
	Logger           *slog.Logger
}

// Server is the shared API server.
type Server struct {
	opts     Options
	Catalog  *resources.Catalog
	Registry *registry.Registry
	Clusters *cluster.Registry
	CA       *pki.CA
	// Engine, when set, contributes simulation statistics to /kwoi/v1/stats.
	Engine EngineStats
	// Scenarios, when set, serves /kwoi/v1/scenarios (task 16).
	Scenarios *scenario.Manager
	openapi   *openAPI
	disc      *discoveryDocs
	// discShared caches discovery documents of clusters with identical CRD sets.
	discMu     sync.Mutex
	discShared map[string]*discoveryDocs
	// oaShared deduplicates OpenAPI documents (with CRD schemas) by view fingerprint; weak
	// pointers: the documents are owned by the views that use them.
	oaMu     sync.Mutex
	oaShared map[string]weak.Pointer[openAPI]
	log      *slog.Logger
	http     *http.Server
	ln       net.Listener
	url      string
}

// New creates a server. Call Start to listen.
func New(opts Options, catalog *resources.Catalog, reg *registry.Registry, clusters *cluster.Registry) (*Server, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MaxConcurrentStreams == 0 {
		opts.MaxConcurrentStreams = 1000
	}
	if opts.WatchTimeout == 0 {
		opts.WatchTimeout = 30 * time.Minute
	}
	if opts.BookmarkInterval == 0 {
		opts.BookmarkInterval = time.Minute
	}
	if opts.AdminToken == "" {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		opts.AdminToken = "kwoi-admin-" + hex.EncodeToString(b)
	}
	ca, err := pki.LoadOrCreateCA(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("CA: %w", err)
	}
	oa, err := loadOpenAPI(catalog)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	s := &Server{opts: opts, Catalog: catalog, Registry: reg, Clusters: clusters, CA: ca, openapi: oa, log: opts.Logger}
	reg.EnableServerSideApply(oa.v3Schemas)
	s.disc = buildDiscovery(sourceFor(catalog.BaseView()))
	s.discShared = map[string]*discoveryDocs{}
	s.oaShared = map[string]weak.Pointer[openAPI]{}
	return s, nil
}

// AdminToken returns the admin API token.
func (s *Server) AdminToken() string { return s.opts.AdminToken }

// URL returns the external base URL.
func (s *Server) URL() string { return s.url }

// ClusterURL returns the API endpoint of a cluster.
func (s *Server) ClusterURL(name string) string { return s.url + ClusterPathPrefix + name }

// ClusterHostURL returns the hostname-routed endpoint of a cluster ("" without a cluster
// domain): the external URL's scheme and port with host <name>.<domain>.
func (s *Server) ClusterHostURL(name string) string {
	if s.opts.ClusterDomain == "" {
		return ""
	}
	scheme, rest, ok := strings.Cut(s.url, "://")
	if !ok {
		scheme, rest = "https", s.url
	}
	hostport, _, _ := strings.Cut(rest, "/")
	port := ""
	if _, p, err := net.SplitHostPort(hostport); err == nil {
		port = ":" + p
	}
	return scheme + "://" + name + "." + s.opts.ClusterDomain + port
}

// hostCluster returns the cluster named by a request's Host header under the cluster domain.
func (s *Server) hostCluster(host string) (string, bool) {
	if s.opts.ClusterDomain == "" {
		return "", false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	name, ok := strings.CutSuffix(strings.ToLower(strings.TrimSuffix(host, ".")), "."+s.opts.ClusterDomain)
	if !ok || name == "" || strings.Contains(name, ".") {
		return "", false
	}
	return name, true
}

// Start listens and serves in the background.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.opts.Listen)
	if err != nil {
		return err
	}
	s.ln = ln
	port := ln.Addr().(*net.TCPAddr).Port
	s.url = s.opts.ExternalURL
	if s.url == "" {
		s.url = fmt.Sprintf("https://127.0.0.1:%d", port)
	}
	s.url = strings.TrimSuffix(s.url, "/")
	hosts := append([]string{"localhost", "127.0.0.1", "::1"}, s.opts.Hosts...)
	if d := s.opts.ClusterDomain; d != "" {
		hosts = append(hosts, "*."+d)
	}
	if h := hostOf(s.url); h != "" {
		hosts = append(hosts, h)
	}
	cert, err := s.CA.ServingCert(hosts)
	if err != nil {
		return err
	}
	s.http = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       5 * time.Minute,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}},
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelDebug),
		ConnState: func(_ net.Conn, st http.ConnState) {
			switch st {
			case http.StateNew:
				metrics.TCPConnections.Inc()
			case http.StateClosed, http.StateHijacked:
				metrics.TCPConnections.Dec()
			}
		},
	}
	if err := http2.ConfigureServer(s.http, &http2.Server{MaxConcurrentStreams: s.opts.MaxConcurrentStreams, IdleTimeout: 5 * time.Minute}); err != nil {
		return err
	}
	go func() {
		if err := s.http.ServeTLS(ln, "", ""); err != nil && err != http.ErrServerClosed {
			s.log.Error("server stopped", "err", err)
		}
	}()
	s.log.Info("kwoi API server listening", "addr", ln.Addr().String(), "url", s.url)
	return nil
}

func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if i := strings.IndexAny(u, "/"); i >= 0 {
		u = u[:i]
	}
	if h, _, err := net.SplitHostPort(u); err == nil {
		return strings.Trim(h, "[]")
	}
	return u
}

// Addr returns the listener address.
func (s *Server) Addr() net.Addr { return s.ln.Addr() }

// Shutdown stops the server gracefully.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

// ServeHTTP routes requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if name, ok := s.hostCluster(r.Host); ok {
		// Hostname routing: the whole path belongs to the cluster's API; the admin API, metrics
		// and pprof are not reachable through a cluster hostname.
		s.serveCluster(w, r, name, p)
		return
	}
	switch {
	case strings.HasPrefix(p, ClusterPathPrefix):
		rest := p[len(ClusterPathPrefix):]
		name, sub, _ := strings.Cut(rest, "/")
		s.serveCluster(w, r, name, "/"+sub)
	case strings.HasPrefix(p, "/kwoi/v1/"):
		if !s.adminAuth(r) {
			writeError(w, apierrors.NewUnauthorized("Unauthorized"))
			return
		}
		s.serveAdmin(w, r, strings.TrimPrefix(p, "/kwoi/v1"))
	case p == "/metrics":
		promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{}).ServeHTTP(w, r)
	case p == "/healthz" || p == "/livez" || p == "/readyz":
		writeRaw(w, http.StatusOK, "text/plain; charset=utf-8", []byte("ok"))
	case strings.HasPrefix(p, "/debug/pprof/") && s.opts.EnablePprof:
		if !s.adminAuth(r) {
			writeError(w, apierrors.NewUnauthorized("Unauthorized"))
			return
		}
		servePprof(w, r)
	default:
		writeError(w, apierrors.NewNotFound(schema.GroupResource{}, p))
	}
}

func servePprof(w http.ResponseWriter, r *http.Request) {
	switch strings.TrimPrefix(r.URL.Path, "/debug/pprof/") {
	case "profile":
		pprof.Profile(w, r)
	case "trace":
		pprof.Trace(w, r)
	case "symbol":
		pprof.Symbol(w, r)
	case "cmdline":
		pprof.Cmdline(w, r)
	default:
		pprof.Index(w, r)
	}
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func (s *Server) adminAuth(r *http.Request) bool {
	t := bearer(r)
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(s.opts.AdminToken)) == 1
}

func schemaGR() schema.GroupResource { return schema.GroupResource{} }
