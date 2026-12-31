package registry

import (
	"crypto/x509"
	"encoding/pem"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"kwoi.dev/kwoi/internal/resources"
)

// Validate performs a deliberately small subset of Kubernetes validation: object names,
// immutable fields, and the workload invariants the simulation relies on. old is nil on create.
func Validate(res *resources.Resource, obj, old runtime.Object) field.ErrorList {
	var errs field.ErrorList
	m, err := meta.Accessor(obj)
	if err != nil {
		return field.ErrorList{field.InternalError(nil, err)}
	}
	namePath := field.NewPath("metadata", "name")
	name := m.GetName()
	if name == "" {
		errs = append(errs, field.Required(namePath, "name or generateName is required"))
	} else if !isCRD(res) { // CRD validation checks the name
		var msgs []string
		switch {
		case res.GVR.Resource == "namespaces":
			msgs = validation.IsDNS1123Label(name)
		case res.GVR.Resource == "services":
			msgs = validation.IsDNS1035Label(name)
		case res.GVR.Group == "rbac.authorization.k8s.io":
			msgs = pathSegmentName(name)
		default:
			msgs = validation.IsDNS1123Subdomain(name)
		}
		for _, msg := range msgs {
			errs = append(errs, field.Invalid(namePath, name, msg))
		}
	}
	for k, v := range m.GetLabels() {
		for _, msg := range validation.IsQualifiedName(k) {
			errs = append(errs, field.Invalid(field.NewPath("metadata", "labels"), k, msg))
		}
		for _, msg := range validation.IsValidLabelValue(v) {
			errs = append(errs, field.Invalid(field.NewPath("metadata", "labels"), v, msg))
		}
	}
	if isCRD(res) {
		errs = append(errs, validateCRD(obj.(*unstructured.Unstructured), old)...)
	}
	switch o := obj.(type) {
	case *corev1.Pod:
		errs = append(errs, validatePodSpec(&o.Spec, field.NewPath("spec"))...)
		if old != nil {
			op := old.(*corev1.Pod)
			if op.Spec.NodeName != "" && o.Spec.NodeName != op.Spec.NodeName {
				errs = append(errs, field.Forbidden(field.NewPath("spec", "nodeName"), "pod updates may not change fields other than those allowed"))
			}
		}
	case *appsv1.Deployment:
		errs = append(errs, validateSelector(o.Spec.Selector, o.Spec.Template.Labels)...)
		errs = append(errs, validatePodSpec(&o.Spec.Template.Spec, field.NewPath("spec", "template", "spec"))...)
		if old != nil && !equalSelector(old.(*appsv1.Deployment).Spec.Selector, o.Spec.Selector) {
			errs = append(errs, field.Invalid(field.NewPath("spec", "selector"), o.Spec.Selector, "field is immutable"))
		}
	case *appsv1.ReplicaSet:
		errs = append(errs, validateSelector(o.Spec.Selector, o.Spec.Template.Labels)...)
		errs = append(errs, validatePodSpec(&o.Spec.Template.Spec, field.NewPath("spec", "template", "spec"))...)
	case *appsv1.StatefulSet:
		errs = append(errs, validateSelector(o.Spec.Selector, o.Spec.Template.Labels)...)
	case *appsv1.DaemonSet:
		errs = append(errs, validateSelector(o.Spec.Selector, o.Spec.Template.Labels)...)
	case *corev1.ConfigMap:
		if old != nil {
			oc := old.(*corev1.ConfigMap)
			if oc.Immutable != nil && *oc.Immutable && (!mapsEqual(oc.Data, o.Data) || o.Immutable == nil || !*o.Immutable) {
				errs = append(errs, field.Forbidden(field.NewPath("data"), "field is immutable when `immutable` is set"))
			}
		}
	case *certificatesv1.CertificateSigningRequest:
		errs = append(errs, validateCSR(o)...)
	case *admissionregistrationv1.MutatingAdmissionPolicy:
		if o.Spec.ReinvocationPolicy == "" {
			errs = append(errs, field.Required(field.NewPath("spec", "reinvocationPolicy"), ""))
		}
	case *admissionregistrationv1.ValidatingAdmissionPolicyBinding:
		if o.Spec.PolicyName == "" {
			errs = append(errs, field.Required(field.NewPath("spec", "policyName"), ""))
		}
	case *admissionregistrationv1.MutatingAdmissionPolicyBinding:
		if o.Spec.PolicyName == "" {
			errs = append(errs, field.Required(field.NewPath("spec", "policyName"), ""))
		}
	case *corev1.Service:
		if old != nil {
			os := old.(*corev1.Service)
			if os.Spec.ClusterIP != "" && o.Spec.ClusterIP != "" && os.Spec.ClusterIP != o.Spec.ClusterIP {
				errs = append(errs, field.Invalid(field.NewPath("spec", "clusterIP"), o.Spec.ClusterIP, "field is immutable"))
			}
		}
	}
	return errs
}

