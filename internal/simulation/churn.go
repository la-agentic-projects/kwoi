package simulation

import (
	"errors"
	"strconv"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/scenario"
)

// ChurnConfigMapName is the ConfigMap in kube-system that the configmap churn changes.
const ChurnConfigMapName = "kwoi-churn"

var errNoNodes = errors.New("cluster has no nodes")

// Churn performs one churn update (scenario.Churner): it changes a ConfigMap, renews a node
// Lease like a kubelet heartbeat, or refreshes a node's Ready heartbeat like a kubelet status
// report. seq rotates over the cluster's nodes.
func (e *Engine) Churn(c *cluster.Cluster, object string, seq int64) error {
	cs := c.Store
	switch object {
	case scenario.ChurnLease:
		n := c.Config().Nodes
		if n <= 0 {
			return errNoNodes
		}
		node := e.nodeName(int(seq % int64(n)))
		now := metav1.NewMicroTime(time.Now())
		_, err := e.reg.GuaranteedUpdate(cs, e.leases, corev1.NamespaceNodeLease, node, registry.WriteOptions{FieldManager: "kubelet"}, func(cur runtime.Object) (runtime.Object, error) {
			l := cur.(*coordinationv1.Lease)
			l.Spec.RenewTime = &now
			return l, nil
		})
		if apierrors.IsNotFound(err) {
			holder, dur := node, int32(40)
			_, err = e.reg.Create(cs, e.leases, &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: node, Namespace: corev1.NamespaceNodeLease},
				Spec: coordinationv1.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &dur, RenewTime: &now}}, registry.WriteOptions{FieldManager: "kubelet"})
		}
		return err
	case scenario.ChurnNodeStatus:
		n := c.Config().Nodes
		if n <= 0 {
			return errNoNodes
		}
		node := e.nodeName(int(seq % int64(n)))
		_, err := e.reg.GuaranteedUpdate(cs, e.nodes, "", node, registry.WriteOptions{FieldManager: "kubelet", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
			nd := cur.(*corev1.Node)
			now := metav1.Now()
			for i := range nd.Status.Conditions {
				if nd.Status.Conditions[i].Type == corev1.NodeReady {
					nd.Status.Conditions[i].LastHeartbeatTime = now
				}
			}
			return nd, nil
		})
		return err
	default:
		val := strconv.FormatInt(seq, 10)
		_, err := e.reg.GuaranteedUpdate(cs, e.configmaps, metav1.NamespaceSystem, ChurnConfigMapName, registry.WriteOptions{FieldManager: "kwoi-churn"}, func(cur runtime.Object) (runtime.Object, error) {
			cm := cur.(*corev1.ConfigMap)
			cm.Data = map[string]string{"seq": val}
			return cm, nil
		})
		if apierrors.IsNotFound(err) {
			_, err = e.reg.Create(cs, e.configmaps, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: ChurnConfigMapName, Namespace: metav1.NamespaceSystem},
				Data: map[string]string{"seq": val}}, registry.WriteOptions{FieldManager: "kwoi-churn"})
		}
		return err
	}
}
