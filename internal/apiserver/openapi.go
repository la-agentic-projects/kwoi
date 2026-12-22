package apiserver

import (
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	openapiv2 "github.com/google/gnostic-models/openapiv2"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/kube-openapi/pkg/validation/spec"

	"kwoi.dev/kwoi/internal/resources"
)

const (
	// Response content type used by kube-apiserver (clients send the "@v1.0" form in Accept).
	mimeOpenAPIV2Proto = "application/com.github.proto-openapi.spec.v2.v1.0+protobuf"
)

// openAPI holds the filtered OpenAPI documents (shared by all clusters).
type openAPI struct {
	v2JSON  []byte
	v2Proto []byte
	v3Root  []byte
	v3      map[string][]byte // "api/v1", "apis/apps/v1"
}

func gunzip(name string) ([]byte, error) {
	b, err := resources.ReadReference(name)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// servedPath reports whether an OpenAPI path belongs to a served resource.
func servedPath(c *resources.Catalog, p string) bool {
	ri := parseRequestInfo(http.MethodGet, p, false)
	if !ri.IsResource || ri.Resource == "" {
		return false
	}
	res, ok := c.ByGVR(schema.GroupVersionResource{Group: ri.Group, Version: ri.Version, Resource: ri.Resource})
	if !ok {
		return false
	}
	if ri.Subresource != "" {
		_, ok := res.Subresources[ri.Subresource]
		return ok
	}
	return true
}

func filterPaths(c *resources.Catalog, doc map[string]json.RawMessage) error {
	var paths map[string]json.RawMessage
	if err := json.Unmarshal(doc["paths"], &paths); err != nil {
		return err
	}
	for p := range paths {
		// Strip templated segments so parseRequestInfo sees a concrete path.
		if !servedPath(c, strings.NewReplacer("{namespace}", "ns", "{name}", "n", "{path}", "p").Replace(p)) {
			delete(paths, p)
		}
	}
	b, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	doc["paths"] = b
	return nil
}

// collectRefs adds every "$ref" target found in v (decoded JSON) to refs.
func collectRefs(v any, refs map[string]bool) {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if k == "$ref" {
				if s, ok := x.(string); ok {
					refs[s] = true
				}
				continue
			}
			collectRefs(x, refs)
		}
	case []any:
		for _, x := range t {
			collectRefs(x, refs)
		}
	}
}

// pruneDefinitions keeps only schemas transitively referenced from the remaining paths, like
// a real server that publishes only installed APIs. section is "definitions" (v2) or
// "components" (v3, schemas under components.schemas).
func pruneDefinitions(doc map[string]json.RawMessage, v3 bool) error {
	var paths any
	if err := json.Unmarshal(doc["paths"], &paths); err != nil {
		return err
	}
	var defs map[string]any
	prefix := "#/definitions/"
	var components map[string]json.RawMessage
	if v3 {
		prefix = "#/components/schemas/"
		if err := json.Unmarshal(doc["components"], &components); err != nil {
			return err
		}
		if err := json.Unmarshal(components["schemas"], &defs); err != nil {
			return err
		}
	} else if err := json.Unmarshal(doc["definitions"], &defs); err != nil {
		return err
	}
	keep := map[string]bool{}
	refs := map[string]bool{}
	collectRefs(paths, refs)
	for len(refs) > 0 {
		next := map[string]bool{}
		for r := range refs {
			name := strings.TrimPrefix(r, prefix)
			if keep[name] || defs[name] == nil {
				continue
			}
			keep[name] = true
			collectRefs(defs[name], next)
		}
		refs = next
	}
	for name := range defs {
		if !keep[name] {
			delete(defs, name)
		}
	}
	b, err := json.Marshal(defs)
	if err != nil {
		return err
	}
	if v3 {
		components["schemas"] = b
		if doc["components"], err = json.Marshal(components); err != nil {
			return err
		}
	} else {
		doc["definitions"] = b
	}
	return nil
}

