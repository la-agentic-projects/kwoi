// Package lifecycle implements declarative lifecycle rules (task 20, SPECIFICATION §13): when
// an object of a kind matches a rule's selector, the simulation engine applies the rule's
// transition (status template, finalizer changes or deletion) after the rule's delay.
//
// The schema is a subset of KWOK's Stage API (kwok.x-k8s.io/v1alpha1), so simple KWOK stages
// can be used unchanged: field paths instead of jq expressions, and a fixed set of template
// functions. See docs/adr/0015-lifecycle-rules.md.
package lifecycle

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"kwoi.dev/kwoi/internal/registry"
)

// APIVersion and Kind of a rule document; KWOK Stage documents are accepted too.
const (
	APIVersion     = "simulation.kwoi.dev/v1alpha1"
	Kind           = "LifecycleRule"
	kwokAPIVersion = "kwok.x-k8s.io/v1alpha1"
	kwokKind       = "Stage"
)

// Rule is one lifecycle rule as stored in a cluster's configuration.
type Rule struct {
	Name string `json:"name"`
	Spec `json:",inline"`
}

// Spec is the rule behavior (field names as in KWOK's StageSpec).
type Spec struct {
	ResourceRef ResourceRef `json:"resourceRef"`
	Selector    *Selector   `json:"selector,omitempty"`
	Delay       *Delay      `json:"delay,omitempty"`
	Next        Next        `json:"next"`
}

// ResourceRef selects the kind; apiGroup is a group or group/version ("v1" or "" for core).
type ResourceRef struct {
	APIGroup string `json:"apiGroup,omitempty"`
	Kind     string `json:"kind"`
}

// Selector matches objects. All given conditions must hold.
type Selector struct {
	MatchLabels      map[string]string `json:"matchLabels,omitempty"`
	MatchAnnotations map[string]string `json:"matchAnnotations,omitempty"`
	MatchExpressions []Expression      `json:"matchExpressions,omitempty"`
}

// Expression matches a field path (".status.phase", ".spec.containers.0.name").
type Expression struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

// Delay before the transition, with a deterministic per-object jitter in [0, jitter).
type Delay struct {
	DurationMilliseconds       *int64 `json:"durationMilliseconds,omitempty"`
	JitterDurationMilliseconds *int64 `json:"jitterDurationMilliseconds,omitempty"`
}

// Next is the transition.
type Next struct {
	// StatusTemplate is a Go template rendering YAML that is merged into .status (JSON merge
	// patch semantics: maps merge, lists and scalars replace, null removes).
	StatusTemplate string            `json:"statusTemplate,omitempty"`
	Finalizers     *FinalizerChanges `json:"finalizers,omitempty"`
	// Delete removes the object (force deletion, after the finalizer changes).
	Delete bool `json:"delete,omitempty"`
}

// FinalizerChanges adds or removes finalizers; Empty removes all.
type FinalizerChanges struct {
	Add    []FinalizerItem `json:"add,omitempty"`
	Remove []FinalizerItem `json:"remove,omitempty"`
	Empty  bool            `json:"empty,omitempty"`
}

// FinalizerItem is one finalizer.
type FinalizerItem struct {
	Value string `json:"value"`
}

// document is a LifecycleRule or KWOK Stage document.
type document struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   metav1.ObjectMeta `json:"metadata"`
	Spec       Spec              `json:"spec"`
}

// Parse reads LifecycleRule (or KWOK Stage) documents from multi-document YAML. Unknown fields,
// including KWOK features KWOI does not support, are rejected.
func Parse(b []byte) ([]Rule, error) {
	var rules []Rule
	r := utilyaml.NewYAMLReader(bufioReader(b))
	for {
		doc, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(stripComments(doc))) == 0 {
			continue
		}
		var d document
		if err := yaml.UnmarshalStrict(doc, &d); err != nil {
			return nil, fmt.Errorf("lifecycle rule: %w", err)
		}
		switch {
		case d.APIVersion == APIVersion && d.Kind == Kind, d.APIVersion == kwokAPIVersion && d.Kind == kwokKind:
		default:
			return nil, fmt.Errorf("lifecycle rule %q: apiVersion/kind must be %s %s (or %s %s)", d.Metadata.Name, APIVersion, Kind, kwokAPIVersion, kwokKind)
		}
		rules = append(rules, Rule{Name: d.Metadata.Name, Spec: d.Spec})
	}
	if _, err := Compile(rules); err != nil {
		return nil, err
	}
	return rules, nil
}

