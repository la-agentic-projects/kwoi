package resources

import (
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Default applies the subset of Kubernetes API defaulting that clients commonly observe.
// It is intentionally incomplete; see docs/compatibility.md.
func Default(obj runtime.Object) {
	switch o := obj.(type) {
	case *corev1.Pod:
		defaultPodSpec(&o.Spec)
		if o.Status.Phase == "" {
			o.Status.Phase = corev1.PodPending
		}
		if o.Status.QOSClass == "" {
			o.Status.QOSClass = qosClass(&o.Spec)
		}
	case *corev1.Service:
		defaultService(o)
	case *corev1.Secret:
		if o.Type == "" {
			o.Type = corev1.SecretTypeOpaque
		}
	case *corev1.Namespace:
		if o.Status.Phase == "" {
			o.Status.Phase = corev1.NamespaceActive
		}
		if o.Labels == nil {
			o.Labels = map[string]string{}
		}
		o.Labels[corev1.LabelMetadataName] = o.Name
	case *corev1.PersistentVolumeClaim:
		if o.Spec.VolumeMode == nil {
			m := corev1.PersistentVolumeFilesystem
			o.Spec.VolumeMode = &m
		}
		if o.Status.Phase == "" {
			o.Status.Phase = corev1.ClaimPending
		}
	case *corev1.PersistentVolume:
		if o.Spec.PersistentVolumeReclaimPolicy == "" {
			o.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimRetain
		}
		if o.Status.Phase == "" {
			o.Status.Phase = corev1.VolumePending
		}
	case *appsv1.Deployment:
		if o.Spec.Replicas == nil {
			o.Spec.Replicas = ptr(int32(1))
		}
		if o.Spec.Strategy.Type == "" {
			o.Spec.Strategy.Type = appsv1.RollingUpdateDeploymentStrategyType
		}
		if o.Spec.Strategy.Type == appsv1.RollingUpdateDeploymentStrategyType {
			if o.Spec.Strategy.RollingUpdate == nil {
				o.Spec.Strategy.RollingUpdate = &appsv1.RollingUpdateDeployment{}
			}
			if o.Spec.Strategy.RollingUpdate.MaxUnavailable == nil {
				v := intstr.FromString("25%")
				o.Spec.Strategy.RollingUpdate.MaxUnavailable = &v
			}
			if o.Spec.Strategy.RollingUpdate.MaxSurge == nil {
				v := intstr.FromString("25%")
				o.Spec.Strategy.RollingUpdate.MaxSurge = &v
			}
		}
		if o.Spec.RevisionHistoryLimit == nil {
			o.Spec.RevisionHistoryLimit = ptr(int32(10))
		}
		if o.Spec.ProgressDeadlineSeconds == nil {
			o.Spec.ProgressDeadlineSeconds = ptr(int32(600))
		}
		defaultPodSpec(&o.Spec.Template.Spec)
	case *appsv1.ReplicaSet:
		if o.Spec.Replicas == nil {
			o.Spec.Replicas = ptr(int32(1))
		}
		defaultPodSpec(&o.Spec.Template.Spec)
	case *appsv1.StatefulSet:
		if o.Spec.Replicas == nil {
			o.Spec.Replicas = ptr(int32(1))
		}
		if o.Spec.PodManagementPolicy == "" {
			o.Spec.PodManagementPolicy = appsv1.OrderedReadyPodManagement
		}
		if o.Spec.UpdateStrategy.Type == "" {
			o.Spec.UpdateStrategy.Type = appsv1.RollingUpdateStatefulSetStrategyType
		}
		if o.Spec.RevisionHistoryLimit == nil {
			o.Spec.RevisionHistoryLimit = ptr(int32(10))
		}
		if o.Spec.UpdateStrategy.Type == appsv1.RollingUpdateStatefulSetStrategyType {
			ru := o.Spec.UpdateStrategy.RollingUpdate
			if ru == nil {
				ru = &appsv1.RollingUpdateStatefulSetStrategy{}
				o.Spec.UpdateStrategy.RollingUpdate = ru
			}
			if ru.Partition == nil {
				ru.Partition = ptr(int32(0))
			}
			if ru.MaxUnavailable == nil {
				v := intstr.FromInt32(1)
				ru.MaxUnavailable = &v
			}
		}
		if o.Spec.PersistentVolumeClaimRetentionPolicy == nil {
			o.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{}
		}
		if p := o.Spec.PersistentVolumeClaimRetentionPolicy; p.WhenDeleted == "" {
			p.WhenDeleted = appsv1.RetainPersistentVolumeClaimRetentionPolicyType
		}
		if p := o.Spec.PersistentVolumeClaimRetentionPolicy; p.WhenScaled == "" {
			p.WhenScaled = appsv1.RetainPersistentVolumeClaimRetentionPolicyType
		}
		for i := range o.Spec.VolumeClaimTemplates {
			t := &o.Spec.VolumeClaimTemplates[i]
			t.APIVersion, t.Kind = "v1", "PersistentVolumeClaim"
			if t.Spec.VolumeMode == nil {
				m := corev1.PersistentVolumeFilesystem
				t.Spec.VolumeMode = &m
			}
			if t.Status.Phase == "" {
				t.Status.Phase = corev1.ClaimPending
			}
		}
		defaultPodSpec(&o.Spec.Template.Spec)
	case *appsv1.DaemonSet:
		if o.Spec.UpdateStrategy.Type == "" {
			o.Spec.UpdateStrategy.Type = appsv1.RollingUpdateDaemonSetStrategyType
		}
		if o.Spec.UpdateStrategy.Type == appsv1.RollingUpdateDaemonSetStrategyType {
			ru := o.Spec.UpdateStrategy.RollingUpdate
			if ru == nil {
				ru = &appsv1.RollingUpdateDaemonSet{}
				o.Spec.UpdateStrategy.RollingUpdate = ru
			}
			if ru.MaxUnavailable == nil {
				v := intstr.FromInt32(1)
				ru.MaxUnavailable = &v
			}
			if ru.MaxSurge == nil {
				v := intstr.FromInt32(0)
				ru.MaxSurge = &v
			}
		}
		if o.Spec.RevisionHistoryLimit == nil {
			o.Spec.RevisionHistoryLimit = ptr(int32(10))
		}
		defaultPodSpec(&o.Spec.Template.Spec)
	case *batchv1.Job:
		defaultJob(o)
		if o.Spec.BackoffLimit == nil {
			o.Spec.BackoffLimit = ptr(int32(6))
		}
		if o.Spec.Completions == nil && o.Spec.Parallelism == nil {
			o.Spec.Completions = ptr(int32(1))
		}
		if o.Spec.Parallelism == nil {
			o.Spec.Parallelism = ptr(int32(1))
		}
		if o.Spec.Template.Spec.RestartPolicy == "" {
			o.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
		}
		defaultPodSpec(&o.Spec.Template.Spec)
	case *batchv1.CronJob:
		if o.Spec.ConcurrencyPolicy == "" {
			o.Spec.ConcurrencyPolicy = batchv1.AllowConcurrent
		}
		if o.Spec.Suspend == nil {
			o.Spec.Suspend = ptr(false)
		}
		if o.Spec.SuccessfulJobsHistoryLimit == nil {
			o.Spec.SuccessfulJobsHistoryLimit = ptr(int32(3))
		}
		if o.Spec.FailedJobsHistoryLimit == nil {
			o.Spec.FailedJobsHistoryLimit = ptr(int32(1))
		}
		if o.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy == "" {
			o.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
		}
		defaultPodSpec(&o.Spec.JobTemplate.Spec.Template.Spec)
	case *admissionregistrationv1.ValidatingWebhookConfiguration:
		for i := range o.Webhooks {
			w := &o.Webhooks[i]
			defaultWebhook(&w.FailurePolicy, &w.MatchPolicy, &w.TimeoutSeconds, &w.NamespaceSelector, &w.ObjectSelector, w.Rules)
		}
	case *admissionregistrationv1.MutatingWebhookConfiguration:
		for i := range o.Webhooks {
			w := &o.Webhooks[i]
			defaultWebhook(&w.FailurePolicy, &w.MatchPolicy, &w.TimeoutSeconds, &w.NamespaceSelector, &w.ObjectSelector, w.Rules)
			if w.ReinvocationPolicy == nil {
				w.ReinvocationPolicy = ptr(admissionregistrationv1.NeverReinvocationPolicy)
			}
		}
	case *admissionregistrationv1.ValidatingAdmissionPolicy:
		if o.Spec.FailurePolicy == nil {
			o.Spec.FailurePolicy = ptr(admissionregistrationv1.Fail)
		}
		defaultMatchResources(o.Spec.MatchConstraints)
	case *admissionregistrationv1.MutatingAdmissionPolicy:
		if o.Spec.FailurePolicy == nil {
			o.Spec.FailurePolicy = ptr(admissionregistrationv1.Fail)
		}
		defaultMatchResources(o.Spec.MatchConstraints)
	case *admissionregistrationv1.ValidatingAdmissionPolicyBinding:
		defaultMatchResources(o.Spec.MatchResources)
	case *admissionregistrationv1.MutatingAdmissionPolicyBinding:
		defaultMatchResources(o.Spec.MatchResources)
	case *rbacv1.RoleBinding:
		if o.RoleRef.APIGroup == "" {
			o.RoleRef.APIGroup = rbacv1.GroupName
		}
	case *rbacv1.ClusterRoleBinding:
		if o.RoleRef.APIGroup == "" {
			o.RoleRef.APIGroup = rbacv1.GroupName
		}
	}
}

func defaultPodSpec(s *corev1.PodSpec) {
	if s.RestartPolicy == "" {
		s.RestartPolicy = corev1.RestartPolicyAlways
	}
	if s.TerminationGracePeriodSeconds == nil {
		s.TerminationGracePeriodSeconds = ptr(int64(30))
	}
	if s.DNSPolicy == "" {
		s.DNSPolicy = corev1.DNSClusterFirst
	}
	if s.SecurityContext == nil {
		s.SecurityContext = &corev1.PodSecurityContext{}
	}
	if s.SchedulerName == "" {
		s.SchedulerName = corev1.DefaultSchedulerName
	}
	for i := range s.InitContainers {
		defaultContainer(&s.InitContainers[i])
	}
	for i := range s.Containers {
		defaultContainer(&s.Containers[i])
	}
	for i := range s.Volumes {
		v := &s.Volumes[i]
		if v.ConfigMap != nil && v.ConfigMap.DefaultMode == nil {
			v.ConfigMap.DefaultMode = ptr(corev1.ConfigMapVolumeSourceDefaultMode)
		}
		if v.Secret != nil && v.Secret.DefaultMode == nil {
			v.Secret.DefaultMode = ptr(corev1.SecretVolumeSourceDefaultMode)
		}
	}
}

func defaultContainer(c *corev1.Container) {
	if c.TerminationMessagePath == "" {
		c.TerminationMessagePath = corev1.TerminationMessagePathDefault
	}
	if c.TerminationMessagePolicy == "" {
		c.TerminationMessagePolicy = corev1.TerminationMessageReadFile
	}
	if c.ImagePullPolicy == "" {
		c.ImagePullPolicy = corev1.PullIfNotPresent
		if imageTagIsLatest(c.Image) {
			c.ImagePullPolicy = corev1.PullAlways
		}
	}
	for i := range c.Ports {
		if c.Ports[i].Protocol == "" {
			c.Ports[i].Protocol = corev1.ProtocolTCP
		}
	}
}

func imageTagIsLatest(image string) bool {
	// An image without tag/digest, or with tag "latest", defaults to Always.
	if image == "" {
		return false
	}
	last := image
	for i := len(image) - 1; i >= 0; i-- {
		if image[i] == '/' {
			last = image[i+1:]
			break
		}
	}
	for i := 0; i < len(last); i++ {
		if last[i] == '@' {
			return false
		}
	}
	for i := len(last) - 1; i >= 0; i-- {
		if last[i] == ':' {
			return last[i+1:] == "latest"
		}
	}
	return true
}

func defaultService(o *corev1.Service) {
	if o.Spec.Type == "" {
		o.Spec.Type = corev1.ServiceTypeClusterIP
	}
	if o.Spec.SessionAffinity == "" {
		o.Spec.SessionAffinity = corev1.ServiceAffinityNone
	}
	if o.Spec.Type != corev1.ServiceTypeExternalName {
		if o.Spec.InternalTrafficPolicy == nil {
			p := corev1.ServiceInternalTrafficPolicyCluster
			o.Spec.InternalTrafficPolicy = &p
		}
		if len(o.Spec.IPFamilies) == 0 {
			o.Spec.IPFamilies = []corev1.IPFamily{corev1.IPv4Protocol}
		}
		if o.Spec.IPFamilyPolicy == nil {
			p := corev1.IPFamilyPolicySingleStack
			o.Spec.IPFamilyPolicy = &p
		}
	}
	if (o.Spec.Type == corev1.ServiceTypeNodePort || o.Spec.Type == corev1.ServiceTypeLoadBalancer) && o.Spec.ExternalTrafficPolicy == "" {
		o.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyCluster
	}
	for i := range o.Spec.Ports {
		p := &o.Spec.Ports[i]
		if p.Protocol == "" {
			p.Protocol = corev1.ProtocolTCP
		}
		if p.TargetPort.Type == intstr.Int && p.TargetPort.IntVal == 0 && p.TargetPort.StrVal == "" {
			p.TargetPort = intstr.FromInt32(p.Port)
		}
	}
}

func qosClass(s *corev1.PodSpec) corev1.PodQOSClass {
	hasReq, guaranteed := false, true
	for _, c := range s.Containers {
		if len(c.Resources.Requests) > 0 || len(c.Resources.Limits) > 0 {
			hasReq = true
		}
		for _, r := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			l, ok := c.Resources.Limits[r]
			if !ok {
				guaranteed = false
				continue
			}
			if q, ok := c.Resources.Requests[r]; ok && q.Cmp(l) != 0 {
				guaranteed = false
			}
		}
	}
	switch {
	case !hasReq:
		return corev1.PodQOSBestEffort
	case guaranteed:
		return corev1.PodQOSGuaranteed
	default:
		return corev1.PodQOSBurstable
	}
}

