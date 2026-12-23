//go:build !etcd

package etcdstore

import (
	"errors"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Available reports whether this binary was built with the etcd profile.
const Available = false

// Backend is not available without the etcd build tag.
type Backend struct{}

// Open fails: the binary was built without the etcd profile.
func Open(Config) (*Backend, error) {
	return nil, errors.New("the etcd storage profile needs a binary built with -tags etcd (make build-etcd)")
}

// ForCluster is never called (Open fails).
func (b *Backend) ForCluster(*cluster.Cluster) memory.Persister { return nil }

// Close does nothing.
func (b *Backend) Close() error { return nil }