// Set is a compiled, immutable rule list. A nil *Set has no rules.
type Set struct {
	byKind map[schema.GroupKind][]*Compiled
	pods   bool
}

// Compiled is a validated rule.
type Compiled struct {
	Name       string
	gk         schema.GroupKind
	labels     map[string]string
	annots     map[string]string
	exprs      []expr
	delay      time.Duration
	jitter     time.Duration
	tmpl       *template.Template
	addFin     []string
	removeFin  []string
	emptyFin   bool
	Delete     bool
	hasChanges bool
}

type expr struct {
	path   []string
	op     string
	values []string
}

var identRE = regexp.MustCompile(`^[A-Za-z0-9_\-]+`)

// parsePath parses a field path: .name segments and ["quoted key"] segments (for keys with
// dots, such as label keys): .metadata.labels["app.kubernetes.io/name"], .spec.containers.0.
func parsePath(p string) ([]string, error) {
	var out []string
	for rest := p; rest != ""; {
		switch {
		case strings.HasPrefix(rest, "[\""):
			end := strings.Index(rest[2:], "\"]")
			if end < 0 {
				return nil, fmt.Errorf("unterminated [\"...\"] in %q", p)
			}
			out = append(out, rest[2:2+end])
			rest = rest[2+end+2:]
		case strings.HasPrefix(rest, "."):
			id := identRE.FindString(rest[1:])
			if id == "" {
				return nil, fmt.Errorf("bad segment in %q", p)
			}
			out = append(out, id)
			rest = rest[1+len(id):]
		default:
			return nil, fmt.Errorf("bad segment in %q", p)
		}
	}
	if len(out) == 0 || !strings.HasPrefix(p, ".") {
		return nil, fmt.Errorf("%q must start with a dot", p)
	}
	return out, nil
}

// Compile validates rules and returns the set (nil for no rules).
func Compile(rules []Rule) (*Set, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	s := &Set{byKind: map[schema.GroupKind][]*Compiled{}}
	seen := map[string]bool{}
	for i, r := range rules {
		c, err := compile(r)
		if err != nil {
			return nil, fmt.Errorf("lifecycle rule %d (%q): %w", i, r.Name, err)
		}
		if seen[r.Name] {
			return nil, fmt.Errorf("lifecycle rule %q: duplicate name", r.Name)
		}
		seen[r.Name] = true
		s.byKind[c.gk] = append(s.byKind[c.gk], c)
		if c.gk == (schema.GroupKind{Kind: "Pod"}) {
			s.pods = true
		}
	}
	return s, nil
}

func compile(r Rule) (*Compiled, error) {
	if r.Name == "" {
		return nil, errors.New("name is required")
	}
	if r.ResourceRef.Kind == "" {
		return nil, errors.New("resourceRef.kind is required")
	}
	group, _, _ := strings.Cut(r.ResourceRef.APIGroup, "/")
	if !strings.Contains(r.ResourceRef.APIGroup, "/") && !strings.Contains(group, ".") && group == "v1" {
		group = "" // "v1": the core group
	}
	c := &Compiled{Name: r.Name, gk: schema.GroupKind{Group: group, Kind: r.ResourceRef.Kind}, Delete: r.Next.Delete}
	if sel := r.Selector; sel != nil {
		c.labels, c.annots = sel.MatchLabels, sel.MatchAnnotations
		for _, e := range sel.MatchExpressions {
			path, err := parsePath(e.Key)
			if err != nil {
				return nil, fmt.Errorf("selector key: %w (only field paths like .status.phase or .metadata.labels[\"a.b/c\"] are supported)", err)
			}
			switch e.Operator {
			case "In", "NotIn":
				if len(e.Values) == 0 {
					return nil, fmt.Errorf("selector key %q: operator %s needs values", e.Key, e.Operator)
				}
			case "Exists", "DoesNotExist":
				if len(e.Values) != 0 {
					return nil, fmt.Errorf("selector key %q: operator %s takes no values", e.Key, e.Operator)
				}
			default:
				return nil, fmt.Errorf("selector key %q: operator %q (want In, NotIn, Exists, DoesNotExist)", e.Key, e.Operator)
			}
			c.exprs = append(c.exprs, expr{path: path, op: e.Operator, values: e.Values})
		}
	}
	if d := r.Delay; d != nil {
		if d.DurationMilliseconds != nil {
			if *d.DurationMilliseconds < 0 {
				return nil, errors.New("delay.durationMilliseconds must be >= 0")
			}
			c.delay = time.Duration(*d.DurationMilliseconds) * time.Millisecond
		}
		if d.JitterDurationMilliseconds != nil {
			if *d.JitterDurationMilliseconds < 0 {
				return nil, errors.New("delay.jitterDurationMilliseconds must be >= 0")
			}
			c.jitter = time.Duration(*d.JitterDurationMilliseconds) * time.Millisecond
		}
	}
	if t := r.Next.StatusTemplate; t != "" {
		tmpl, err := template.New(r.Name).Option("missingkey=zero").Funcs(placeholderFuncs).Parse(t)
		if err != nil {
			return nil, fmt.Errorf("next.statusTemplate: %w", err)
		}
		c.tmpl = tmpl
	}
	if f := r.Next.Finalizers; f != nil {
		for _, it := range f.Add {
			c.addFin = append(c.addFin, it.Value)
		}
		for _, it := range f.Remove {
			c.removeFin = append(c.removeFin, it.Value)
		}
		c.emptyFin = f.Empty
	}
	c.hasChanges = c.tmpl != nil || len(c.addFin) > 0 || len(c.removeFin) > 0 || c.emptyFin
	if !c.hasChanges && !c.Delete {
		return nil, errors.New("next must set statusTemplate, finalizers or delete")
	}
	return c, nil
}

