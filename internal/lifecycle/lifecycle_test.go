package lifecycle

import (
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestParseExamples(t *testing.T) {
	for file, n := range map[string]int{"../../examples/lifecycle-rules.yaml": 4, "../../examples/lifecycle-rules-prometheus-operator.yaml": 2} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		rules, err := Parse(b)
		if err != nil || len(rules) != n {
			t.Fatalf("%s: %v, %d rules", file, err, len(rules))
		}
	}
}

func TestParseKWOKStage(t *testing.T) {
	// A KWOK stage using only supported features parses unchanged.
	stage := `
apiVersion: kwok.x-k8s.io/v1alpha1
kind: Stage
metadata:
  name: pod-delete
spec:
  resourceRef:
    apiGroup: v1
    kind: Pod
  selector:
    matchExpressions:
    - key: '.metadata.deletionTimestamp'
      operator: 'Exists'
  delay:
    durationMilliseconds: 1000
    jitterDurationMilliseconds: 5000
  next:
    finalizers:
      empty: true
    delete: true
`
	rules, err := Parse([]byte(stage))
	if err != nil || len(rules) != 1 || rules[0].Name != "pod-delete" {
		t.Fatalf("%v %+v", err, rules)
	}
	// Unsupported KWOK features are rejected, not ignored.
	if _, err := Parse([]byte(strings.Replace(stage, "    delete: true", "    delete: true\n    event: {type: Normal}", 1))); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Parse([]byte(strings.Replace(stage, "'.metadata.deletionTimestamp'", "'.status.conditions.[] | select(.type == \"Ready\")'", 1))); err == nil {
		t.Fatal("jq expression accepted")
	}
}

func TestCompileErrors(t *testing.T) {
	ok := Rule{Name: "r", Spec: Spec{ResourceRef: ResourceRef{Kind: "Pod"}, Next: Next{Delete: true}}}
	for name, mutate := range map[string]func(*Rule){
		"no name":      func(r *Rule) { r.Name = "" },
		"no kind":      func(r *Rule) { r.ResourceRef.Kind = "" },
		"no next":      func(r *Rule) { r.Next = Next{} },
		"bad operator": func(r *Rule) { r.Selector = &Selector{MatchExpressions: []Expression{{Key: ".a", Operator: "Gt"}}} },
		"in no values": func(r *Rule) { r.Selector = &Selector{MatchExpressions: []Expression{{Key: ".a", Operator: "In"}}} },
		"bad template": func(r *Rule) { r.Next.StatusTemplate = "{{ .a" },
		"bad path": func(r *Rule) {
			r.Selector = &Selector{MatchExpressions: []Expression{{Key: "status.phase", Operator: "Exists"}}}
		},
	} {
		r := ok
		mutate(&r)
		if _, err := Compile([]Rule{r}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Compile([]Rule{ok, ok}); err == nil {
		t.Error("duplicate names accepted")
	}
	s, err := Compile([]Rule{ok})
	if err != nil || !s.HasPodRules() || len(s.For(schema.GroupKind{Kind: "Pod"})) != 1 || s.Len() != 1 {
		t.Fatalf("%v %+v", err, s)
	}
	var none *Set
	if none.HasPodRules() || none.For(schema.GroupKind{Kind: "Pod"}) != nil || none.Len() != 0 {
		t.Fatal("nil set")
	}
}

func TestGroupFromAPIGroup(t *testing.T) {
	for apiGroup, want := range map[string]string{"": "", "v1": "", "apps/v1": "apps", "monitoring.coreos.com/v1": "monitoring.coreos.com", "example.com": "example.com"} {
		s, err := Compile([]Rule{{Name: "r", Spec: Spec{ResourceRef: ResourceRef{APIGroup: apiGroup, Kind: "K"}, Next: Next{Delete: true}}}})
		if err != nil || len(s.For(schema.GroupKind{Group: want, Kind: "K"})) != 1 {
			t.Errorf("apiGroup %q: want group %q (%v)", apiGroup, want, err)
		}
	}
}

func TestMatches(t *testing.T) {
	obj := map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"app": "a", "batch.kubernetes.io/job-name": "j"}, "annotations": map[string]any{"x": "y"}},
		"spec":     map[string]any{"replicas": float64(3), "containers": []any{map[string]any{"name": "c"}}, "paused": false},
		"status":   map[string]any{"phase": "Pending", "gone": nil},
	}
	cases := []struct {
		sel  Selector
		want bool
	}{
		{Selector{}, true},
		{Selector{MatchLabels: map[string]string{"app": "a"}}, true},
		{Selector{MatchLabels: map[string]string{"app": "b"}}, false},
		{Selector{MatchAnnotations: map[string]string{"x": "y"}}, true},
		{Selector{MatchAnnotations: map[string]string{"x": "z"}}, false},
		{Selector{MatchExpressions: []Expression{{Key: ".status.phase", Operator: "In", Values: []string{"Pending", "Running"}}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: ".status.phase", Operator: "NotIn", Values: []string{"Pending"}}}}, false},
		{Selector{MatchExpressions: []Expression{{Key: ".status.missing", Operator: "NotIn", Values: []string{"x"}}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: ".status.gone", Operator: "DoesNotExist"}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: ".spec.replicas", Operator: "In", Values: []string{"3"}}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: ".spec.paused", Operator: "In", Values: []string{"false"}}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: ".spec.containers.0.name", Operator: "In", Values: []string{"c"}}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: ".spec.containers.1.name", Operator: "Exists"}}}, false},
		{Selector{MatchExpressions: []Expression{{Key: `.metadata.labels["batch.kubernetes.io/job-name"]`, Operator: "Exists"}}}, true},
		{Selector{MatchExpressions: []Expression{{Key: `.metadata.labels["batch.kubernetes.io/job-name"]`, Operator: "In", Values: []string{"k"}}}}, false},
	}
	for i, c := range cases {
		sel := c.sel
		s, err := Compile([]Rule{{Name: "r", Spec: Spec{ResourceRef: ResourceRef{Kind: "Pod"}, Selector: &sel, Next: Next{Delete: true}}}})
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if got := s.For(schema.GroupKind{Kind: "Pod"})[0].Matches(obj); got != c.want {
			t.Errorf("case %d (%+v): got %v", i, c.sel, got)
		}
	}
}

