package cluster

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// WorkloadFaults simulates failures that show in resource state instead of API errors
// (task 17): unreachable nodes and failing image pulls. A nil value costs one atomic load.
type WorkloadFaults struct {
	// NotReadyNodes makes this many of the cluster's simulated nodes unreachable, highest index
	// first (kwoi-node-<n-1>, ...): their kubelet stops, the node lifecycle controller sets the
	// node conditions to Unknown, taints the node node.kubernetes.io/unreachable and marks its
	// pods NotReady; pods are evicted after their tolerationSeconds.
	NotReadyNodes int `json:"notReadyNodes,omitempty"`
	// FailingImages are image patterns (path.Match syntax, e.g. "*/bad:*", "nginx:1.99") whose
	// pulls fail with ErrImagePull/ImagePullBackOff. Images on a registry host ending in
	// ".invalid" always fail, as they would in any cluster.
	FailingImages []string `json:"failingImages,omitempty"`
	// ImagePullFailureRate (0–1) is the share of containers whose image pull fails, decided per
	// pod and container from Seed.
	ImagePullFailureRate float64 `json:"imagePullFailureRate,omitempty"`
	// PodFailureRate (0–1) is the share of container starts that fail in this cluster
	// (CrashLoopBackOff, or Failed with restartPolicy Never), in addition to the global
	// --pod-failure-rate.
	PodFailureRate float64 `json:"podFailureRate,omitempty"`
	// Seed for ImagePullFailureRate decisions (0: the simulation seed).
	Seed int64 `json:"seed,omitempty"`
}

// IsZero reports whether nothing is injected.
func (w *WorkloadFaults) IsZero() bool {
	return w == nil || (w.NotReadyNodes == 0 && len(w.FailingImages) == 0 && w.ImagePullFailureRate == 0 && w.PodFailureRate == 0)
}

// Validate checks counts, rates and patterns.
func (w *WorkloadFaults) Validate() error {
	if w == nil {
		return nil
	}
	if w.NotReadyNodes < 0 {
		return errors.New("workload.notReadyNodes must be >= 0")
	}
	if w.ImagePullFailureRate < 0 || w.ImagePullFailureRate > 1 {
		return errors.New("workload.imagePullFailureRate must be between 0 and 1")
	}
	if w.PodFailureRate < 0 || w.PodFailureRate > 1 {
		return errors.New("workload.podFailureRate must be between 0 and 1")
	}
	for _, p := range w.FailingImages {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("workload.failingImages: bad pattern %q", p)
		}
	}
	return nil
}

func copyWorkload(w *WorkloadFaults) *WorkloadFaults {
	if w == nil {
		return nil
	}
	p := *w
	p.FailingImages = append([]string(nil), w.FailingImages...)
	return &p
}

// ImageFails reports whether pulls of image fail by pattern (rate decisions are made by the
// caller, which knows the pod).
func (w *WorkloadFaults) ImageFails(image string) bool {
	if invalidRegistry(image) {
		return true
	}
	if w == nil {
		return false
	}
	for _, p := range w.FailingImages {
		if ok, _ := path.Match(p, image); ok {
			return true
		}
	}
	return false
}

// invalidRegistry reports whether the image's registry host uses the reserved .invalid TLD
// (RFC 2606), which can never resolve.
func invalidRegistry(image string) bool {
	host, _, ok := strings.Cut(image, "/")
	if !ok {
		return false
	}
	host, _, _ = strings.Cut(host, ":")
	return strings.HasSuffix(host, ".invalid")
}

// Workload returns the active workload fault settings (nil: none). The value is immutable.
func (c *Cluster) Workload() *WorkloadFaults { return c.workload.Load() }

// NodeUnreachable reports whether the simulated kubelet of the named node is stopped
// (node index within the last NotReadyNodes of the cluster's node count).
func (c *Cluster) NodeUnreachable(prefix, node string) bool {
	w := c.workload.Load()
	if w == nil || w.NotReadyNodes == 0 {
		return false
	}
	idx, ok := NodeIndex(prefix, node)
	if !ok {
		return false
	}
	c.mu.RLock()
	n := c.config.Nodes
	c.mu.RUnlock()
	return idx < n && idx >= n-w.NotReadyNodes
}

// NodeIndex parses "<prefix>-<i>".
func NodeIndex(prefix, node string) (int, bool) {
	s, ok := strings.CutPrefix(node, prefix+"-")
	if !ok || s == "" {
		return 0, false
	}
	i := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		i = i*10 + int(r-'0')
	}
	return i, true
}