// For returns the rules of a kind in evaluation order.
func (s *Set) For(gk schema.GroupKind) []*Compiled {
	if s == nil {
		return nil
	}
	return s.byKind[gk]
}

// Kinds returns the kinds that have rules.
func (s *Set) Kinds() []schema.GroupKind {
	if s == nil {
		return nil
	}
	out := make([]schema.GroupKind, 0, len(s.byKind))
	for gk := range s.byKind {
		out = append(out, gk)
	}
	return out
}

// HasPodRules reports whether rules for core Pods exist: they replace the built-in kubelet
// simulation (scheduling stays built in).
func (s *Set) HasPodRules() bool { return s != nil && s.pods }

// Len returns the number of rules.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	n := 0
	for _, l := range s.byKind {
		n += len(l)
	}
	return n
}

// First returns the index and rule of the first rule matching obj, or -1.
func First(rules []*Compiled, obj map[string]any) (int, *Compiled) {
	for i, r := range rules {
		if r.Matches(obj) {
			return i, r
		}
	}
	return -1, nil
}

// Matches evaluates the selector against an object (as decoded JSON).
func (c *Compiled) Matches(obj map[string]any) bool {
	md, _ := obj["metadata"].(map[string]any)
	if !mapMatches(md["labels"], c.labels) || !mapMatches(md["annotations"], c.annots) {
		return false
	}
	for _, e := range c.exprs {
		v, ok := lookup(obj, e.path)
		switch e.op {
		case "Exists":
			if !ok {
				return false
			}
		case "DoesNotExist":
			if ok {
				return false
			}
		case "In":
			if !ok || !slices.Contains(e.values, scalar(v)) {
				return false
			}
		case "NotIn":
			if ok && slices.Contains(e.values, scalar(v)) {
				return false
			}
		}
	}
	return true
}

func mapMatches(v any, want map[string]string) bool {
	if len(want) == 0 {
		return true
	}
	m, _ := v.(map[string]any)
	for k, w := range want {
		if s, ok := m[k].(string); !ok || s != w {
			return false
		}
	}
	return true
}

