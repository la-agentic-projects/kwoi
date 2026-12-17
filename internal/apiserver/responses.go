package apiserver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	mimeJSON = "application/json"
)

// writeJSON encodes v as JSON with the given status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeError(w, apierrors.NewInternalError(err))
		return
	}
	writeRaw(w, code, mimeJSON, b)
}

func writeRaw(w http.ResponseWriter, code int, contentType string, b []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache, private")
	w.WriteHeader(code)
	writeChunked(w, b)
}

// writeChunkSize bounds single writes. Go's HTTP/2 server emits one DATA frame per write (up to
// the peer's max frame size, 16 MiB for Go clients) and each connection's framer keeps a buffer
// as large as the largest frame it ever wrote. Chunking keeps that per-connection memory small
// (measured: 132 MB of retained framer buffers for ~100 Argo CD connections before chunking).
const writeChunkSize = 32 << 10

func writeChunked(w io.Writer, b []byte) {
	for len(b) > 0 {
		n := min(len(b), writeChunkSize)
		if _, err := w.Write(b[:n]); err != nil {
			return
		}
		b = b[n:]
	}
}

// toStatus converts any error into a Kubernetes Status.
func toStatus(err error) *metav1.Status {
	var as apierrors.APIStatus
	if errors.As(err, &as) {
		s := as.Status()
		s.Kind, s.APIVersion = "Status", "v1"
		if s.Status == "" {
			s.Status = metav1.StatusFailure
		}
		return &s
	}
	s := apierrors.NewInternalError(err).Status()
	s.Kind, s.APIVersion = "Status", "v1"
	return &s
}

// writeError writes a Kubernetes Status error response.
func writeError(w http.ResponseWriter, err error) {
	s := toStatus(err)
	code := int(s.Code)
	if code == 0 {
		code = http.StatusInternalServerError
	}
	b, _ := json.Marshal(s)
	writeRaw(w, code, mimeJSON, b)
}

// mediaType is one entry of an Accept header.
type mediaType struct {
	typ    string // e.g. application/json
	params map[string]string
}

func parseAccept(h string) []mediaType {
	if h == "" {
		return []mediaType{{typ: "*/*"}}
	}
	var out []mediaType
	for _, part := range strings.Split(h, ",") {
		fields := strings.Split(part, ";")
		mt := mediaType{typ: strings.ToLower(strings.TrimSpace(fields[0])), params: map[string]string{}}
		for _, f := range fields[1:] {
			k, v, _ := strings.Cut(strings.TrimSpace(f), "=")
			mt.params[strings.ToLower(k)] = v
		}
		out = append(out, mt)
	}
	return out
}

// outputKind is the negotiated representation.
type outputKind int

const (
	outFull outputKind = iota
	outTable
	outPartialMetadata
	outNotAcceptable
)

// negotiate selects the response representation for resource responses. Protobuf and other
// unsupported encodings are skipped in favour of a JSON alternative; if none is acceptable,
// outNotAcceptable is returned.
func negotiate(accept string) outputKind {
	for _, mt := range parseAccept(accept) {
		if mt.typ != mimeJSON && mt.typ != "*/*" && mt.typ != "application/*" {
			continue
		}
		as := mt.params["as"]
		switch {
		case as == "":
			return outFull
		case as == "Table" && mt.params["g"] == "meta.k8s.io" && (mt.params["v"] == "v1" || mt.params["v"] == "v1beta1"):
			return outTable
		case (as == "PartialObjectMetadata" || as == "PartialObjectMetadataList") && mt.params["g"] == "meta.k8s.io" && (mt.params["v"] == "v1" || mt.params["v"] == "v1beta1"):
			return outPartialMetadata
		}
	}
	return outNotAcceptable
}

func notAcceptable() error {
	return apierrors.NewGenericServerResponse(http.StatusNotAcceptable, "", schemaGR(), "", "only application/json is supported", 0, false)
}

func unsupportedMediaType(ct string) error {
	return apierrors.NewGenericServerResponse(http.StatusUnsupportedMediaType, "", schemaGR(), "",
		"the body of the request was in an unknown format - accepted media types include: application/json-patch+json, application/merge-patch+json, application/strategic-merge-patch+json (got "+ct+")", 0, false)
}