func ptr[T any](v T) *T { return &v }

// defaultMatchResources mirrors kube-apiserver's admissionregistration/v1 MatchResources defaults.
func defaultMatchResources(m *admissionregistrationv1.MatchResources) {
	if m == nil {
		return
	}
	if m.MatchPolicy == nil {
		m.MatchPolicy = ptr(admissionregistrationv1.Equivalent)
	}
	if m.NamespaceSelector == nil {
		m.NamespaceSelector = &metav1.LabelSelector{}
	}
	if m.ObjectSelector == nil {
		m.ObjectSelector = &metav1.LabelSelector{}
	}
	for _, rules := range [][]admissionregistrationv1.NamedRuleWithOperations{m.ResourceRules, m.ExcludeResourceRules} {
		for i := range rules {
			if rules[i].Scope == nil {
				rules[i].Scope = ptr(admissionregistrationv1.AllScopes)
			}
		}
	}
}

// defaultWebhook mirrors kube-apiserver's admissionregistration/v1 webhook defaults.
func defaultWebhook(fp **admissionregistrationv1.FailurePolicyType, mp **admissionregistrationv1.MatchPolicyType, timeout **int32,
	nsSel, objSel **metav1.LabelSelector, rules []admissionregistrationv1.RuleWithOperations) {
	if *fp == nil {
		*fp = ptr(admissionregistrationv1.Fail)
	}
	if *mp == nil {
		*mp = ptr(admissionregistrationv1.Equivalent)
	}
	if *timeout == nil {
		*timeout = ptr(int32(10))
	}
	if *nsSel == nil {
		*nsSel = &metav1.LabelSelector{}
	}
	if *objSel == nil {
		*objSel = &metav1.LabelSelector{}
	}
	for i := range rules {
		if rules[i].Scope == nil {
			rules[i].Scope = ptr(admissionregistrationv1.AllScopes)
		}
	}
}

