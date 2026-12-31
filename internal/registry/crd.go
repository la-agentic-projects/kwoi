package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"kwoi.dev/kwoi/internal/resources"
)

// CRDCleanupFinalizer is added to every CRD; it is removed after all instances are deleted.
const CRDCleanupFinalizer = "customresourcecleanup.apiextensions.k8s.io"

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

func isCRD(res *resources.Resource) bool {
	return res.GVR.Group == "apiextensions.k8s.io" && res.GVR.Resource == "customresourcedefinitions"
}

// IsCRD reports whether res is the CustomResourceDefinition resource.
func IsCRD(res *resources.Resource) bool { return isCRD(res) }

// crdValidations caches schema validation results by schema hash and error path.
// Bounded: reset when full.
var crdValidations = struct {
	sync.Mutex
	m map[string]field.ErrorList
}{m: map[string]field.ErrorList{}}

const maxCachedCRDValidations = 4096

// validateCRD checks a subset of apiextensions-apiserver's CRD validation: names, versions,
// and the openAPIV3Schema rules custom resource validation depends on (required, structural,
// valid defaults). apiextensions' full validation is not used: it links webhook, gRPC and
// tracing packages (+15 MB). old is nil on create.
func validateCRD(u *unstructured.Unstructured, old runtime.Object) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")
	group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
	plural, _, _ := unstructured.NestedString(u.Object, "spec", "names", "plural")
	kind, _, _ := unstructured.NestedString(u.Object, "spec", "names", "kind")
	scope, _, _ := unstructured.NestedString(u.Object, "spec", "scope")
	if group == "" {
		errs = append(errs, field.Required(spec.Child("group"), ""))
	} else if len(strings.Split(group, ".")) < 2 {
		errs = append(errs, field.Invalid(spec.Child("group"), group, "should be a domain with at least one dot"))
	}
	if plural == "" {
		errs = append(errs, field.Required(spec.Child("names", "plural"), ""))
	} else {
		for _, m := range validation.IsDNS1035Label(plural) {
			errs = append(errs, field.Invalid(spec.Child("names", "plural"), plural, m))
		}
	}
	if kind == "" {
		errs = append(errs, field.Required(spec.Child("names", "kind"), ""))
	}
	if scope != "Namespaced" && scope != "Cluster" {
		errs = append(errs, field.NotSupported(spec.Child("scope"), scope, []string{"Cluster", "Namespaced"}))
	}
	if want := plural + "." + group; u.GetName() != want {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), u.GetName(), fmt.Sprintf("must be spec.names.plural+\".\"+spec.group (%s)", want)))
	}
	versions, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	if len(versions) == 0 {
		errs = append(errs, field.Required(spec.Child("versions"), "must have at least one version"))
	}
	storage := 0
	for i, v := range versions {
		vm, ok := v.(map[string]any)
		if !ok {
			errs = append(errs, field.Invalid(spec.Child("versions").Index(i), v, "must be an object"))
			continue
		}
		if name, _ := vm["name"].(string); name == "" {
			errs = append(errs, field.Required(spec.Child("versions").Index(i).Child("name"), ""))
		}
		if s, _ := vm["storage"].(bool); s {
			storage++
		}
	}
	if len(versions) > 0 && storage != 1 {
		errs = append(errs, field.Invalid(spec.Child("versions"), storage, "must have exactly one version marked as storage version"))
	}
	var ou *unstructured.Unstructured
	if old != nil {
		ou = old.(*unstructured.Unstructured)
		og, _, _ := unstructured.NestedString(ou.Object, "spec", "group")
		if og != group {
			errs = append(errs, field.Invalid(spec.Child("group"), group, "field is immutable"))
		}
	}
	errs = append(errs, validateCRDSchemas(u, ou)...)
	if p, _, _ := unstructured.NestedBool(u.Object, "spec", "preserveUnknownFields"); p {
		if op := ou != nil && nestedBool(ou.Object, "spec", "preserveUnknownFields"); !op {
			errs = append(errs, field.Invalid(spec.Child("preserveUnknownFields"), true, "cannot set to true, set x-kubernetes-preserve-unknown-fields to true in spec.versions[*].schema instead"))
		}
	}
	return errs
}

