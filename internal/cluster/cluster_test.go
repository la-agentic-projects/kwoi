package cluster

import (
	"errors"
	"testing"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

func TestRegistryLifecycle(t *testing.T) {
	var created, deleted int
	r := NewRegistry(resources.DefaultCatalog(), memory.DefaultOptions(), Config{Nodes: 3, Available: true}, Hooks{
		Created: func(*Cluster) { created++ }, Deleted: func(*Cluster) { deleted++ },
	})
	c, err := r.Create("a", r.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create("a", r.Defaults()); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := r.Create("Bad_Name", r.Defaults()); err == nil {
		t.Fatal("invalid name accepted")
	}
	b, _ := r.Create("b", r.Defaults())
	if c.Token() == b.Token() || !c.Authenticate(c.Token()) || c.Authenticate(b.Token()) || c.Authenticate("") {
		t.Fatal("token isolation")
	}
	if _, err := r.Update("a", func(cfg *Config) error { cfg.Nodes = 5; cfg.Labels = map[string]string{"x": "y"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if cfg := c.Config(); cfg.Nodes != 5 || cfg.Labels["x"] != "y" {
		t.Fatalf("update: %+v", cfg)
	}
	old := c.Token()
	if err := r.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if c.Authenticate(old) {
		t.Fatal("token valid after deletion")
	}
	if _, ok := r.Get("a"); ok || r.Len() != 1 || created != 2 || deleted != 1 {
		t.Fatalf("state: len=%d created=%d deleted=%d", r.Len(), created, deleted)
	}
	if err := r.Delete("a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double delete: %v", err)
	}
}