// Job labels (batch/v1).
const (
	JobControllerUIDLabel       = "batch.kubernetes.io/controller-uid"
	JobNameLabel                = "batch.kubernetes.io/job-name"
	LegacyJobControllerUIDLabel = "controller-uid"
	LegacyJobNameLabel          = "job-name"
)

// defaultJob applies kube-apiserver's Job defaults and, for a Job with a UID and without
// manualSelector, generates the selector and template labels (job strategy generateSelector).
func defaultJob(o *batchv1.Job) {
	if o.Spec.CompletionMode == nil {
		m := batchv1.NonIndexedCompletion
		o.Spec.CompletionMode = &m
	}
	if o.Spec.Suspend == nil {
		o.Spec.Suspend = ptr(false)
	}
	if o.Spec.PodReplacementPolicy == nil {
		p := batchv1.TerminatingOrFailed
		if o.Spec.PodFailurePolicy != nil {
			p = batchv1.Failed
		}
		o.Spec.PodReplacementPolicy = &p
	}
	if o.Spec.ManualSelector != nil && *o.Spec.ManualSelector {
		return
	}
	if o.Spec.ManualSelector == nil {
		o.Spec.ManualSelector = ptr(false)
	}
	if o.UID == "" || o.Spec.Selector != nil {
		return
	}
	l := o.Spec.Template.Labels
	if l == nil {
		l = map[string]string{}
	}
	if _, ok := l[LegacyJobNameLabel]; !ok {
		l[LegacyJobNameLabel] = o.Name
	}
	l[JobNameLabel] = o.Name
	if _, ok := l[LegacyJobControllerUIDLabel]; !ok {
		l[LegacyJobControllerUIDLabel] = string(o.UID)
	}
	l[JobControllerUIDLabel] = string(o.UID)
	o.Spec.Template.Labels = l
	o.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{JobControllerUIDLabel: string(o.UID)}}
	if len(o.Labels) == 0 {
		o.Labels = map[string]string{}
		for k, v := range l {
			o.Labels[k] = v
		}
	}
}
