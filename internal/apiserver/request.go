package apiserver

import (
	"net/http"
	"strings"
)

// requestInfo is the parsed form of a cluster-relative Kubernetes API path.
type requestInfo struct {
	IsResource  bool
	APIPrefix   string // "api" or "apis"
	Group       string
	Version     string
	Namespace   string
	Resource    string
	Name        string
	Subresource string
	Verb        string // get, list, watch, create, update, patch, delete, deletecollection
	Parts       []string
}

// parseRequestInfo mirrors k8s.io/apiserver RequestInfoFactory for the supported layouts:
//
//	/api/{version}/{resource}/{name}/{subresource}
//	/api/{version}/namespaces/{namespace}/{resource}/{name}/{subresource}
//	/apis/{group}/{version}/...
//	/api/{version}/watch/... (deprecated watch prefix)
func parseRequestInfo(method, path string, watchParam bool) *requestInfo {
	ri := &requestInfo{}
	p := strings.Trim(path, "/")
	if p == "" {
		return ri
	}
	parts := strings.Split(p, "/")
	ri.Parts = parts
	if parts[0] != "api" && parts[0] != "apis" {
		return ri
	}
	ri.APIPrefix = parts[0]
	parts = parts[1:]
	if ri.APIPrefix == "apis" {
		if len(parts) < 2 {
			return ri
		}
		ri.Group = parts[0]
		parts = parts[1:]
	} else if len(parts) < 1 {
		return ri
	}
	ri.Version = parts[0]
	parts = parts[1:]
	if len(parts) == 0 {
		return ri
	}
	ri.IsResource = true
	legacyWatch := false
	if parts[0] == "watch" {
		legacyWatch = true
		parts = parts[1:]
		if len(parts) == 0 {
			ri.IsResource = false
			return ri
		}
	}
	if parts[0] == "namespaces" && len(parts) > 1 {
		if len(parts) > 2 {
			ri.Namespace = parts[1]
			parts = parts[2:]
		} else {
			// /namespaces/{name}
			ri.Resource = "namespaces"
			ri.Name = parts[1]
			parts = nil
		}
	}
	if len(parts) > 0 {
		ri.Resource = parts[0]
		if len(parts) > 1 {
			ri.Name = parts[1]
		}
		if len(parts) > 2 {
			ri.Subresource = parts[2]
		}
		if len(parts) > 3 {
			ri.IsResource = false // unsupported deeper paths
			return ri
		}
	}
	// /api/v1/namespaces/{name}/{subresource} (status, finalize)
	if ri.Namespace != "" && ri.Name == "" && (ri.Resource == "status" || ri.Resource == "finalize") {
		ri.Subresource = ri.Resource
		ri.Name = ri.Namespace
		ri.Resource = "namespaces"
		ri.Namespace = ""
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		switch {
		case legacyWatch || (watchParam && ri.Name == "") || (watchParam && ri.Name != "" && ri.Subresource == ""):
			ri.Verb = "watch"
		case ri.Name == "":
			ri.Verb = "list"
		default:
			ri.Verb = "get"
		}
	case http.MethodPost:
		ri.Verb = "create"
	case http.MethodPut:
		ri.Verb = "update"
	case http.MethodPatch:
		ri.Verb = "patch"
	case http.MethodDelete:
		if ri.Name == "" {
			ri.Verb = "deletecollection"
		} else {
			ri.Verb = "delete"
		}
	}
	return ri
}
