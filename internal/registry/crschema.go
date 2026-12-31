package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	structurallisttype "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	schemaobjectmeta "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/objectmeta"
	structuralpruning "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	apiservervalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/cel/common"

	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Custom resources are pruned, defaulted and validated against their CRD version's
// openAPIV3Schema like kube-apiserver does (apiextensions-apiserver libraries). Compiled
// schemas are shared by every cluster and CRD with the same schema: 10,000 clusters with the
// same CRDs compile each schema once. x-kubernetes-validations (CEL) rules are not evaluated.

// crSchema is the compiled openAPIV3Schema of one CRD version.
type crSchema struct {
	structural *structuralschema.Structural // defaults pruned, as kube-apiserver serves it
	validator  apiservervalidation.SchemaValidator
	status     apiservervalidation.SchemaValidator // nil without a status property
}

type crSchemaEntry struct {
	ready chan struct{}
	s     *crSchema
	err   error
}

// maxCachedSchemas bounds the compiled schema cache (distinct schemas, not clusters).
const maxCachedSchemas = 2048

var crSchemas = struct {
	sync.Mutex
	m map[string]*crSchemaEntry
}{m: map[string]*crSchemaEntry{}}

// SchemaHash identifies an openAPIV3Schema (resources.Resource.SchemaHash).
func SchemaHash(sch map[string]any) string {
	b, err := json.Marshal(sch) // map keys are sorted: deterministic
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// cachedSchema returns the compiled schema for hash, compiling it from sch (when not nil)
// on a miss. Concurrent callers wait for one compilation.
func cachedSchema(hash string, sch map[string]any) (*crSchema, error, bool) {
	crSchemas.Lock()
	e, ok := crSchemas.m[hash]
	if !ok {
		if sch == nil {
			crSchemas.Unlock()
			return nil, nil, false
		}
		if len(crSchemas.m) >= maxCachedSchemas {
			crSchemas.m = map[string]*crSchemaEntry{}
		}
		e = &crSchemaEntry{ready: make(chan struct{})}
		crSchemas.m[hash] = e
		crSchemas.Unlock()
		e.s, e.err = compileSchema(sch)
		close(e.ready)
		return e.s, e.err, true
	}
	crSchemas.Unlock()
	<-e.ready
	return e.s, e.err, true
}

func compileSchema(sch map[string]any) (*crSchema, error) {
	b, err := json.Marshal(sch)
	if err != nil {
		return nil, err
	}
	v1 := &apiextensionsv1.JSONSchemaProps{}
	if err := json.Unmarshal(b, v1); err != nil {
		return nil, err
	}
	internal := &apiextensions.JSONSchemaProps{}
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v1, internal, nil); err != nil {
		return nil, err
	}
	s, err := structuralschema.NewStructural(internal)
	if err != nil {
		return nil, err
	}
	s = s.DeepCopy()
	if err := structuraldefaulting.PruneDefaults(s); err != nil {
		return nil, err
	}
	out := &crSchema{structural: s}
	if out.validator, _, err = apiservervalidation.NewSchemaValidator(internal); err != nil {
		return nil, err
	}
	if st, ok := internal.Properties["status"]; ok {
		if out.status, _, err = apiservervalidation.NewSchemaValidator(&st); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// customSchema returns the compiled schema of a custom resource version, or nil when it has
// none (or the CRD is gone).
func (r *Registry) customSchema(cs *memory.ClusterStore, res *resources.Resource) *crSchema {
	if !res.Custom || res.SchemaHash == "" {
		return nil
	}
	if s, _, ok := cachedSchema(res.SchemaHash, nil); ok {
		return s
	}
	// Miss: read the schema from the cluster's CRD. It may have changed since the resource
	// view was built; the schema is cached under its own hash.
	crdRes, ok := r.Catalog.ByGVR(crdGVR)
	if !ok {
		return nil
	}
	o, err := cs.Get(crdRes.ID, "", res.GVR.Resource+"."+res.GVR.Group)
	if err != nil {
		return nil
	}
	obj, err := DecodeStored(crdRes, o)
	if err != nil {
		return nil
	}
	versions, _, _ := unstructured.NestedSlice(obj.(*unstructured.Unstructured).Object, "spec", "versions")
	for _, v := range versions {
		vm, _ := v.(map[string]any)
		if vm["name"] != res.GVR.Version {
			continue
		}
		sch, ok, _ := unstructured.NestedMap(vm, "schema", "openAPIV3Schema")
		if !ok {
			return nil
		}
		s, _, _ := cachedSchema(SchemaHash(sch), sch)
		return s
	}
	return nil
}

// objectMetaFields are the JSON names of metav1.ObjectMeta; other metadata fields are
// dropped like kube-apiserver's decoder does.
var objectMetaFields = func() map[string]bool {
	m := map[string]bool{}
	t := reflect.TypeOf(metav1.ObjectMeta{})
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			m[name] = true
		}
	}
	return m
}()

