package simulation

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// ManagedNodeLabel marks nodes created from the cluster's node count.
const ManagedNodeLabel = "kwoi.dev/managed-node"

var systemNamespaces = []string{"default", "kube-system", "kube-public", "kube-node-lease"}

// RootCAConfigMap is the per-namespace CA bundle published by kube-controller-manager.
const RootCAConfigMap = "kube-root-ca.crt"

// RootCA is the CA bundle published into kube-root-ca.crt ConfigMaps (set by the server).
var RootCA = ""

// bootstrap creates the objects every new cluster has: system namespaces and the default
// "kubernetes" Service. Nodes are created asynchronously by the node pool controller.
func (e *Engine) bootstrap(c *cluster.Cluster) {
	cs := c.Store
	for _, ns := range systemNamespaces {
		obj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
		if _, err := e.reg.Create(cs, e.namespaces, obj, registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil && !apierrors.IsAlreadyExists(err) {
			e.log.Warn("bootstrap namespace", "cluster", c.Name, "err", err)
		}
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default", Labels: map[string]string{"component": "apiserver", "provider": "kubernetes"}},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.1", Ports: []corev1.ServicePort{{Name: "https", Port: 443, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(6443)}}},
	}
	if _, err := e.reg.Create(cs, e.services, svc, registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil && !apierrors.IsAlreadyExists(err) {
		e.log.Warn("bootstrap service", "cluster", c.Name, "err", err)
	}
	e.add(key{c: c, kind: ctrlNodePool})
}

func (e *Engine) nodeName(i int) string { return fmt.Sprintf("%s-%d", e.cfg.NodeNamePrefix, i) }

// syncNodePool makes the number of managed nodes match the cluster configuration.
func (e *Engine) syncNodePool(k key) error {
	cs := k.c.Store
	want := k.c.Config().Nodes
	lr, err := cs.List(e.nodes.ID, memory.ListOptions{})
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, o := range lr.Items {
		if strings.HasPrefix(o.Name, e.cfg.NodeNamePrefix+"-") {
			have[o.Name] = true
		}
	}
	for i := 0; i < want; i++ {
		n := e.nodeName(i)
		if have[n] {
			delete(have, n)
			continue
		}
		if _, err := e.reg.Create(cs, e.nodes, e.newNode(k.c, i), registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
	extra := make([]string, 0, len(have))
	for n := range have {
		extra = append(extra, n)
	}
	sort.Strings(extra)
	for _, n := range extra {
		if _, _, err := e.reg.Delete(cs, e.nodes, "", n, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (e *Engine) kubeletVersion(c *cluster.Cluster) string {
	if v := c.Config().KubernetesVersion; v != "" {
		return v
	}
	if v, ok := e.cat.ReferenceVersion()["gitVersion"].(string); ok {
		return v
	}
	return "v0.0.0"
}

func (e *Engine) newNode(c *cluster.Cluster, i int) *corev1.Node {
	name := e.nodeName(i)
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{
			"beta.kubernetes.io/arch": "amd64", "beta.kubernetes.io/os": "linux",
			"kubernetes.io/arch": "amd64", "kubernetes.io/hostname": name, "kubernetes.io/os": "linux",
			"node.kubernetes.io/instance-type": "kwoi", "type": "kwoi", ManagedNodeLabel: "true",
		}, Annotations: map[string]string{"node.alpha.kubernetes.io/ttl": "0", "kwoi.dev/simulated": "true"}},
		Spec: corev1.NodeSpec{PodCIDR: fmt.Sprintf("10.244.%d.0/24", i%256), PodCIDRs: []string{fmt.Sprintf("10.244.%d.0/24", i%256)}, ProviderID: "kwoi://" + c.Name + "/" + name},
	}
}

// syncNode fills in the status a kubelet would report. Node heartbeats are not simulated:
// conditions are set once (idle clusters consume no CPU).
func (e *Engine) syncNode(k key) error {
	cs := k.c.Store
	_, err := e.reg.GuaranteedUpdate(cs, e.nodes, "", k.name, registry.WriteOptions{FieldManager: "kubelet", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
		n := cur.(*corev1.Node)
		if len(n.Status.Conditions) > 0 {
			return n, nil
		}
		now := metav1.NewTime(time.Now().Truncate(time.Second))
		idx := 0
		if s, ok := strings.CutPrefix(n.Name, e.cfg.NodeNamePrefix+"-"); ok {
			idx, _ = strconv.Atoi(s)
		}
		capacity := corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(e.cfg.NodeCPU), corev1.ResourceMemory: resource.MustParse(e.cfg.NodeMemory),
			corev1.ResourcePods: resource.MustParse(e.cfg.NodePods), corev1.ResourceEphemeralStorage: resource.MustParse("100Gi"),
		}
		n.Status = corev1.NodeStatus{
			Capacity: capacity, Allocatable: capacity.DeepCopy(), Phase: corev1.NodeRunning,
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientMemory", Message: "kubelet has sufficient memory available", LastHeartbeatTime: now, LastTransitionTime: now},
				{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasNoDiskPressure", Message: "kubelet has no disk pressure", LastHeartbeatTime: now, LastTransitionTime: now},
				{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientPID", Message: "kubelet has sufficient PID available", LastHeartbeatTime: now, LastTransitionTime: now},
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue, Reason: "KubeletReady", Message: "kubelet is posting ready status (simulated by kwoi)", LastHeartbeatTime: now, LastTransitionTime: now},
			},
			Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeInternalIP, Address: fmt.Sprintf("172.18.%d.%d", (idx/250)%256, idx%250+2)},
				{Type: corev1.NodeHostName, Address: n.Name},
			},
			DaemonEndpoints: corev1.NodeDaemonEndpoints{KubeletEndpoint: corev1.DaemonEndpoint{Port: 10250}},
			NodeInfo: corev1.NodeSystemInfo{
				MachineID: fmt.Sprintf("%032x", registry.Hash64(e.cfg.Seed, k.c.Name, n.Name)), SystemUUID: string(n.UID), BootID: string(n.UID),
				KernelVersion: "6.0.0-kwoi", OSImage: "KWOI simulated node", ContainerRuntimeVersion: e.cfg.ContainerRuntime,
				KubeletVersion: e.kubeletVersion(k.c), KubeProxyVersion: "", OperatingSystem: "linux", Architecture: "amd64",
			},
		}
		return n, nil
	})
	return err
}

// syncNamespace creates per-namespace defaults (ServiceAccount "default", ConfigMap
// "kube-root-ca.crt") and finalizes terminating namespaces by deleting their content.
func (e *Engine) syncNamespace(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.namespaces.ID, "", k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.namespaces, o)
	if err != nil {
		return err
	}
	ns := obj.(*corev1.Namespace)
	if ns.DeletionTimestamp == nil {
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: ns.Name}}
		if _, err := e.reg.Create(cs, e.serviceaccounts, sa, registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil && !apierrors.IsAlreadyExists(err) && !apierrors.IsForbidden(err) {
			return err
		}
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: RootCAConfigMap, Namespace: ns.Name,
			Annotations: map[string]string{"kubernetes.io/description": "Contains a CA bundle that can be used to verify the kube-apiserver when using internal endpoints such as the internal service IP or kubernetes.default.svc. No other usage is guaranteed across distributions of Kubernetes clusters."}},
			Data: map[string]string{"ca.crt": RootCA}}
		if _, err := e.reg.Create(cs, e.configmaps, cm, registry.WriteOptions{FieldManager: "kube-controller-manager"}); err != nil && !apierrors.IsAlreadyExists(err) && !apierrors.IsForbidden(err) {
			return err
		}
		return nil
	}
	// Terminating: delete content, then remove the "kubernetes" finalizer.
	refs := cs.NamespaceObjects(ns.Name)
	for _, ref := range refs {
		res := k.c.Resources().Get(ref.Resource)
		if res == nil {
			continue
		}
		if _, _, err := e.reg.Delete(cs, res, ref.Namespace, ref.Name, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	if len(cs.NamespaceObjects(ns.Name)) > 0 {
		e.addAfter(k, 500*time.Millisecond)
		return nil
	}
	if len(ns.Spec.Finalizers) == 0 {
		return nil
	}
	_, err = e.reg.GuaranteedUpdate(cs, e.namespaces, "", ns.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "finalize"}, func(cur runtime.Object) (runtime.Object, error) {
		n := cur.(*corev1.Namespace)
		n.Spec.Finalizers = nil
		return n, nil
	})
	return err
}
