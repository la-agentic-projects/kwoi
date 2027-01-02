// Package metrics defines aggregate Prometheus metrics. Labels are deliberately low
// cardinality: no per-cluster, per-object or per-Application labels (SPECIFICATION §20).
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	dto "github.com/prometheus/client_model/go"
)

// Registry holds all KWOI metrics plus Go runtime and process collectors.
var Registry = prometheus.NewRegistry()

var (
	Clusters = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kwoi_clusters_total", Help: "Number of simulated clusters."})
	Resources = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kwoi_resources_total", Help: "Number of stored objects across all clusters."})
	StorageOps = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kwoi_storage_operations_total", Help: "Storage operations by type and result."},
		[]string{"operation", "result"})
	APIRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kwoi_api_requests_total", Help: "API requests by verb and HTTP status code."},
		[]string{"verb", "code"})
	APIRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "kwoi_api_request_duration_seconds", Help: "API request latency (excluding WATCH).",
		Buckets: []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}},
		[]string{"verb"})
	WatchConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kwoi_watch_connections", Help: "Active watch streams."})
	WatchEvents = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "kwoi_watch_events_total", Help: "Watch events delivered to clients."})
	WatchTerminated = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kwoi_watch_terminated_total", Help: "Watches terminated by the server."},
		[]string{"reason"})
	InjectedFaults = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kwoi_injected_faults_total", Help: "Faults injected by cluster fault profiles, by type (latency, error_<code>, timeout)."},
		[]string{"type"})
	SeededObjects = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "kwoi_seeded_objects_total", Help: "Objects created from seed profiles."})
	SeedErrors = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "kwoi_seed_errors_total", Help: "Clusters whose seed profile could not be applied completely."})
	TCPConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kwoi_tcp_connections", Help: "Open client TCP connections to the API server."})
	WatchDeliveryLatency = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name: "kwoi_watch_delivery_latency_seconds", Help: "Time from storage commit to write on the watch stream.",
		Buckets: []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5}})
	SimQueueDepth = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "kwoi_simulation_queue_depth", Help: "Simulation work items ready for processing."},
		func() float64 {
			if QueueDepthFunc == nil {
				return 0
			}
			return float64(QueueDepthFunc())
		})
	SimEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kwoi_simulation_events_total", Help: "Simulation work items processed by controller and result."},
		[]string{"controller", "result"})
	SimDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "kwoi_simulation_event_duration_seconds", Help: "Simulation work item processing time.",
		Buckets: []float64{0.00005, 0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.05}},
		[]string{"controller"})
)

// QueueDepthFunc is set by the simulation engine.
var QueueDepthFunc func() int

// WatchQueuedFunc is set by the application (sums watcher buffers at scrape time).
var WatchQueuedFunc func() int

var watchQueued = prometheus.NewGaugeFunc(prometheus.GaugeOpts{
	Name: "kwoi_watch_queued_events", Help: "Undelivered events buffered in watchers (computed at scrape time)."},
	func() float64 {
		if WatchQueuedFunc == nil {
			return 0
		}
		return float64(WatchQueuedFunc())
	})

func init() {
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		Clusters, Resources, StorageOps, APIRequests, APIRequestDuration,
		WatchConnections, WatchEvents, WatchTerminated, InjectedFaults, SeededObjects, SeedErrors, TCPConnections, WatchDeliveryLatency,
		SimQueueDepth, SimEvents, SimDuration, watchQueued,
	)
}

// Gauge returns the current value of a gauge.
func Gauge(g prometheus.Gauge) float64 {
	m := &dto.Metric{}
	if err := g.Write(m); err != nil || m.Gauge == nil {
		return 0
	}
	return m.Gauge.GetValue()
}
