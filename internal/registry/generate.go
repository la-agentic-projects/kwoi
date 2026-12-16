package registry

import (
	"fmt"
	"hash/fnv"

	corev1 "k8s.io/api/core/v1"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// alphanums matches k8s.io/apimachinery/pkg/util/rand (no vowels, no confusable characters).
const alphanums = "bcdfghjklmnpqrstvwxz2456789"

// Hash64 returns a stable FNV-1a hash of the seed and parts.
func Hash64(seed int64, parts ...string) uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d", seed)
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return h.Sum64()
}

func suffix(h uint64, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphanums[h%uint64(len(alphanums))]
		h /= uint64(len(alphanums))
	}
	return string(b)
}

// generateName returns a deterministic, currently unused name for generateName: the same
// sequence of operations with the same seed yields the same names.
func (r *Registry) generateName(cs *memory.ClusterStore, res *resources.Resource, ns, prefix string) string {
	cluster := ""
	if c, ok := cs.Owner.(interface{ ClusterName() string }); ok {
		cluster = c.ClusterName()
	}
	for i := 0; ; i++ {
		name := prefix + suffix(Hash64(r.Seed, cluster, res.GVR.Resource, ns, prefix, fmt.Sprint(i)), 5)
		if _, err := cs.Get(res.ID, ns, name); err != nil {
			return name
		}
	}
}

// allocateServiceIPs assigns a synthetic ClusterIP (10.96.0.0/12) and NodePorts. Collisions
// are not checked (documented limitation).
func allocateServiceIPs(s *corev1.Service, seed int64, ns, name string) {
	h := Hash64(seed, "svc", ns, name)
	if s.Spec.Type != corev1.ServiceTypeExternalName && s.Spec.ClusterIP == "" {
		ip := uint32(10)<<24 | uint32(96)<<16 | uint32(h%(1<<20-2)+2)
		s.Spec.ClusterIP = fmt.Sprintf("%d.%d.%d.%d", ip>>24, (ip>>16)&0xff, (ip>>8)&0xff, ip&0xff)
	}
	if s.Spec.ClusterIP != "" && s.Spec.ClusterIP != corev1.ClusterIPNone && len(s.Spec.ClusterIPs) == 0 {
		s.Spec.ClusterIPs = []string{s.Spec.ClusterIP}
	} else if s.Spec.ClusterIP == corev1.ClusterIPNone && len(s.Spec.ClusterIPs) == 0 {
		s.Spec.ClusterIPs = []string{corev1.ClusterIPNone}
	}
	if s.Spec.Type == corev1.ServiceTypeNodePort || s.Spec.Type == corev1.ServiceTypeLoadBalancer {
		for i := range s.Spec.Ports {
			if s.Spec.Ports[i].NodePort == 0 {
				s.Spec.Ports[i].NodePort = int32(30000 + (h+uint64(i)*7919)%2768)
			}
		}
	}
}
