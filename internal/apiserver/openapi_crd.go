package apiserver

import (
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"strings"
	"weak"

	openapiv2 "github.com/google/gnostic-models/openapiv2"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// OpenAPI for custom resources: like kube-apiserver, the schemas of served CRD versions are
// published in /openapi/v2 (definitions) and /openapi/v3 (one document per group version).
// Clients such as Argo CD (server-side diff) and kubectl explain resolve custom types there.
// Documents are built per CRD set and shared by all clusters with the same view fingerprint,
// so 1,000 clusters with identical CRDs cost one copy.

// openapiFor returns the OpenAPI documents for a cluster. The cluster's view holds the
// document; the shared map only holds weak pointers, so documents of CRD sets no live view
// uses (for example intermediate sets while CRDs are installed one by one) are collected.
func (s *Server) openapiFor(c *cluster.Cluster) *openAPI {
	v := c.Resources()
	if !v.HasCustom() {
		return s.openapi
	}
	return v.Memo("openapi", func() any {
		s.oaMu.Lock()
		if p, ok := s.oaShared[v.Fingerprint]; ok {
			if d := p.Value(); d != nil {
				s.oaMu.Unlock()
				return d
			}
		}
		s.oaMu.Unlock()
		d, err := s.buildCustomOpenAPI(c, v)
		if err != nil {
			s.log.Warn("openapi for custom resources", "cluster", c.Name, "err", err)
			return s.openapi
		}
		s.oaMu.Lock()
		defer s.oaMu.Unlock()
		if len(s.oaShared) >= 1024 { // drop collected entries
			for k, p := range s.oaShared {
				if p.Value() == nil {
					delete(s.oaShared, k)
				}
			}
		}
		s.oaShared[v.Fingerprint] = weak.Make(d)
		return d
	}).(*openAPI)
}

// crdSchemas reads the openAPIV3Schema of every CRD version from the cluster's store,
// keyed by group/version/kind.
func (s *Server) crdSchemas(c *cluster.Cluster) (map[schema.GroupVersionKind]json.RawMessage, error) {
	crd, ok := s.Catalog.ByGVR(schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"})
	if !ok {
		return nil, nil
	}
	lr, err := c.Store.List(crd.ID, memory.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := map[schema.GroupVersionKind]json.RawMessage{}
	for _, o := range lr.Items {
		var doc struct {
			Spec struct {
				Group    string                `json:"group"`
				Names    struct{ Kind string } `json:"names"`
				Versions []struct {
					Name   string `json:"name"`
					Schema struct {
						OpenAPIV3Schema json.RawMessage `json:"openAPIV3Schema"`
					} `json:"schema"`
				} `json:"versions"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(o.Bytes(), &doc); err != nil {
			return nil, err
		}
		for _, ver := range doc.Spec.Versions {
			if len(ver.Schema.OpenAPIV3Schema) > 0 {
				out[schema.GroupVersionKind{Group: doc.Spec.Group, Version: ver.Name, Kind: doc.Spec.Names.Kind}] = ver.Schema.OpenAPIV3Schema
			}
		}
	}
	return out, nil
}

// definitionName follows kube-apiserver's naming: reversed group, version, kind
// (monitoring.coreos.com/v1 Prometheus -> com.coreos.monitoring.v1.Prometheus).
func definitionName(gvk schema.GroupVersionKind) string {
	parts := strings.Split(gvk.Group, ".")
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, ".") + "." + gvk.Version + "." + gvk.Kind
}

const objectMetaName = "io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta"

// typeSchema wraps a CRD schema as a top-level type: apiVersion/kind/metadata and the GVK
// extension clients use to map kinds to definitions. v2 selects the OpenAPI v2 form.
func typeSchema(raw json.RawMessage, gvk schema.GroupVersionKind, v2 bool) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if v2 {
		toV2(m)
	}
	props, _ := m["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		m["properties"] = props
	}
	ref := "#/components/schemas/" + objectMetaName
	if v2 {
		ref = "#/definitions/" + objectMetaName
	}
	props["apiVersion"] = map[string]any{"type": "string", "description": "APIVersion defines the versioned schema of this representation of an object."}
	props["kind"] = map[string]any{"type": "string", "description": "Kind is a string value representing the REST resource this object represents."}
	if v2 {
		props["metadata"] = map[string]any{"$ref": ref}
	} else {
		props["metadata"] = map[string]any{"allOf": []any{map[string]any{"$ref": ref}}, "default": map[string]any{}}
	}
	if m["type"] == nil {
		m["type"] = "object"
	}
	m["x-kubernetes-group-version-kind"] = []any{map[string]any{"group": gvk.Group, "version": gvk.Version, "kind": gvk.Kind}}
	return m, nil
}

// toV2 drops what OpenAPI v2 cannot express, as kube-apiserver does when publishing CRD
// schemas in v2: nullable (and the type of nullable fields), oneOf/anyOf/not, CEL rules, and
// the type of int-or-string fields.
func toV2(m map[string]any) {
	if n, _ := m["nullable"].(bool); n {
		delete(m, "type")
	}
	if ios, _ := m["x-kubernetes-int-or-string"].(bool); ios {
		delete(m, "type")
	}
	for _, k := range []string{"nullable", "oneOf", "anyOf", "not", "x-kubernetes-validations"} {
		delete(m, k)
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for _, p := range props {
			if pm, ok := p.(map[string]any); ok {
				toV2(pm)
			}
		}
	}
	for _, k := range []string{"items", "additionalProperties"} {
		if sub, ok := m[k].(map[string]any); ok {
			toV2(sub)
		}
	}
}

func (s *Server) buildCustomOpenAPI(c *cluster.Cluster, v *resources.View) (*openAPI, error) {
	schemas, err := s.crdSchemas(c)
	if err != nil {
		return nil, err
	}
	base := s.openapi
	out := &openAPI{v3: make(map[string][]byte, len(base.v3)+len(v.CustomGroups()))}
	for k, b := range base.v3 {
		out.v3[k] = b
	}

	// v2: base document plus one definition per served custom version.
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(base.v2JSON, &doc); err != nil {
		return nil, err
	}
	var defs map[string]json.RawMessage
	if err := json.Unmarshal(doc["definitions"], &defs); err != nil {
		return nil, err
	}
	byGV := map[string]map[string]any{}      // v3 key -> component schemas
	pathsByGV := map[string]map[string]any{} // v3 key -> paths
	for _, r := range v.Custom() {
		raw, ok := schemas[r.GVK]
		if !ok {
			continue
		}
		m2, err := typeSchema(raw, r.GVK, true)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.GVK, err)
		}
		if defs[definitionName(r.GVK)], err = json.Marshal(m2); err != nil {
			return nil, err
		}
		m3, err := typeSchema(raw, r.GVK, false)
		if err != nil {
			return nil, err
		}
		key := "apis/" + r.GVK.Group + "/" + r.GVK.Version
		if byGV[key] == nil {
			byGV[key] = map[string]any{}
			pathsByGV[key] = map[string]any{}
		}
		byGV[key][definitionName(r.GVK)] = m3
		// Item GET path with the GVK extension: kubectl explain maps resources to kinds here.
		p := "/" + key + "/" + r.GVR.Resource + "/{name}"
		if r.Namespaced {
			p = "/" + key + "/namespaces/{namespace}/" + r.GVR.Resource + "/{name}"
		}
		ref := map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/" + definitionName(r.GVK)}}
		pathsByGV[key][p] = map[string]any{"get": map[string]any{
			"operationId": "read" + r.GVK.Kind,
			"responses": map[string]any{"200": map[string]any{"description": "OK",
				"content": map[string]any{"application/json": ref, "application/yaml": ref}}},
			"x-kubernetes-action":             "get",
			"x-kubernetes-group-version-kind": map[string]any{"group": r.GVK.Group, "version": r.GVK.Version, "kind": r.GVK.Kind},
		}}
	}
	if doc["definitions"], err = json.Marshal(defs); err != nil {
		return nil, err
	}
	if out.v2JSON, err = json.Marshal(doc); err != nil {
		return nil, err
	}
	pdoc, err := openapiv2.ParseDocument(out.v2JSON)
	if err != nil {
		return nil, fmt.Errorf("parse v2: %w", err)
	}
	if out.v2Proto, err = proto.Marshal(pdoc); err != nil {
		return nil, err
	}

	// v3: one document per custom group version; ObjectMeta and its dependencies are copied
	// from the core document.
	metaDeps, err := s.v3Closure(objectMetaName)
	if err != nil {
		return nil, err
	}
	var root map[string]map[string]map[string]string
	if err := json.Unmarshal(base.v3Root, &root); err != nil {
		return nil, err
	}
	for key, comps := range byGV {
		for k, sch := range metaDeps {
			comps[k] = sch
		}
		d := map[string]any{"openapi": "3.0.0", "info": map[string]any{"title": "Kubernetes CRD Swagger", "version": "v0.1.0"},
			"paths": pathsByGV[key], "components": map[string]any{"schemas": comps}}
		b, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		out.v3[key] = b
		sum := sha512.Sum512(b)
		root["paths"][key] = map[string]string{"serverRelativeURL": fmt.Sprintf("/openapi/v3/%s?hash=%X", key, sum)}
	}
	if out.v3Root, err = json.Marshal(root); err != nil {
		return nil, err
	}
	return out, nil
}

// v3Closure returns the named core component schema and all schemas it references.
func (s *Server) v3Closure(name string) (map[string]any, error) {
	var core struct {
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(s.openapi.v3["api/v1"], &core); err != nil {
		return nil, err
	}
	out := map[string]any{}
	queue := []string{name}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if _, done := out[n]; done {
			continue
		}
		sch, ok := core.Components.Schemas[n]
		if !ok {
			return nil, fmt.Errorf("core OpenAPI v3 schema %s missing", n)
		}
		out[n] = sch
		refs := map[string]bool{}
		collectRefs(sch, refs)
		for r := range refs {
			queue = append(queue, strings.TrimPrefix(r, "#/components/schemas/"))
		}
	}
	return out, nil
}
