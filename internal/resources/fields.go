package resources

import (
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
)

// FieldSet returns the field-selector attributes of an object, mirroring the GetAttrs
// functions of the corresponding kube-apiserver registry strategies.
func FieldSet(obj runtime.Object, namespaced bool) fields.Set {
	m, err := meta.Accessor(obj)
	if err != nil {
		return fields.Set{}
	}
	s := fields.Set{"metadata.name": m.GetName()}
	if namespaced {
		s["metadata.namespace"] = m.GetNamespace()
	}
	switch o := obj.(type) {
	case *corev1.Pod:
		s["spec.nodeName"] = o.Spec.NodeName
		s["spec.restartPolicy"] = string(o.Spec.RestartPolicy)
		s["spec.schedulerName"] = o.Spec.SchedulerName
		s["spec.serviceAccountName"] = o.Spec.ServiceAccountName
		s["spec.hostNetwork"] = strconv.FormatBool(o.Spec.HostNetwork)
		s["status.phase"] = string(o.Status.Phase)
		s["status.podIP"] = o.Status.PodIP
		s["status.nominatedNodeName"] = o.Status.NominatedNodeName
	case *corev1.Node:
		s["spec.unschedulable"] = strconv.FormatBool(o.Spec.Unschedulable)
	case *corev1.Namespace:
		s["status.phase"] = string(o.Status.Phase)
	case *corev1.Secret:
		s["type"] = string(o.Type)
	case *corev1.Service:
		s["spec.clusterIP"] = o.Spec.ClusterIP
		s["spec.type"] = string(o.Spec.Type)
	case *corev1.Event:
		s["involvedObject.kind"] = o.InvolvedObject.Kind
		s["involvedObject.namespace"] = o.InvolvedObject.Namespace
		s["involvedObject.name"] = o.InvolvedObject.Name
		s["involvedObject.uid"] = string(o.InvolvedObject.UID)
		s["involvedObject.apiVersion"] = o.InvolvedObject.APIVersion
		s["involvedObject.resourceVersion"] = o.InvolvedObject.ResourceVersion
		s["involvedObject.fieldPath"] = o.InvolvedObject.FieldPath
		s["reason"] = o.Reason
		s["reportingComponent"] = o.ReportingController
		s["source"] = o.Source.Component
		s["type"] = o.Type
	case *appsv1.ReplicaSet:
		s["status.replicas"] = strconv.Itoa(int(o.Status.Replicas))
	case *corev1.ReplicationController:
		s["status.replicas"] = strconv.Itoa(int(o.Status.Replicas))
	case *resourcev1.ResourceSlice:
		s["spec.nodeName"] = ""
		if o.Spec.NodeName != nil {
			s["spec.nodeName"] = *o.Spec.NodeName
		}
		s["spec.driver"] = o.Spec.Driver
		s["spec.pool.name"] = o.Spec.Pool.Name
	case *batchv1.Job:
		s["status.successful"] = strconv.Itoa(int(o.Status.Succeeded))
	}
	return s
}

// SupportsField reports whether a field selector key is valid for the resource. Unknown keys
// are rejected with 400 as in Kubernetes.
func SupportsField(r *Resource, key string) bool {
	switch key {
	case "metadata.name":
		return true
	case "metadata.namespace":
		return true
	}
	s := FieldSet(r.New(), r.Namespaced)
	_, ok := s[key]
	return ok
}
