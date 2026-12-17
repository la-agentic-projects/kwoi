package apiserver

import (
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	openapiv2 "github.com/google/gnostic-models/openapiv2"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/runtime/schema"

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