func nestedBool(m map[string]any, path ...string) bool {
	b, _, _ := unstructured.NestedBool(m, path...)
	return b
}

func versionSchemas(u *unstructured.Unstructured) (names []string, schemas []map[string]any) {
	versions, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	for _, v := range versions {
		vm, _ := v.(map[string]any)
		name, _ := vm["name"].(string)
		sch, _, _ := unstructured.NestedMap(vm, "schema", "openAPIV3Schema")
		names = append(names, name)
		schemas = append(schemas, sch)
	}
	return names, schemas
}

// validateCRDSchemas requires a structural openAPIV3Schema with valid defaults for every
// version. Like kube-apiserver, unchanged schemas are not revalidated on update, and a schema
// is only required if the old CRD had one for every version. Error paths use
// spec.validation.openAPIV3Schema when all versions share one schema (kube-apiserver's
// internal representation), spec.versions[i].schema.openAPIV3Schema otherwise.
func validateCRDSchemas(u, old *unstructured.Unstructured) field.ErrorList {
	names, schemas := versionSchemas(u)
	oldSchemas := map[string]string{}
	requireSchema := true
	if old != nil {
		on, os := versionSchemas(old)
		for i, sch := range os {
			if sch == nil {
				requireSchema = false
				continue
			}
			oldSchemas[on[i]] = SchemaHash(sch)
		}
	}
	hashes := make([]string, len(schemas))
	shared := len(schemas) > 0
	for i, sch := range schemas {
		if sch != nil {
			hashes[i] = SchemaHash(sch)
		}
		shared = shared && sch != nil && hashes[i] == hashes[0]
	}
	var errs field.ErrorList
	for i, sch := range schemas {
		vp := field.NewPath("spec", "versions").Index(i)
		if sch == nil {
			if requireSchema {
				errs = append(errs, field.Required(vp.Child("schema", "openAPIV3Schema"), ""))
			}
			continue
		}
		if h, ok := oldSchemas[names[i]]; ok && h == hashes[i] {
			continue
		}
		base := vp.Child("schema", "openAPIV3Schema")
		if shared {
			if i > 0 {
				continue // reported once for the shared schema
			}
			base = field.NewPath("spec", "validation", "openAPIV3Schema")
		}
		errs = append(errs, schemaErrors(hashes[i], sch, base)...)
	}
	return errs
}

// schemaErrors validates one schema (cached by hash and path: every cluster applying the
// same CRD validates it once).
func schemaErrors(hash string, sch map[string]any, base *field.Path) field.ErrorList {
	key := hash + "|" + base.String()
	crdValidations.Lock()
	errs, hit := crdValidations.m[key]
	crdValidations.Unlock()
	if hit {
		return errs
	}
	errs = structuralErrors(sch, base)
	crdValidations.Lock()
	if len(crdValidations.m) >= maxCachedCRDValidations {
		crdValidations.m = map[string]field.ErrorList{}
	}
	crdValidations.m[key] = errs
	crdValidations.Unlock()
	return errs
}

func structuralErrors(sch map[string]any, base *field.Path) field.ErrorList {
	b, err := json.Marshal(sch)
	if err != nil {
		return field.ErrorList{field.Invalid(base, "", err.Error())}
	}
	v1 := &apiextensionsv1.JSONSchemaProps{}
	if err := json.Unmarshal(b, v1); err != nil {
		return field.ErrorList{field.Invalid(base, "", err.Error())}
	}
	internal := &apiextensions.JSONSchemaProps{}
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v1, internal, nil); err != nil {
		return field.ErrorList{field.Invalid(base, "", err.Error())}
	}
	ss, err := structuralschema.NewStructural(internal)
	if err != nil {
		return field.ErrorList{field.Invalid(base, "", err.Error())}
	}
	if errs := structuralschema.ValidateStructural(base, ss); len(errs) > 0 {
		return errs
	}
	errs, err := structuraldefaulting.ValidateDefaults(context.Background(), base, ss, true, true)
	if err != nil {
		return field.ErrorList{field.Invalid(base, "", err.Error())}
	}
	return errs
}

// internalErrorNoReason is a 500 Status without a reason, as kube-apiserver returns for
// failed typed patch conversions.
func internalErrorNoReason(msg string) error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusInternalServerError, Message: msg}}
}
