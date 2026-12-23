package cluster

import (
	"sync"
	"testing"
)

func TestExternalNodes(t *testing.T) {
	c := &Cluster{}
	if c.ExternalNode("a") || c.ExternalNode("") {
		t.Fatal("empty set reports a node")
	}
	c.SetExternalNode("a", false) // no-op on the empty set
	if c.extNodes.Load() != nil {
		t.Fatal("removal from the empty set allocated a set")
	}
	c.SetExternalNode("a", true)
	c.SetExternalNode("b", true)
	if !c.ExternalNode("a") || !c.ExternalNode("b") || c.ExternalNode("c") {
		t.Fatal("membership")
	}
	before := c.extNodes.Load()
	c.SetExternalNode("a", true) // unchanged: no copy
	if c.extNodes.Load() != before {
		t.Fatal("unchanged set was copied")
	}
	c.SetExternalNode("a", false)
	c.SetExternalNode("b", false)
	if c.extNodes.Load() != nil || c.ExternalNode("b") {
		t.Fatal("set not released after the last removal")
	}
	// Concurrent readers and writers (run with -race).
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				c.SetExternalNode("n", j%2 == 0)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				_ = c.ExternalNode("n")
			}
		}()
	}
	wg.Wait()
}
