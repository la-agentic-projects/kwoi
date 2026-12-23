package cluster

// KWOKNodeAnnotation marks a node whose kubelet is simulated by the KWOK controller instead of
// KWOI (task 29, ADR 0021): KWOI writes no status for it and runs no pod lifecycle for pods
// bound to it.
const KWOKNodeAnnotation = "kwok.x-k8s.io/node"

// SetExternalNode records whether a node is managed outside KWOI. Changes are rare (node
// creation and deletion), reads happen on every pod step: the set is copied on write and read
// without locks.
func (c *Cluster) SetExternalNode(name string, external bool) {
	c.extMu.Lock()
	defer c.extMu.Unlock()
	cur := c.extNodes.Load()
	if cur != nil {
		if _, ok := (*cur)[name]; ok == external {
			return
		}
	} else if !external {
		return
	}
	next := make(map[string]struct{}, 1)
	if cur != nil {
		for n := range *cur {
			next[n] = struct{}{}
		}
	}
	if external {
		next[name] = struct{}{}
	} else {
		delete(next, name)
	}
	if len(next) == 0 {
		c.extNodes.Store(nil)
		return
	}
	c.extNodes.Store(&next)
}

// ExternalNode reports whether a node is managed outside KWOI (one atomic load when no
// cluster node is).
func (c *Cluster) ExternalNode(name string) bool {
	m := c.extNodes.Load()
	if m == nil || name == "" {
		return false
	}
	_, ok := (*m)[name]
	return ok
}