func loadOpenAPI(c *resources.Catalog) (*openAPI, error) {
	oa := &openAPI{v3: map[string][]byte{}}
	raw, err := gunzip("openapi-v2.json.gz")
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if err := filterPaths(c, doc); err != nil {
		return nil, err
	}
	if err := pruneDefinitions(doc, false); err != nil {
		return nil, err
	}
	if oa.v2JSON, err = json.Marshal(doc); err != nil {
		return nil, err
	}
	pdoc, err := openapiv2.ParseDocument(oa.v2JSON)
	if err != nil {
		return nil, fmt.Errorf("parse v2: %w", err)
	}
	if oa.v2Proto, err = proto.Marshal(pdoc); err != nil {
		return nil, err
	}
	type entry struct {
		ServerRelativeURL string `json:"serverRelativeURL"`
	}
	root := map[string]map[string]entry{"paths": {}}
	gvs := map[string]bool{}
	for _, r := range c.All() {
		gv := r.GVR.GroupVersion()
		key := "api/" + gv.Version
		if gv.Group != "" {
			key = "apis/" + gv.Group + "/" + gv.Version
		}
		if gvs[key] {
			continue
		}
		gvs[key] = true
		raw, err := gunzip("openapi-v3/" + strings.ReplaceAll(key, "/", "_") + ".json.gz")
		if err != nil {
			return nil, err
		}
		var d map[string]json.RawMessage
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		if err := filterPaths(c, d); err != nil {
			return nil, err
		}
		if err := pruneDefinitions(d, true); err != nil {
			return nil, err
		}
		b, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		oa.v3[key] = b
		sum := sha512.Sum512(b)
		// Server-relative without the cluster prefix: client-go prepends its base path.
		root["paths"][key] = entry{ServerRelativeURL: fmt.Sprintf("/openapi/v3/%s?hash=%X", key, sum)}
	}
	if oa.v3Root, err = json.Marshal(root); err != nil {
		return nil, err
	}
	return oa, nil
}

// v3Schemas merges the component schemas of all served OpenAPI v3 group documents (used for
// server-side apply; v3 schemas include field defaults).
func (oa *openAPI) v3Schemas() (map[string]*spec.Schema, error) {
	out := map[string]*spec.Schema{}
	for key, raw := range oa.v3 {
		var doc struct {
			Components struct {
				Schemas map[string]*spec.Schema `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("openapi v3 %s: %w", key, err)
		}
		for k, v := range doc.Components.Schemas {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no OpenAPI v3 schemas")
	}
	return out, nil
}

// serveOpenAPI handles /openapi/v2 and /openapi/v3[/...].
func (s *Server) serveOpenAPI(w http.ResponseWriter, r *http.Request, path string) bool {
	switch {
	case path == "/openapi/v2":
		for _, mt := range parseAccept(r.Header.Get("Accept")) {
			if strings.Contains(mt.typ, "protobuf") {
				writeRaw(w, http.StatusOK, mimeOpenAPIV2Proto, s.openapi.v2Proto)
				return true
			}
			if mt.typ == mimeJSON || mt.typ == "*/*" {
				break
			}
		}
		writeRaw(w, http.StatusOK, mimeJSON, s.openapi.v2JSON)
		return true
	case path == "/openapi/v3":
		writeRaw(w, http.StatusOK, mimeJSON, s.openapi.v3Root)
		return true
	case strings.HasPrefix(path, "/openapi/v3/"):
		if b, ok := s.openapi.v3[strings.TrimPrefix(path, "/openapi/v3/")]; ok {
			if r.URL.Query().Get("hash") != "" {
				w.Header().Set("Cache-Control", "public, immutable")
			}
			w.Header().Set("Content-Type", mimeJSON)
			w.WriteHeader(http.StatusOK)
			writeChunked(w, b)
			return true
		}
	}
	return false
}
