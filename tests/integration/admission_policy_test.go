package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

// TestAdmissionPolicies: ValidatingAdmissionPolicy/MutatingAdmissionPolicy and their bindings are
// served (stored only, like real defaults and generation) and discovered, so cluster UIs such as
// Freelens show their pages; KWOI does not evaluate CEL policies.
func TestAdmissionPolicies(t *testing.T) {
	ctx := context.Background()
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)
	vap := cs.AdmissionregistrationV1().ValidatingAdmissionPolicies()

	w, err := vap.Watch(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()

	p, err := vap.Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "max-replicas"},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			MatchConstraints: &admissionregistrationv1.MatchResources{ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
				RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
					Rule:       admissionregistrationv1.Rule{APIGroups: []string{"apps"}, APIVersions: []string{"v1"}, Resources: []string{"deployments"}},
				},
			}}},
			Validations: []admissionregistrationv1.Validation{{Expression: "object.spec.replicas <= 5"}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mc := p.Spec.MatchConstraints
	if p.Generation != 1 || p.Spec.FailurePolicy == nil || *p.Spec.FailurePolicy != admissionregistrationv1.Fail ||
		mc.MatchPolicy == nil || *mc.MatchPolicy != admissionregistrationv1.Equivalent || mc.NamespaceSelector == nil ||
		mc.ObjectSelector == nil || mc.ResourceRules[0].Scope == nil || *mc.ResourceRules[0].Scope != admissionregistrationv1.AllScopes {
		t.Fatalf("defaults: %+v", p)
	}
	select {
	case ev := <-w.ResultChan():
		if ev.Type != watch.Added {
			t.Fatalf("watch event %s", ev.Type)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no watch event")
	}

	ignore := admissionregistrationv1.Ignore
	p.Spec.FailurePolicy = &ignore
	if p, err = vap.Update(ctx, p, metav1.UpdateOptions{}); err != nil || p.Generation != 2 {
		t.Fatalf("update: %v %+v", err, p)
	}

	b, err := cs.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "max-replicas"},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName: "max-replicas", ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
		},
	}, metav1.CreateOptions{})
	if err != nil || b.Generation != 1 {
		t.Fatalf("binding: %v %+v", err, b)
	}
	if _, err := cs.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "no-policy"},
	}, metav1.CreateOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("binding without policyName: %v", err)
	}
	if _, err := cs.AdmissionregistrationV1().MutatingAdmissionPolicies().Create(ctx, &admissionregistrationv1.MutatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "no-reinvocation"},
	}, metav1.CreateOptions{}); !apierrors.IsInvalid(err) {
		t.Fatalf("mutating policy without reinvocationPolicy: %v", err)
	}

	out, err := kubectl(t, c, "get", "validatingadmissionpolicies,validatingadmissionpolicybindings")
	if err != nil || !strings.Contains(out, "VALIDATIONS") || !strings.Contains(out, "POLICYNAME") || !strings.Contains(out, "max-replicas") {
		t.Fatalf("kubectl get: %v\n%s", err, out)
	}

	_, lists, err := cs.Discovery().ServerGroupsAndResources()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, l := range lists {
		if l.GroupVersion == "admissionregistration.k8s.io/v1" {
			for _, r := range l.APIResources {
				found[r.Name] = true
			}
		}
	}
	for _, r := range []string{"validatingadmissionpolicies", "validatingadmissionpolicies/status", "validatingadmissionpolicybindings", "mutatingadmissionpolicies", "mutatingadmissionpolicybindings"} {
		if !found[r] {
			t.Errorf("discovery lacks %s: %v", r, found)
		}
	}
}
