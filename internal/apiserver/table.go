package apiserver

import (
	"fmt"
	certificatesv1 "k8s.io/api/certificates/v1"
	"sort"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/client-go/util/jsonpath"

	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
)

type column struct {
	name, typ, format string
	priority          int32
}

var nameCol = column{"Name", "string", "name", 0}
var ageCol = column{"Age", "string", "", 0}

// table converts objects into a meta.k8s.io/v1 Table, mirroring kubectl's server-side
// printing for the most common types (simplified; see docs/compatibility.md).
func (s *Server) table(res *resources.Resource, objs []*storage.Object, rv, includeObject string) (*metav1.Table, error) {
	t := &metav1.Table{TypeMeta: metav1.TypeMeta{Kind: "Table", APIVersion: "meta.k8s.io/v1"}}
	t.ResourceVersion = rv
	cols, row := printerFor(res)
	for _, c := range cols {
		t.ColumnDefinitions = append(t.ColumnDefinitions, metav1.TableColumnDefinition{Name: c.name, Type: c.typ, Format: c.format, Priority: c.priority})
	}
	now := time.Now()
	for _, o := range objs {
		obj, err := registry.DecodeStored(res, o)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		r := metav1.TableRow{Cells: row(obj, now)}
		switch includeObject {
		case "None":
		case "Object":
			r.Object.Raw = registry.FullJSON(res, o)
		default:
			pm, err := partialMetadata(o)
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
			r.Object.Raw = pm
		}
		t.Rows = append(t.Rows, r)
	}
	if t.Rows == nil {
		t.Rows = []metav1.TableRow{}
	}
	return t, nil
}

func age(obj runtime.Object, now time.Time) string {
	m, _ := meta.Accessor(obj)
	ts := m.GetCreationTimestamp()
	if ts.IsZero() {
		return "<unknown>"
	}
	return duration.HumanDuration(now.Sub(ts.Time))
}

func name(obj runtime.Object) string {
	m, _ := meta.Accessor(obj)
	return m.GetName()
}

type rowFunc func(obj runtime.Object, now time.Time) []any