func pathSegmentName(name string) []string {
	if name == "." || name == ".." {
		return []string{"may not be '.' or '..'"}
	}
	if strings.ContainsAny(name, "/%") {
		return []string{"may not contain '/' or '%'"}
	}
	return nil
}

func validatePodSpec(s *corev1.PodSpec, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(s.Containers) == 0 {
		errs = append(errs, field.Required(p.Child("containers"), ""))
	}
	seen := map[string]bool{}
	for i, c := range s.Containers {
		cp := p.Child("containers").Index(i)
		if c.Name == "" {
			errs = append(errs, field.Required(cp.Child("name"), ""))
		} else {
			for _, msg := range validation.IsDNS1123Label(c.Name) {
				errs = append(errs, field.Invalid(cp.Child("name"), c.Name, msg))
			}
			if seen[c.Name] {
				errs = append(errs, field.Duplicate(cp.Child("name"), c.Name))
			}
			seen[c.Name] = true
		}
		if strings.TrimSpace(c.Image) == "" {
			errs = append(errs, field.Required(cp.Child("image"), ""))
		}
	}
	return errs
}

func validateSelector(sel *metav1.LabelSelector, tmplLabels map[string]string) field.ErrorList {
	p := field.NewPath("spec", "selector")
	if sel == nil || (len(sel.MatchLabels) == 0 && len(sel.MatchExpressions) == 0) {
		return field.ErrorList{field.Required(p, "")}
	}
	s, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil {
		return field.ErrorList{field.Invalid(p, sel, err.Error())}
	}
	if !s.Matches(labels.Set(tmplLabels)) {
		return field.ErrorList{field.Invalid(field.NewPath("spec", "template", "metadata", "labels"), tmplLabels, "`selector` does not match template `labels`")}
	}
	return nil
}

func equalSelector(a, b *metav1.LabelSelector) bool {
	sa, _ := metav1.LabelSelectorAsSelector(a)
	sb, _ := metav1.LabelSelectorAsSelector(b)
	return sa.String() == sb.String()
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// validateCSR mirrors the kube-apiserver checks clients hit: a PEM CERTIFICATE REQUEST, a signer
// and usages (updates keep the stored spec, see Registry.updateFrom).
func validateCSR(o *certificatesv1.CertificateSigningRequest) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")
	if blk, _ := pem.Decode(o.Spec.Request); blk == nil || blk.Type != "CERTIFICATE REQUEST" {
		errs = append(errs, field.Invalid(spec.Child("request"), string(o.Spec.Request), "PEM block type must be CERTIFICATE REQUEST"))
	} else if _, err := x509.ParseCertificateRequest(blk.Bytes); err != nil {
		errs = append(errs, field.Invalid(spec.Child("request"), string(o.Spec.Request), err.Error()))
	}
	if o.Spec.SignerName == "" {
		errs = append(errs, field.Required(spec.Child("signerName"), ""))
	}
	if len(o.Spec.Usages) == 0 {
		errs = append(errs, field.Required(spec.Child("usages"), ""))
	}
	return errs
}
