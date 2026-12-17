package registry

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"kwoi.dev/kwoi/internal/resources"
)

// CRDCleanupFinalizer is added to every CRD; it is removed after all instances are deleted.
const CRDCleanupFinalizer = "customresourcecleanup.apiextensions.k8s.io"

func isCRD(res *resources.Resource) bool {
	return res.GVR.Group == "apiextensions.k8s.io" && res.GVR.Resource == "customresourcedefinitions"
}

// IsCRD reports whether res is the CustomResourceDefinition resource.
func IsCRD(res *resources.Resource) bool { return isCRD(res) }

// validateCRD checks the structural invariants KWOI relies on (a subset of
// apiextensions-apiserver validation).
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
	if old != nil {
		og, _, _ := unstructured.NestedString(old.(*unstructured.Unstructured).Object, "spec", "group")
		if og != group {
			errs = append(errs, field.Invalid(spec.Child("group"), group, "field is immutable"))
		}
	}
	return errs
}
