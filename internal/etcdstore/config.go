// Package etcdstore is the "real storage benchmark" profile (SPECIFICATION §24, task 23, ADR
// 0017): every committed change of every simulated cluster is written synchronously to one
// shared etcd with kube-apiserver's key layout, serialization and transactions, while reads
// and watches are served from memory (like kube-apiserver's watch cache). It is compiled only
// with the build tag "etcd" (go build -tags etcd) so the default binary carries no gRPC/etcd
// client dependencies.
package etcdstore

import (
	"log/slog"
	"time"
)

// Config configures the etcd profile.
type Config struct {
	// Endpoints of the etcd cluster, e.g. http://127.0.0.1:2379. Empty disables the profile.
	Endpoints []string
	// Prefix of all keys (kube-apiserver --etcd-prefix; default /kwoi, so a KWOI run is never
	// mistaken for a real cluster's /registry).
	Prefix string
	// Reset deletes all keys under Prefix at startup. Without it, startup fails when keys
	// exist (KWOI does not restore state from etcd).
	Reset bool
	// CompactionInterval: like kube-apiserver --etcd-compaction-interval (5m), each tick
	// compacts to the revision seen at the previous tick. 0 disables compaction.
	CompactionInterval time.Duration
	// Watch runs one prefix watch over all keys, as a kube-apiserver watch cache consumes
	// etcd watch events; it only counts events (kwoi_etcd_watch_events_total).
	Watch bool
	// RequestTimeout bounds each etcd request.
	RequestTimeout time.Duration
	Log            *slog.Logger
}

// Enabled reports whether the profile is configured.
func (c Config) Enabled() bool { return len(c.Endpoints) > 0 }