// lookup follows a field path; numeric segments index lists. Null values do not exist.
func lookup(obj any, path []string) (any, bool) {
	cur := obj
	for _, p := range path {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[p]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, cur != nil
}

// scalar renders a value for In/NotIn comparison: strings as is, others as JSON.
func scalar(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// Delay returns the rule's delay for one object: the base delay plus a jitter derived from
// the seed and the object identity (same seed, same delays).
func (c *Compiled) Delay(seed int64, parts ...string) time.Duration {
	if c.jitter <= 0 {
		return c.delay
	}
	h := registry.Hash64(seed, append(parts, c.Name)...)
	return c.delay + time.Duration(h%uint64(c.jitter))
}

// Funcs are the template functions an engine provides per object.
type Funcs struct {
	// PodIP allocates a pod address; NodeIP returns a node's InternalIP.
	PodIP  func() string
	NodeIP func(node string) string
}

// placeholderFuncs declares the template functions at parse time.
var placeholderFuncs = template.FuncMap{
	"Now": func() string { return "" }, "Quote": quote, "JSON": quote, "YAML": toYAML,
	"NodeIPWith": func(string) string { return "" }, "PodIPWith": func(...any) string { return "" },
	"ImageID": ImageID, "ContainerID": ContainerID,
}

// Apply applies the transition's status template and finalizer changes to obj (decoded JSON)
// in place. It reports whether anything changed is not tracked: callers rely on no-op writes
// being dropped by the registry.
func (c *Compiled) Apply(obj map[string]any, f Funcs, now time.Time) error {
	if c.tmpl != nil {
		t, err := c.tmpl.Clone()
		if err != nil {
			return err
		}
		ts := now.UTC().Truncate(time.Second).Format(time.RFC3339)
		t.Funcs(template.FuncMap{
			"Now":        func() string { return ts },
			"NodeIPWith": func(node string) string { return call1(f.NodeIP, node) },
			"PodIPWith": func(args ...any) string {
				// KWOK's signature: nodeName, hostNetwork, uid, name, namespace.
				if len(args) > 1 {
					if hn, _ := args[1].(bool); hn && len(args) > 0 {
						n, _ := args[0].(string)
						return call1(f.NodeIP, n)
					}
				}
				if f.PodIP == nil {
					return ""
				}
				return f.PodIP()
			},
		})
		var buf bytes.Buffer
		if err := t.Execute(&buf, obj); err != nil {
			return fmt.Errorf("lifecycle rule %q: %w", c.Name, err)
		}
		var patch map[string]any
		if err := yaml.Unmarshal(buf.Bytes(), &patch); err != nil {
			return fmt.Errorf("lifecycle rule %q: status template output is not a YAML map: %w", c.Name, err)
		}
		if len(patch) > 0 {
			st, _ := obj["status"].(map[string]any)
			obj["status"] = mergePatch(st, patch)
		}
	}
	if c.emptyFin || len(c.addFin) > 0 || len(c.removeFin) > 0 {
		md, _ := obj["metadata"].(map[string]any)
		if md == nil {
			md = map[string]any{}
			obj["metadata"] = md
		}
		var fins []any
		if !c.emptyFin {
			fins, _ = md["finalizers"].([]any)
		}
		out := make([]any, 0, len(fins)+len(c.addFin))
		for _, v := range fins {
			if s, _ := v.(string); !slices.Contains(c.removeFin, s) {
				out = append(out, v)
			}
		}
		for _, a := range c.addFin {
			if !slices.Contains(out, any(a)) {
				out = append(out, a)
			}
		}
		if len(out) == 0 {
			delete(md, "finalizers")
		} else {
			md["finalizers"] = out
		}
	}
	return nil
}

// HasChanges reports whether the rule writes the object (status or finalizers).
func (c *Compiled) HasChanges() bool { return c.hasChanges }

func call1(f func(string) string, s string) string {
	if f == nil {
		return ""
	}
	return f(s)
}

// mergePatch applies a JSON merge patch (RFC 7386) to dst.
func mergePatch(dst, patch map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for k, v := range patch {
		if v == nil {
			delete(dst, k)
			continue
		}
		if pm, ok := v.(map[string]any); ok {
			dm, _ := dst[k].(map[string]any)
			dst[k] = mergePatch(dm, pm)
			continue
		}
		dst[k] = v
	}
	return dst
}

func quote(v any) string {
	b, _ := json.Marshal(scalarOrValue(v))
	return string(b)
}

func scalarOrValue(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func toYAML(v any) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(string(b), "\n")
}

// ImageID is the simulated image ID of an image (as the built-in pod simulation reports).
func ImageID(image string) string {
	return "kwoi://sha256:" + fmt.Sprintf("%016x", registry.Hash64(0, image))
}

// ContainerID is the simulated container ID of a container start.
func ContainerID(uid, name string, restarts any) string {
	return "kwoi://" + fmt.Sprintf("%016x", registry.Hash64(0, uid, name, fmt.Sprint(restarts)))
}

func bufioReader(b []byte) *bufio.Reader { return bufio.NewReader(bytes.NewReader(b)) }

// stripComments drops YAML comment lines (a document of only comments is empty).
func stripComments(doc []byte) []byte {
	var out []byte
	for _, l := range bytes.Split(doc, []byte("\n")) {
		if t := bytes.TrimSpace(l); len(t) > 0 && t[0] != '#' {
			out = append(out, l...)
			out = append(out, '\n')
		}
	}
	return out
}
