package apiserver

import (
	"net/http"
	"reflect"
	"testing"
)

func TestParseRequestInfo(t *testing.T) {
	cases := []struct {
		method, path string
		watch        bool
		want         requestInfo
	}{
		{"GET", "/api/v1/namespaces", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Resource: "namespaces", Verb: "list"}},
		{"GET", "/api/v1/namespaces/default", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Resource: "namespaces", Name: "default", Verb: "get"}},
		{"PUT", "/api/v1/namespaces/default/finalize", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Resource: "namespaces", Name: "default", Subresource: "finalize", Verb: "update"}},
		{"GET", "/api/v1/namespaces/default/status", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Resource: "namespaces", Name: "default", Subresource: "status", Verb: "get"}},
		{"GET", "/api/v1/namespaces/ns/pods", true, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Namespace: "ns", Resource: "pods", Verb: "watch"}},
		{"GET", "/api/v1/watch/namespaces/ns/pods", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Namespace: "ns", Resource: "pods", Verb: "watch"}},
		{"GET", "/api/v1/namespaces/ns/pods/p/log", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Namespace: "ns", Resource: "pods", Name: "p", Subresource: "log", Verb: "get"}},
		{"PATCH", "/apis/apps/v1/namespaces/ns/deployments/d/scale", false, requestInfo{IsResource: true, APIPrefix: "apis", Group: "apps", Version: "v1", Namespace: "ns", Resource: "deployments", Name: "d", Subresource: "scale", Verb: "patch"}},
		{"DELETE", "/apis/apps/v1/namespaces/ns/deployments", false, requestInfo{IsResource: true, APIPrefix: "apis", Group: "apps", Version: "v1", Namespace: "ns", Resource: "deployments", Verb: "deletecollection"}},
		{"GET", "/api/v1/nodes/n1", false, requestInfo{IsResource: true, APIPrefix: "api", Version: "v1", Resource: "nodes", Name: "n1", Verb: "get"}},
	}
	for _, c := range cases {
		got := parseRequestInfo(c.method, c.path, c.watch)
		got.Parts = nil
		if !reflect.DeepEqual(*got, c.want) {
			t.Errorf("%s %s:\n got %+v\nwant %+v", c.method, c.path, *got, c.want)
		}
	}
	if ri := parseRequestInfo(http.MethodGet, "/apis/apps/v1/namespaces/a/b/c/d/e", false); ri.IsResource {
		t.Error("deep path must not be a resource")
	}
}

func TestNegotiate(t *testing.T) {
	cases := map[string]outputKind{
		"":                 outFull,
		"application/json": outFull,
		"application/vnd.kubernetes.protobuf, application/json":                                                           outFull,
		"application/vnd.kubernetes.protobuf":                                                                             outNotAcceptable,
		"application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json": outTable,
		"application/json;as=PartialObjectMetadataList;v=v1;g=meta.k8s.io":                                                outPartialMetadata,
		"application/json;as=Unknown;v=v1;g=meta.k8s.io":                                                                  outNotAcceptable,
	}
	for accept, want := range cases {
		if got := negotiate(accept); got != want {
			t.Errorf("%q: got %v want %v", accept, got, want)
		}
	}
}