// PruneUnknown removes the fields of a custom resource that its schema does not declare,
// drops nulls without defaults and applies schema defaults, as kube-apiserver's decoder does.
// It returns the pruned field paths (for fieldValidation Warn/Strict), metadata first.
func (r *Registry) PruneUnknown(cs *memory.ClusterStore, res *resources.Resource, u *unstructured.Unstructured) []string {
	s := r.customSchema(cs, res)
	if s == nil {
		return nil
	}
	return pruneAndDefault(s, u.Object, true)
}

func pruneAndDefault(s *crSchema, obj map[string]any, track bool) []string {
	var unknown []string
	if md, ok := obj["metadata"].(map[string]any); ok {
		var keys []string
		for k := range md {
			if !objectMetaFields[k] {
				keys = append(keys, k)
				delete(md, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			unknown = append(unknown, "metadata."+k)
		}
	}
	unknown = append(unknown, structuralpruning.PruneWithOptions(obj, s.structural, true,
		structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: track})...)
	structuraldefaulting.PruneNonNullableNullsWithoutDefaults(obj, s.structural)
	_, paths := schemaobjectmeta.CoerceWithOptions(nil, obj, s.structural, false, schemaobjectmeta.CoerceOptions{ReturnUnknownFieldPaths: track})
	unknown = append(unknown, paths...)
	structuraldefaulting.Default(obj, s.structural)
	return unknown
}

// UnknownApplyFields reports the fields of a server-side apply configuration that the
// custom resource's schema does not declare. kube-apiserver rejects them with 500 (its
// typed patch converter fails), whatever fieldValidation says.
func (r *Registry) UnknownApplyFields(cs *memory.ClusterStore, res *resources.Resource, applied *unstructured.Unstructured) error {
	s := r.customSchema(cs, res)
	if s == nil {
		return nil
	}
	cp := applied.DeepCopy()
	unknown := pruneAndDefault(s, cp.Object, true)
	if len(unknown) == 0 {
		return nil
	}
	msg := fmt.Sprintf("failed to create typed patch object (%s/%s; %s): ", applied.GetNamespace(), applied.GetName(), res.GVK)
	if len(unknown) == 1 {
		msg += "." + unknown[0] + ": field not declared in schema"
	} else {
		msg += "errors:"
		for _, p := range unknown {
			msg += "\n  ." + p + ": field not declared in schema"
		}
	}
	return internalErrorNoReason(msg)
}

// admitCustom prunes, defaults and validates a custom resource write. old is nil on create;
// status is true for writes through the status subresource.
func (r *Registry) admitCustom(cs *memory.ClusterStore, res *resources.Resource, obj, old *unstructured.Unstructured, status bool) field.ErrorList {
	s := r.customSchema(cs, res)
	if s == nil {
		return nil
	}
	pruneAndDefault(s, obj.Object, false)
	ctx := context.Background()
	if old == nil {
		errs := apiservervalidation.ValidateCustomResource(nil, obj.Object, s.validator)
		errs = append(errs, schemaobjectmeta.Validate(ctx, nil, obj.Object, s.structural, false)...)
		return append(errs, structurallisttype.ValidateListSetsAndMaps(nil, s.structural, obj.Object)...)
	}
	// Validation ratcheting (CRDValidationRatcheting, GA): unchanged invalid values pass.
	correlated := common.NewCorrelatedObject(obj.Object, old.Object, &model.Structural{Structural: s.structural})
	var errs field.ErrorList
	if status {
		if st, ok := obj.Object["status"]; ok && s.status != nil {
			errs = apiservervalidation.ValidateCustomResourceUpdate(field.NewPath("status"), st, old.Object["status"], s.status,
				apiservervalidation.WithRatcheting(correlated.Key("status")))
		}
		if newErrs := structurallisttype.ValidateListSetsAndMaps(nil, s.structural, obj.Object); len(newErrs) > 0 {
			if oldErrs := structurallisttype.ValidateListSetsAndMaps(nil, s.structural, old.Object); len(oldErrs) == 0 {
				errs = append(errs, newErrs...)
			}
		}
		return errs
	}
	errs = apiservervalidation.ValidateCustomResourceUpdate(nil, obj.Object, old.Object, s.validator, apiservervalidation.WithRatcheting(correlated))
	errs = append(errs, schemaobjectmeta.Validate(ctx, nil, obj.Object, s.structural, false)...)
	if oldErrs := structurallisttype.ValidateListSetsAndMaps(nil, s.structural, old.Object); len(oldErrs) == 0 {
		errs = append(errs, structurallisttype.ValidateListSetsAndMaps(nil, s.structural, obj.Object)...)
	}
	return errs
}
