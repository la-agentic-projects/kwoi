package simulation

import (
	"encoding/json"
	"reflect"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kwoi.dev/kwoi/internal/lifecycle"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Declarative lifecycle rules (task 20, docs/adr/0015-lifecycle-rules.md). Object events of a
// kind with rules enqueue a ctrlRule key; the worker finds the first matching rule, waits its
// delay (tracked like the pod steps, no polling) and applies the transition.

// syncRules evaluates the rules for one object, or (empty name) re-evaluates all objects of
// the kinds with rules after the cluster's rules changed.
func (e *Engine) syncRules(k key) error {
	rs := k.c.Rules()
	view := k.c.Resources()
	if k.name == "" && k.ns == "" && k.res == 0 {
		for _, gk := range rs.Kinds() {
			res, ok := view.ByGroupKind(gk)
			if !ok {
				continue
			}
			l, err := k.c.Store.List(res.ID, memory.ListOptions{})
			if err != nil {
				return err
			}
			for _, o := range l.Items {
				e.add(key{c: k.c, kind: ctrlRule, res: res.ID, ns: o.Namespace, name: o.Name})
			}
		}
		return nil
	}
	res := view.Get(k.res)
	if res == nil {
		e.steps.forget(k)
		return nil
	}
	rules := rs.For(res.GVK.GroupKind())
	o, err := k.c.Store.Get(res.ID, k.ns, k.name)
	if len(rules) == 0 || err != nil {
		e.steps.forget(k)
		return nil
	}
	if res.ID == e.nodes.ID && k.c.ExternalNode(k.name) {
		e.steps.forget(k) // KWOK-managed node (task 29)
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(registry.FullJSON(res, o), &obj); err != nil {
		return err
	}
	if res.ID == e.pods.ID {
		spec, _ := obj["spec"].(map[string]any)
		if n, _ := spec["nodeName"].(string); k.c.ExternalNode(n) {
			e.steps.forget(k)
			return nil
		}
	}
	i, rule := lifecycle.First(rules, obj)
	if rule == nil {
		e.steps.forget(k)
		return nil
	}
	uid := o.UID
	delay := rule.Delay(e.cfg.Seed, k.c.Name, k.ns, k.name, string(uid))
	if wait := e.steps.due(k, uid, i, delay, time.Now()); wait > 0 {
		e.addAfter(k, wait)
		return nil
	}
	e.steps.forget(k)
	if rule.HasChanges() {
		funcs := lifecycle.Funcs{PodIP: func() string { return e.podIP(k, nil) }, NodeIP: func(n string) string { return e.nodeIP(k, n) }}
		now := time.Now()
		_, err := e.reg.GuaranteedUpdate(k.c.Store, res, k.ns, k.name, registry.WriteOptions{FieldManager: "kwoi-lifecycle", AllFields: true}, func(cur runtime.Object) (runtime.Object, error) {
			m, err := toMap(cur)
			if err != nil {
				return nil, err
			}
			if md, _ := m["metadata"].(map[string]any); md["uid"] != string(uid) || !rule.Matches(m) {
				return cur, nil // changed meanwhile; its event re-enqueues the object
			}
			if err := rule.Apply(m, funcs, now); err != nil {
				return nil, err
			}
			return fromMap(cur, m)
		})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
	}
	if rule.Delete {
		zero := int64(0)
		_, _, err := e.reg.Delete(k.c.Store, res, k.ns, k.name, registry.DeleteOptions{GracePeriod: &zero, Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return err
		}
	}
	return nil
}

func toMap(obj runtime.Object) (map[string]any, error) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return u.Object, nil
	}
	return runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
}

func fromMap(like runtime.Object, m map[string]any) (runtime.Object, error) {
	if _, ok := like.(*unstructured.Unstructured); ok {
		return &unstructured.Unstructured{Object: m}, nil
	}
	out := reflect.New(reflect.TypeOf(like).Elem()).Interface().(runtime.Object)
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, out); err != nil {
		return nil, apierrors.NewBadRequest("lifecycle rule produced an invalid object: " + err.Error())
	}
	return out, nil
}