func TestDelayDeterministic(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	s, _ := Compile([]Rule{{Name: "r", Spec: Spec{ResourceRef: ResourceRef{Kind: "Pod"}, Delay: &Delay{DurationMilliseconds: ms(100), JitterDurationMilliseconds: ms(1000)}, Next: Next{Delete: true}}}})
	r := s.For(schema.GroupKind{Kind: "Pod"})[0]
	a, b := r.Delay(1, "c", "ns", "p", "uid"), r.Delay(1, "c", "ns", "p", "uid")
	if a != b || a < 100*time.Millisecond || a >= 1100*time.Millisecond {
		t.Fatalf("delays %v %v", a, b)
	}
	distinct := map[time.Duration]bool{}
	for _, seed := range []int64{1, 2, 3, 4, 5} {
		distinct[r.Delay(seed, "c", "ns", "p", "uid")] = true
	}
	if len(distinct) < 2 {
		t.Fatal("seed does not change the jitter")
	}
}

func TestApply(t *testing.T) {
	s, err := Compile([]Rule{{Name: "r", Spec: Spec{ResourceRef: ResourceRef{Kind: "Thing"}, Next: Next{
		StatusTemplate: `phase: Ready
since: {{ Now }}
ip: {{ PodIPWith .spec.node false "" "" "" }}
nodeIP: {{ NodeIPWith .spec.node }}
hostNet: {{ PodIPWith .spec.node true "" "" "" }}
nested: {keep: null, set: {{ Quote .metadata.name }}}
items: [{{ JSON .spec.list }}]`,
		Finalizers: &FinalizerChanges{Add: []FinalizerItem{{Value: "b"}}, Remove: []FinalizerItem{{Value: "a"}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	obj := map[string]any{
		"metadata": map[string]any{"name": "t", "finalizers": []any{"a", "c"}},
		"spec":     map[string]any{"node": "n1", "list": map[string]any{"k": "v"}},
		"status":   map[string]any{"old": "x", "nested": map[string]any{"keep": "gone", "other": "o"}},
	}
	f := Funcs{PodIP: func() string { return "10.244.0.9" }, NodeIP: func(n string) string { return "172.18.0." + n[1:] }}
	now := time.Date(2026, 12, 23, 10, 0, 0, 500, time.UTC)
	if err := s.For(schema.GroupKind{Kind: "Thing"})[0].Apply(obj, f, now); err != nil {
		t.Fatal(err)
	}
	st := obj["status"].(map[string]any)
	nested := st["nested"].(map[string]any)
	if st["phase"] != "Ready" || st["since"] != "2026-12-23T10:00:00Z" || st["ip"] != "10.244.0.9" || st["nodeIP"] != "172.18.0.1" ||
		st["hostNet"] != "172.18.0.1" || st["old"] != "x" || nested["set"] != "t" || nested["other"] != "o" || nested["keep"] != nil {
		t.Fatalf("status %+v", st)
	}
	if items := st["items"].([]any); len(items) != 1 || items[0].(map[string]any)["k"] != "v" {
		t.Fatalf("items %+v", st["items"])
	}
	if fins := obj["metadata"].(map[string]any)["finalizers"].([]any); len(fins) != 2 || fins[0] != "c" || fins[1] != "b" {
		t.Fatalf("finalizers %v", fins)
	}
	empty, _ := Compile([]Rule{{Name: "e", Spec: Spec{ResourceRef: ResourceRef{Kind: "Thing"}, Next: Next{Finalizers: &FinalizerChanges{Empty: true}}}}})
	_ = empty.For(schema.GroupKind{Kind: "Thing"})[0].Apply(obj, f, now)
	if _, ok := obj["metadata"].(map[string]any)["finalizers"]; ok {
		t.Fatal("finalizers not emptied")
	}
}