func printerFor(res *resources.Resource) ([]column, rowFunc) {
	if len(res.PrinterColumns) > 0 {
		return customPrinter(res)
	}
	switch res.GVR.Resource {
	case "pods":
		return []column{nameCol, {"Ready", "string", "", 0}, {"Status", "string", "", 0}, {"Restarts", "string", "", 0}, ageCol,
				{"IP", "string", "", 1}, {"Node", "string", "", 1}, {"Nominated Node", "string", "", 1}, {"Readiness Gates", "string", "", 1}},
			func(obj runtime.Object, now time.Time) []any {
				p := obj.(*corev1.Pod)
				ready, restarts := 0, int32(0)
				for _, cs := range p.Status.ContainerStatuses {
					if cs.Ready {
						ready++
					}
					restarts += cs.RestartCount
				}
				nominated := p.Status.NominatedNodeName
				if nominated == "" {
					nominated = "<none>"
				}
				ip, node := p.Status.PodIP, p.Spec.NodeName
				if ip == "" {
					ip = "<none>"
				}
				if node == "" {
					node = "<none>"
				}
				return []any{p.Name, fmt.Sprintf("%d/%d", ready, len(p.Spec.Containers)), podStatus(p), fmt.Sprint(restarts), age(obj, now), ip, node, nominated, "<none>"}
			}
	case "deployments":
		return []column{nameCol, {"Ready", "string", "", 0}, {"Up-to-date", "integer", "", 0}, {"Available", "integer", "", 0}, ageCol,
				{"Containers", "string", "", 1}, {"Images", "string", "", 1}, {"Selector", "string", "", 1}},
			func(obj runtime.Object, now time.Time) []any {
				d := obj.(*appsv1.Deployment)
				want := int32(0)
				if d.Spec.Replicas != nil {
					want = *d.Spec.Replicas
				}
				c, i := containers(d.Spec.Template.Spec)
				sel, _ := metav1.LabelSelectorAsSelector(d.Spec.Selector)
				return []any{d.Name, fmt.Sprintf("%d/%d", d.Status.ReadyReplicas, want), int64(d.Status.UpdatedReplicas), int64(d.Status.AvailableReplicas), age(obj, now), c, i, sel.String()}
			}
	case "replicasets":
		return []column{nameCol, {"Desired", "integer", "", 0}, {"Current", "integer", "", 0}, {"Ready", "integer", "", 0}, ageCol,
				{"Containers", "string", "", 1}, {"Images", "string", "", 1}, {"Selector", "string", "", 1}},
			func(obj runtime.Object, now time.Time) []any {
				r := obj.(*appsv1.ReplicaSet)
				want := int32(0)
				if r.Spec.Replicas != nil {
					want = *r.Spec.Replicas
				}
				c, i := containers(r.Spec.Template.Spec)
				sel, _ := metav1.LabelSelectorAsSelector(r.Spec.Selector)
				return []any{r.Name, int64(want), int64(r.Status.Replicas), int64(r.Status.ReadyReplicas), age(obj, now), c, i, sel.String()}
			}
	case "nodes":
		return []column{nameCol, {"Status", "string", "", 0}, {"Roles", "string", "", 0}, ageCol, {"Version", "string", "", 0},
				{"Internal-IP", "string", "", 1}, {"OS-Image", "string", "", 1}, {"Kernel-Version", "string", "", 1}, {"Container-Runtime", "string", "", 1}},
			func(obj runtime.Object, now time.Time) []any {
				n := obj.(*corev1.Node)
				status := "Unknown"
				for _, c := range n.Status.Conditions {
					if c.Type == corev1.NodeReady {
						status = "NotReady"
						if c.Status == corev1.ConditionTrue {
							status = "Ready"
						}
					}
				}
				if n.Spec.Unschedulable {
					status += ",SchedulingDisabled"
				}
				var roles []string
				for k := range n.Labels {
					if r, ok := strings.CutPrefix(k, "node-role.kubernetes.io/"); ok {
						roles = append(roles, r)
					}
				}
				sort.Strings(roles)
				role := strings.Join(roles, ",")
				if role == "" {
					role = "<none>"
				}
				ip := "<none>"
				for _, a := range n.Status.Addresses {
					if a.Type == corev1.NodeInternalIP {
						ip = a.Address
					}
				}
				ni := n.Status.NodeInfo
				return []any{n.Name, status, role, age(obj, now), ni.KubeletVersion, ip, ni.OSImage, ni.KernelVersion, ni.ContainerRuntimeVersion}
			}
	case "services":
		return []column{nameCol, {"Type", "string", "", 0}, {"Cluster-IP", "string", "", 0}, {"External-IP", "string", "", 0}, {"Port(s)", "string", "", 0}, ageCol, {"Selector", "string", "", 1}},
			func(obj runtime.Object, now time.Time) []any {
				s := obj.(*corev1.Service)
				var ports []string
				for _, p := range s.Spec.Ports {
					if p.NodePort != 0 {
						ports = append(ports, fmt.Sprintf("%d:%d/%s", p.Port, p.NodePort, p.Protocol))
					} else {
						ports = append(ports, fmt.Sprintf("%d/%s", p.Port, p.Protocol))
					}
				}
				port := strings.Join(ports, ",")
				if port == "" {
					port = "<none>"
				}
				ext := "<none>"
				if len(s.Spec.ExternalIPs) > 0 {
					ext = strings.Join(s.Spec.ExternalIPs, ",")
				} else if s.Spec.Type == corev1.ServiceTypeLoadBalancer {
					ext = "<pending>"
					if len(s.Status.LoadBalancer.Ingress) > 0 {
						ext = s.Status.LoadBalancer.Ingress[0].IP
					}
				}
				cip := s.Spec.ClusterIP
				if cip == "" {
					cip = "<none>"
				}
				sel := "<none>"
				if len(s.Spec.Selector) > 0 {
					var kv []string
					for k, v := range s.Spec.Selector {
						kv = append(kv, k+"="+v)
					}
					sort.Strings(kv)
					sel = strings.Join(kv, ",")
				}
				return []any{s.Name, string(s.Spec.Type), cip, ext, port, age(obj, now), sel}
			}
	case "namespaces":
		return []column{nameCol, {"Status", "string", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			n := obj.(*corev1.Namespace)
			return []any{n.Name, string(n.Status.Phase), age(obj, now)}
		}
	case "configmaps":
		return []column{nameCol, {"Data", "integer", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			c := obj.(*corev1.ConfigMap)
			return []any{c.Name, int64(len(c.Data) + len(c.BinaryData)), age(obj, now)}
		}
	case "secrets":
		return []column{nameCol, {"Type", "string", "", 0}, {"Data", "integer", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			c := obj.(*corev1.Secret)
			return []any{c.Name, string(c.Type), int64(len(c.Data)), age(obj, now)}
		}
	case "validatingwebhookconfigurations":
		return []column{nameCol, {"Webhooks", "integer", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			c := obj.(*admissionregistrationv1.ValidatingWebhookConfiguration)
			return []any{c.Name, int64(len(c.Webhooks)), age(obj, now)}
		}
	case "mutatingwebhookconfigurations":
		return []column{nameCol, {"Webhooks", "integer", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			c := obj.(*admissionregistrationv1.MutatingWebhookConfiguration)
			return []any{c.Name, int64(len(c.Webhooks)), age(obj, now)}
		}
	case "certificatesigningrequests":
		return []column{nameCol, ageCol, {"SignerName", "string", "", 0}, {"Requestor", "string", "", 0}, {"RequestedDuration", "string", "", 0}, {"Condition", "string", "", 0}},
			func(obj runtime.Object, now time.Time) []any {
				c := obj.(*certificatesv1.CertificateSigningRequest)
				dur := "<none>"
				if c.Spec.ExpirationSeconds != nil {
					dur = duration.HumanDuration(time.Duration(*c.Spec.ExpirationSeconds) * time.Second)
				}
				var conds []string
				for _, cd := range c.Status.Conditions {
					if cd.Status == corev1.ConditionTrue || cd.Status == "" {
						conds = append(conds, string(cd.Type))
					}
				}
				if len(c.Status.Certificate) > 0 {
					conds = append(conds, "Issued")
				}
				cond := "Pending"
				if len(conds) > 0 {
					cond = strings.Join(conds, ",")
				}
				return []any{c.Name, age(obj, now), c.Spec.SignerName, c.Spec.Username, dur, cond}
			}
	case "validatingadmissionpolicies":
		return []column{nameCol, {"Validations", "integer", "", 0}, {"ParamKind", "string", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			p := obj.(*admissionregistrationv1.ValidatingAdmissionPolicy)
			return []any{p.Name, int64(len(p.Spec.Validations)), paramKind(p.Spec.ParamKind), age(obj, now)}
		}
	case "mutatingadmissionpolicies":
		return []column{nameCol, {"Mutations", "integer", "", 0}, {"ParamKind", "string", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			p := obj.(*admissionregistrationv1.MutatingAdmissionPolicy)
			return []any{p.Name, int64(len(p.Spec.Mutations)), paramKind(p.Spec.ParamKind), age(obj, now)}
		}
	case "validatingadmissionpolicybindings":
		return []column{nameCol, {"PolicyName", "string", "", 0}, {"ParamRef", "string", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			b := obj.(*admissionregistrationv1.ValidatingAdmissionPolicyBinding)
			return []any{b.Name, b.Spec.PolicyName, paramRef(b.Spec.ParamRef), age(obj, now)}
		}
	case "mutatingadmissionpolicybindings":
		return []column{nameCol, {"PolicyName", "string", "", 0}, {"ParamRef", "string", "", 0}, ageCol}, func(obj runtime.Object, now time.Time) []any {
			b := obj.(*admissionregistrationv1.MutatingAdmissionPolicyBinding)
			return []any{b.Name, b.Spec.PolicyName, paramRef(b.Spec.ParamRef), age(obj, now)}
		}

	}
	return []column{nameCol, ageCol}, func(obj runtime.Object, now time.Time) []any {
		return []any{name(obj), age(obj, now)}
	}
}

func containers(s corev1.PodSpec) (string, string) {
	var n, i []string
	for _, c := range s.Containers {
		n = append(n, c.Name)
		i = append(i, c.Image)
	}
	return strings.Join(n, ","), strings.Join(i, ",")
}

// podStatus mirrors the STATUS column logic of kubectl/kube-apiserver printers (simplified).
func podStatus(p *corev1.Pod) string {
	reason := string(p.Status.Phase)
	if p.Status.Reason != "" {
		reason = p.Status.Reason
	}
	for i := len(p.Status.ContainerStatuses) - 1; i >= 0; i-- {
		cs := p.Status.ContainerStatuses[i]
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			reason = cs.State.Waiting.Reason
		} else if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" {
			reason = cs.State.Terminated.Reason
		}
	}
	if p.DeletionTimestamp != nil {
		reason = "Terminating"
	}
	return reason
}

// customPrinter implements CRD additionalPrinterColumns.
func customPrinter(res *resources.Resource) ([]column, rowFunc) {
	cols := []column{nameCol}
	type compiled struct {
		jp  *jsonpath.JSONPath
		typ string
	}
	var cps []compiled
	for _, pc := range res.PrinterColumns {
		cols = append(cols, column{pc.Name, pc.Type, pc.Format, pc.Priority})
		jp := jsonpath.New(pc.Name).AllowMissingKeys(true)
		if err := jp.Parse("{" + pc.JSONPath + "}"); err != nil {
			jp = nil
		}
		cps = append(cps, compiled{jp, pc.Type})
	}
	return cols, func(obj runtime.Object, now time.Time) []any {
		u, _ := obj.(*unstructured.Unstructured)
		row := []any{name(obj)}
		for _, cp := range cps {
			var cell any
			if cp.jp != nil && u != nil {
				if results, err := cp.jp.FindResults(u.Object); err == nil && len(results) > 0 && len(results[0]) > 0 {
					v := results[0][0].Interface()
					switch cp.typ {
					case "date":
						if s, ok := v.(string); ok {
							if t, err := time.Parse(time.RFC3339, s); err == nil {
								v = duration.HumanDuration(now.Sub(t))
							}
						}
					case "string":
						v = fmt.Sprint(v)
					}
					cell = v
				}
			}
			row = append(row, cell)
		}
		return row
	}
}

// paramKind and paramRef print like kubectl's admission policy printers.
func paramKind(k *admissionregistrationv1.ParamKind) string {
	if k == nil {
		return "<unset>"
	}
	return k.APIVersion + "/" + k.Kind
}

func paramRef(r *admissionregistrationv1.ParamRef) string {
	if r == nil {
		return "<unset>"
	}
	if r.Namespace != "" {
		return r.Namespace + "/" + r.Name
	}
	if r.Name != "" {
		return r.Name
	}
	return "*"
}
