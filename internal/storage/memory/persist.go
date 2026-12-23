package memory

import (
	"fmt"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
)

// Persister mirrors every committed change of one cluster to an external store (the etcd
// storage profile, task 23, ADR 0017). The store calls it under the cluster lock before
// applying a change, so external order equals commit order; an error aborts the change and
// is returned to the client. Reads and watches are served from memory, like kube-apiserver's
// watch cache.
type Persister interface {
	// Create writes a new object; it returns the external revision.
	Create(res resources.ID, namespace, name string, data []byte) (int64, error)
	// Update replaces an object whose external revision is prevRev.
	Update(res resources.ID, namespace, name string, data []byte, prevRev int64) (int64, error)
	// Delete removes an object whose external revision is prevRev.
	Delete(res resources.ID, namespace, name string, prevRev int64) (int64, error)
	// DeleteResource removes every object of a resource (DeleteAll).
	DeleteResource(res resources.ID) error
	// DeleteCluster removes every object of the cluster (deletion and reset).
	DeleteCluster() error
}

// PersistError wraps a failed external write; the API layer reports it as an internal error
// (kube-apiserver answers etcd failures such as "database space exceeded" with 500).
type PersistError struct{ Err error }

func (e *PersistError) Error() string { return fmt.Sprintf("storage: %v", e.Err) }
func (e *PersistError) Unwrap() error { return e.Err }

// Persisting reports whether changes are mirrored to an external store; writers then attach
// the external encoding to pending objects (storage.Object.SetPersistData).
func (s *ClusterStore) Persisting() bool { return s.persist != nil }

// SetPersister installs the persister before the store is used (cluster creation).
func (s *ClusterStore) SetPersister(p Persister) { s.persist = p }

func persistData(o *storage.Object) []byte {
	if b := o.PersistData(); b != nil {
		return b
	}
	return o.Bytes()
}
