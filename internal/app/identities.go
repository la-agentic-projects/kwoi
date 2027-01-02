package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/scenario"
)

// Persisted cluster identities (<data-dir>/clusters.json): name, UID, token, creation time and
// configuration of every cluster, so a restarted server serves the same clusters with the same
// credentials and management planes keep their registrations. Objects are not persisted: a
// restored cluster starts bootstrapped like a new one and GitOps tools deploy it again.

const identityFileName = "clusters.json"

type identityFile struct {
	Version  int        `json:"version"`
	Clusters []identity `json:"clusters"`
}

type identity struct {
	Name      string         `json:"name"`
	UID       string         `json:"uid"`
	Token     string         `json:"token"`
	CreatedAt time.Time      `json:"createdAt"`
	Config    cluster.Config `json:"config"`
}

// identityStore writes the identity file after changes, at most once per interval (and at
// least twice the duration of the previous write, so huge fleets are not rewritten constantly).
type identityStore struct {
	path      string
	clusters  *cluster.Registry
	scenarios *scenario.Manager
	log       *slog.Logger
	dirty     atomic.Bool
	wake      chan struct{}
	done      chan struct{}
}

func newIdentityStore(dir string, log *slog.Logger) *identityStore {
	return &identityStore{path: filepath.Join(dir, identityFileName), log: log, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// changed is the registry's IdentityChanged hook: cheap, never blocks.
func (s *identityStore) changed() {
	s.dirty.Store(true)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// restore recreates the persisted clusters. A missing file is not an error.
func (s *identityStore) restore() (int, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var f identityFile
	if err := json.Unmarshal(b, &f); err != nil {
		return 0, fmt.Errorf("%s: %w", s.path, err)
	}
	if f.Version != 1 {
		return 0, fmt.Errorf("%s: unsupported version %d", s.path, f.Version)
	}
	for _, id := range f.Clusters {
		if _, err := s.clusters.Restore(id.Name, id.Config, id.UID, id.Token, id.CreatedAt); err != nil {
			return 0, fmt.Errorf("restore cluster %s: %w", id.Name, err)
		}
	}
	return len(f.Clusters), nil
}

// snapshot returns the identities to persist: live clusters, with the state from before any
// active scenario, plus clusters a recovering cluster-removal scenario will bring back.
func (s *identityStore) snapshot() identityFile {
	saved := s.scenarios.Saved()
	f := identityFile{Version: 1}
	for _, c := range s.clusters.List() {
		id := identity{Name: c.Name, UID: c.UID, Token: c.Token(), CreatedAt: c.CreatedAt, Config: c.Config()}
		if sv, ok := saved[c.Name]; ok && !sv.Removed && sv.UID == c.UID {
			id.Config = sv.Config
		}
		f.Clusters = append(f.Clusters, id)
	}
	for name, sv := range saved {
		if _, live := s.clusters.Get(name); sv.Removed && !live {
			f.Clusters = append(f.Clusters, identity{Name: name, UID: sv.UID, Token: sv.Token, Config: sv.Config})
		}
	}
	return f
}

// write stores the snapshot atomically (temporary file and rename, mode 0600: it holds tokens).
func (s *identityStore) write() error {
	s.dirty.Store(false)
	b, err := json.Marshal(s.snapshot())
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), identityFileName+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr, os.Chmod(tmp.Name(), 0o600)); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

func (s *identityStore) run(ctx context.Context, minInterval time.Duration) {
	defer close(s.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
		if !s.dirty.Load() {
			continue
		}
		start := time.Now()
		if err := s.write(); err != nil {
			s.log.Error("persist cluster identities", "path", s.path, "err", err)
		}
		// Batch further changes (bulk creation) before the next write.
		wait := max(minInterval, 2*time.Since(start))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// flush writes pending changes once more (shutdown).
func (s *identityStore) flush() error {
	if !s.dirty.Load() {
		return nil
	}
	return s.write()
}
