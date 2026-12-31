package apiserver

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	certificatesv1 "k8s.io/api/certificates/v1"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer/protobuf"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/yaml"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

const maxBodyBytes = 3 << 20

// protoSerializer decodes protobuf request bodies: client-go's built-in types plus
// apiextensions.k8s.io/v1 (CRDs are stored unstructured, ADR 0008, but typed clients such as
// operators that install their own CRDs send them as protobuf, which kube-apiserver accepts).
var protoSerializer = func() *protobuf.Serializer {
	s := runtime.NewScheme()
	utilruntime.Must(scheme.AddToScheme(s))
	utilruntime.Must(apiextensionsv1.AddToScheme(s))
	return protobuf.NewSerializer(s, s)
}()

// reqCtx carries per-request state for resource handlers.
type reqCtx struct {
	s   *Server
	c   *cluster.Cluster
	ri  *requestInfo
	res *resources.Resource
	w   http.ResponseWriter
	r   *http.Request
	q   map[string][]string
}

func (x *reqCtx) store() *memory.ClusterStore { return x.c.Store }

func (x *reqCtx) param(k string) string {
	if v := x.q[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (x *reqCtx) dryRun() bool {
	for _, v := range x.q["dryRun"] {
		if v == "All" {
			return true
		}
	}
	return false
}

// notFoundPath is kube-apiserver's response for unknown paths and resources.
func notFoundPath() error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusNotFound,
		Reason: metav1.StatusReasonNotFound, Message: "the server could not find the requested resource", Details: &metav1.StatusDetails{}}}
}

// serveResource handles a resource request after authentication.
func (s *Server) serveResource(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, ri *requestInfo) {
	res, ok := c.Resources().ByGVR(schema.GroupVersionResource{Group: ri.Group, Version: ri.Version, Resource: ri.Resource})
	if !ok || !ri.IsResource || (!res.Namespaced && ri.Namespace != "") {
		writeError(w, notFoundPath())
		return
	}
	if ri.Subresource != "" {
		if _, ok := res.Subresources[ri.Subresource]; !ok && !(ri.Subresource == "finalize" && res.GVR.Resource == "namespaces") {
			writeError(w, notFoundPath())
			return
		}
	}
	x := &reqCtx{s: s, c: c, ri: ri, res: res, w: w, r: r, q: r.URL.Query()}
	var err error
	switch ri.Verb {
	case "get":
		err = x.get()
	case "list":
		err = x.list()
	case "watch":
		err = x.watch()
	case "create":
		err = x.create()
	case "update":
		err = x.update()
	case "patch":
		err = x.patch()
	case "delete":
		err = x.delete()
	case "deletecollection":
		err = x.deleteCollection()
	default:
		err = apierrors.NewMethodNotSupported(res.GVR.GroupResource(), r.Method)
	}
	if err != nil {
		writeError(w, err)
	}
}

// ---- reads ----

func (x *reqCtx) get() error {
	o, err := x.s.Registry.Get(x.store(), x.res, x.ri.Namespace, x.ri.Name)
	if err != nil {
		return err
	}
	switch x.ri.Subresource {
	case "", "status", "approval":
		return x.writeObject(http.StatusOK, o)
	case "scale":
		sc, err := x.toScale(o)
		if err != nil {
			return err
		}
		writeJSON(x.w, http.StatusOK, sc)
		return nil
	case "log":
		obj, err := registry.DecodeStored(x.res, o)
		if err != nil {
			return err
		}
		pod := obj.(*corev1.Pod)
		cname := x.param("container")
		if cname == "" && len(pod.Spec.Containers) > 0 {
			cname = pod.Spec.Containers[0].Name
		}
		msg := fmt.Sprintf("%s kwoi: simulated container %q of pod %s/%s; no real container is running\n",
			time.Now().UTC().Format(time.RFC3339), cname, pod.Namespace, pod.Name)
		writeRaw(x.w, http.StatusOK, "text/plain", []byte(msg))
		return nil
	}
	return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "GET")
}

// writeObject writes a single stored object in the negotiated representation.
func (x *reqCtx) writeObject(code int, o *storage.Object) error {
	switch negotiate(x.r.Header.Get("Accept")) {
	case outTable:
		t, err := x.s.table(x.res, []*storage.Object{o}, strconv.FormatUint(o.RV, 10), x.param("includeObject"))
		if err != nil {
			return err
		}
		writeJSON(x.w, code, t)
	case outPartialMetadata:
		b, err := partialMetadata(o)
		if err != nil {
			return err
		}
		writeRaw(x.w, code, mimeJSON, b)
	case outNotAcceptable:
		return notAcceptable()
	default:
		writeRaw(x.w, code, mimeJSON, registry.FullJSON(x.res, o))
	}
	return nil
}

type continueToken struct {
	V     string `json:"v"`
	RV    uint64 `json:"rv"`
	Start string `json:"start"`
}

func (x *reqCtx) predicate() (*storage.Predicate, error) {
	p := &storage.Predicate{Attrs: x.attrsFunc()}
	if ls := x.param("labelSelector"); ls != "" {
		sel, err := labels.Parse(ls)
		if err != nil {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("unable to parse requirement: %v", err))
		}
		p.Label = sel
	}
	if fs := x.param("fieldSelector"); fs != "" {
		sel, err := fields.ParseSelector(fs)
		if err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		for _, req := range sel.Requirements() {
			if !resources.SupportsField(x.res, req.Field) {
				return nil, apierrors.NewBadRequest(fmt.Sprintf("field label not supported: %s", req.Field))
			}
		}
		p.Field = sel
	}
	if x.ri.Name != "" { // watch on a single object
		sel := fields.OneTermEqualSelector("metadata.name", x.ri.Name)
		if p.Field != nil {
			sel = fields.AndSelectors(p.Field, sel)
		}
		p.Field = sel
	}
	return p, nil
}

func (x *reqCtx) attrsFunc() storage.AttrsFunc {
	res := x.res
	return func(o *storage.Object) (*storage.Attrs, error) {
		obj, err := registry.DecodeStored(res, o)
		if err != nil {
			return nil, err
		}
		m, _ := meta.Accessor(obj)
		return &storage.Attrs{Labels: labels.Set(m.GetLabels()), Fields: resources.FieldSet(obj, res.Namespaced)}, nil
	}
}

func (x *reqCtx) list() error {
	out := negotiate(x.r.Header.Get("Accept"))
	if out == outNotAcceptable {
		return notAcceptable()
	}
	pred, err := x.predicate()
	if err != nil {
		return err
	}
	opts := memory.ListOptions{Namespace: x.ri.Namespace, Pred: pred}
	if l := x.param("limit"); l != "" {
		n, err := strconv.ParseInt(l, 10, 64)
		if err != nil || n < 0 {
			return apierrors.NewBadRequest("invalid limit")
		}
		opts.Limit = n
	}
	if c := x.param("continue"); c != "" {
		raw, err := base64.RawURLEncoding.DecodeString(c)
		var tok continueToken
		if err == nil {
			err = json.Unmarshal(raw, &tok)
		}
		if err != nil || tok.V != "meta.k8s.io/v1" {
			return apierrors.NewBadRequest("continue key is not valid")
		}
		if x.store().ContinueExpired(tok.RV) {
			return apierrors.NewResourceExpired("The provided continue parameter is too old to display a consistent list result. You can start a new list without the continue parameter.")
		}
		opts.After = tok.Start
	}
	lr, err := x.store().List(x.res.ID, opts)
	if err != nil {
		return registry.MapError(x.res, "", err)
	}
	rv := strconv.FormatUint(lr.RV, 10)
	cont := ""
	if lr.Next != "" {
		b, _ := json.Marshal(continueToken{V: "meta.k8s.io/v1", RV: lr.RV, Start: lr.Next})
		cont = base64.RawURLEncoding.EncodeToString(b)
	}
	switch out {
	case outTable:
		t, err := x.s.table(x.res, lr.Items, rv, x.param("includeObject"))
		if err != nil {
			return err
		}
		t.Continue = cont
		writeJSON(x.w, http.StatusOK, t)
		return nil
	case outPartialMetadata:
		return x.writePartialList(lr, rv, cont)
	}
	var buf bytes.Buffer
	size := 128
	for _, o := range lr.Items {
		size += o.Size() + 1
	}
	buf.Grow(size)
	fmt.Fprintf(&buf, `{"kind":%q,"apiVersion":%q,"metadata":{"resourceVersion":%q`, x.res.ListKind, x.res.GVR.GroupVersion().String(), rv)
	if cont != "" {
		fmt.Fprintf(&buf, `,"continue":%q`, cont)
		if lr.Remaining > 0 {
			fmt.Fprintf(&buf, `,"remainingItemCount":%d`, lr.Remaining)
		}
	}
	buf.WriteString(`},"items":[`)
	for i, o := range lr.Items {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(o.AppendBytes(buf.AvailableBuffer()))
	}
	buf.WriteString("]}")
	writeRaw(x.w, http.StatusOK, mimeJSON, buf.Bytes())
	return nil
}

func (x *reqCtx) writePartialList(lr memory.ListResult, rv, cont string) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, `{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","metadata":{"resourceVersion":%q`, rv)
	if cont != "" {
		fmt.Fprintf(&buf, `,"continue":%q`, cont)
	}
	buf.WriteString(`},"items":[`)
	for i, o := range lr.Items {
		if i > 0 {
			buf.WriteByte(',')
		}
		b, err := partialMetadata(o)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	buf.WriteString("]}")
	writeRaw(x.w, http.StatusOK, mimeJSON, buf.Bytes())
	return nil
}

func partialMetadata(o *storage.Object) ([]byte, error) {
	var v struct {
		Metadata json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(o.Bytes(), &v); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(v.Metadata)+80)
	out = append(out, `{"kind":"PartialObjectMetadata","apiVersion":"meta.k8s.io/v1","metadata":`...)
	out = append(out, v.Metadata...)
	out = append(out, '}')
	return out, nil
}

// ---- request bodies ----

func (x *reqCtx) body() ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(x.r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	if len(b) > maxBodyBytes {
		return nil, apierrors.NewRequestEntityTooLargeError("limit is 3145728")
	}
	ct, _, _ := mime.ParseMediaType(x.r.Header.Get("Content-Type"))
	if strings.Contains(ct, "yaml") {
		j, err := yaml.YAMLToJSON(b)
		if err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		return j, nil
	}
	if ct == "application/vnd.kubernetes.protobuf" {
		// Typed clients (kubectl, client-go) may send protobuf; convert to JSON once.
		obj, _, err := protoSerializer.Decode(b, nil, nil)
		if err != nil {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("unable to decode protobuf body: %v", err))
		}
		j, err := json.Marshal(obj)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		return j, nil
	}
	if strings.Contains(ct, "protobuf") || strings.Contains(ct, "cbor") {
		return nil, unsupportedMediaType(ct)
	}
	return b, nil
}

// decodeBody decodes a request body into a typed object honoring fieldValidation.
func (x *reqCtx) decodeBody(res *resources.Resource, data []byte) (runtime.Object, error) {
	mode := x.param("fieldValidation")
	if mode == "" {
		mode = "Warn"
	}
	strict := mode != "Ignore"
	obj, strictErrs, err := registry.Decode(res, data, strict)
	if err != nil {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("the object provided is unrecognized: %v", err))
	}
	gvk := obj.GetObjectKind().GroupVersionKind()
	if gvk.Kind != "" && gvk.Kind != res.GVK.Kind {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("the kind in the data (%s) does not match the expected kind (%s)", gvk.Kind, res.GVK.Kind))
	}
	if gvk.Version != "" && gvk.GroupVersion() != res.GVK.GroupVersion() {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("the API version in the data (%s) does not match the expected API version (%s)", gvk.GroupVersion(), res.GVK.GroupVersion()))
	}
	var unknown []string
	for _, e := range strictErrs {
		unknown = append(unknown, e.Error())
	}
	if u, ok := obj.(*unstructured.Unstructured); ok && res.Custom {
		// Custom resources: fields the CRD schema does not declare are pruned (and defaults
		// applied) like kube-apiserver's decoder does.
		for _, p := range x.s.Registry.PruneUnknown(x.store(), res, u) {
			unknown = append(unknown, fmt.Sprintf("unknown field %q", p))
		}
	}
	if len(unknown) > 0 {
		switch mode {
		case "Strict":
			return nil, apierrors.NewBadRequest(fmt.Sprintf("%s in version %q cannot be handled as a %s: strict decoding error: %s",
				res.GVK.Kind, res.GVK.Version, res.GVK.Kind, strings.Join(unknown, ", ")))
		case "Warn":
			for _, msg := range unknown {
				x.w.Header().Add("Warning", fmt.Sprintf("299 - %q", msg))
			}
		}
	}
	return obj, nil
}

func (x *reqCtx) checkNamespace(obj runtime.Object) error {
	m, err := meta.Accessor(obj)
	if err != nil {
		return apierrors.NewBadRequest(err.Error())
	}
	if x.res.Namespaced {
		if m.GetNamespace() == "" {
			m.SetNamespace(x.ri.Namespace)
		} else if m.GetNamespace() != x.ri.Namespace {
			return apierrors.NewBadRequest("the namespace of the provided object does not match the namespace sent on the request")
		}
	}
	return nil
}

// ---- writes ----

func (x *reqCtx) create() error {
	switch x.ri.Subresource {
	case "binding":
		return x.bind()
	case "eviction":
		return x.evict()
	case "token":
		return x.tokenRequest()
	case "":
	default:
		return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "POST")
	}
	if x.ri.Name != "" {
		return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "POST")
	}
	data, err := x.body()
	if err != nil {
		return err
	}
	obj, err := x.decodeBody(x.res, data)
	if err != nil {
		return err
	}
	if err := x.checkNamespace(obj); err != nil {
		return err
	}
	if csr, ok := obj.(*certificatesv1.CertificateSigningRequest); ok {
		// kube-apiserver records the requesting user and ignores the client's values.
		u := x.s.userFor(x.c, bearer(x.r))
		csr.Spec.Username, csr.Spec.UID, csr.Spec.Groups, csr.Spec.Extra = u.Name, u.UID, u.Groups, nil
	}
	o, err := x.s.Registry.Create(x.store(), x.res, obj, registry.WriteOptions{DryRun: x.dryRun(), FieldManager: x.manager()})
	if err != nil {
		return err
	}
	return x.writeObject(http.StatusCreated, o)
}

func (x *reqCtx) update() error {
	data, err := x.body()
	if err != nil {
		return err
	}
	switch x.ri.Subresource {
	case "scale":
		sc := &autoscalingv1.Scale{}
		if err := json.Unmarshal(data, sc); err != nil {
			return apierrors.NewBadRequest(err.Error())
		}
		return x.updateScale(sc)
	case "", "status", "finalize", "approval":
	default:
		return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "PUT")
	}
	obj, err := x.decodeBody(x.res, data)
	if err != nil {
		return err
	}
	if err := x.checkNamespace(obj); err != nil {
		return err
	}
	m, _ := meta.Accessor(obj)
	if m.GetName() != x.ri.Name {
		return apierrors.NewBadRequest(fmt.Sprintf("the name of the object (%s) does not match the name on the URL (%s)", m.GetName(), x.ri.Name))
	}
	o, err := x.s.Registry.Update(x.store(), x.res, obj, registry.WriteOptions{DryRun: x.dryRun(), Subresource: x.ri.Subresource, FieldManager: x.manager()})
	if err != nil {
		return err
	}
	return x.writeObject(http.StatusOK, o)
}

func (x *reqCtx) patch() error {
	patch, err := x.body()
	if err != nil {
		return err
	}
	ct, _, _ := mime.ParseMediaType(x.r.Header.Get("Content-Type"))
	pt := types.PatchType(ct)
	if pt == types.StrategicMergePatchType && x.res.Unstructured {
		return apierrors.NewGenericServerResponse(http.StatusUnsupportedMediaType, "patch", x.res.GVR.GroupResource(), x.ri.Name,
			"the body of the request was in an unknown format - accepted media types include: application/json-patch+json, application/merge-patch+json, application/apply-patch+yaml", 0, false)
	}
	switch pt {
	case types.JSONPatchType, types.MergePatchType, types.StrategicMergePatchType:
	case types.ApplyYAMLPatchType:
		return x.apply(patch)
	case types.ApplyCBORPatchType:
		return unsupportedMediaType(ct)
	default:
		return unsupportedMediaType(ct)
	}
	if x.ri.Subresource == "scale" {
		return x.patchScale(pt, patch)
	}
	if x.ri.Subresource != "" && x.ri.Subresource != "status" && x.ri.Subresource != "approval" {
		return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "PATCH")
	}
	opts := registry.WriteOptions{DryRun: x.dryRun(), Subresource: x.ri.Subresource, FieldManager: x.manager()}
	o, err := x.s.Registry.GuaranteedUpdate(x.store(), x.res, x.ri.Namespace, x.ri.Name, opts, func(cur runtime.Object) (runtime.Object, error) {
		cur.GetObjectKind().SetGroupVersionKind(x.res.GVK)
		orig, err := json.Marshal(cur)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		patched, err := applyPatch(pt, orig, patch, x.res.New())
		if err != nil {
			return nil, err
		}
		obj, err := x.decodeBody(x.res, patched)
		if err != nil {
			return nil, err
		}
		if m, err := meta.Accessor(obj); err == nil {
			if m.GetName() != x.ri.Name {
				return nil, apierrors.NewBadRequest("the name of the object does not match the name on the URL")
			}
			if x.res.Namespaced && m.GetNamespace() != x.ri.Namespace {
				return nil, apierrors.NewBadRequest("the namespace of the provided object does not match the namespace sent on the request")
			}
		}
		return obj, nil
	})
	if err != nil {
		return err
	}
	return x.writeObject(http.StatusOK, o)
}

// manager returns the field manager name of a request (fieldManager parameter or the
// user-agent product, as kube-apiserver does).
func (x *reqCtx) manager() string {
	if m := x.param("fieldManager"); m != "" {
		return m
	}
	ua := x.r.UserAgent()
	if i := strings.IndexByte(ua, '/'); i > 0 {
		ua = ua[:i]
	}
	return ua
}

// apply implements server-side apply (PATCH application/apply-patch+yaml).
func (x *reqCtx) apply(body []byte) error {
	if x.ri.Subresource != "" {
		return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "server-side apply on subresources")
	}
	if x.param("fieldManager") == "" {
		return apierrors.NewInvalid(schema.GroupKind{Group: "meta.k8s.io", Kind: "PatchOptions"}, "",
			field.ErrorList{field.Required(field.NewPath("fieldManager"), "is required for apply patch")})
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(body); err != nil {
		return apierrors.NewBadRequest(fmt.Sprintf("error decoding apply configuration: %v", err))
	}
	if gvk := u.GroupVersionKind(); gvk != x.res.GVK {
		return apierrors.NewBadRequest(fmt.Sprintf("apply configuration kind %s does not match %s", gvk, x.res.GVK))
	}
	if u.GetName() != x.ri.Name {
		return apierrors.NewBadRequest("the name of the object does not match the name on the URL")
	}
	if x.res.Custom {
		if err := x.s.Registry.UnknownApplyFields(x.store(), x.res, u); err != nil {
			return err
		}
	}
	if x.res.Namespaced {
		if u.GetNamespace() == "" {
			u.SetNamespace(x.ri.Namespace)
		} else if u.GetNamespace() != x.ri.Namespace {
			return apierrors.NewBadRequest("the namespace of the provided object does not match the namespace sent on the request")
		}
	}
	if x.param("fieldValidation") == "Strict" {
		if _, errs, err := registry.Decode(x.res, body, true); err == nil && len(errs) > 0 {
			return apierrors.NewBadRequest(fmt.Sprintf("strict decoding error: %v", errs[0]))
		}
	}
	o, created, err := x.s.Registry.Apply(x.store(), x.res, x.ri.Namespace, x.ri.Name, u,
		registry.ApplyOptions{Manager: x.param("fieldManager"), Force: x.param("force") == "true", DryRun: x.dryRun()})
	if err != nil {
		return err
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	return x.writeObject(code, o)
}

func applyPatch(pt types.PatchType, orig, patch []byte, schemaObj runtime.Object) ([]byte, error) {
	switch pt {
	case types.JSONPatchType:
		p, err := jsonpatch.DecodePatch(patch)
		if err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		out, err := p.Apply(orig)
		if err != nil {
			return nil, apierrors.NewGenericServerResponse(http.StatusUnprocessableEntity, "patch", schema.GroupResource{}, "", err.Error(), 0, false)
		}
		return out, nil
	case types.MergePatchType:
		out, err := jsonpatch.MergePatch(orig, patch)
		if err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		return out, nil
	case types.StrategicMergePatchType:
		out, err := strategicpatch.StrategicMergePatch(orig, patch, schemaObj)
		if err != nil {
			return nil, apierrors.NewBadRequest(err.Error())
		}
		return out, nil
	}
	return nil, unsupportedMediaType(string(pt))
}

// ---- scale subresource ----

func (x *reqCtx) toScale(o *storage.Object) (*autoscalingv1.Scale, error) {
	obj, err := registry.DecodeStored(x.res, o)
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	m, _ := meta.Accessor(obj)
	v := reflect.ValueOf(obj).Elem()
	spec, status := v.FieldByName("Spec"), v.FieldByName("Status")
	sc := &autoscalingv1.Scale{
		TypeMeta: metav1.TypeMeta{Kind: "Scale", APIVersion: "autoscaling/v1"},
		ObjectMeta: metav1.ObjectMeta{Name: m.GetName(), Namespace: m.GetNamespace(), UID: m.GetUID(),
			ResourceVersion: strconv.FormatUint(o.RV, 10), CreationTimestamp: m.GetCreationTimestamp()},
	}
	if r := spec.FieldByName("Replicas"); r.IsValid() && !r.IsNil() {
		sc.Spec.Replicas = int32(r.Elem().Int())
	}
	if r := status.FieldByName("Replicas"); r.IsValid() {
		sc.Status.Replicas = int32(r.Int())
	}
	if sel := spec.FieldByName("Selector"); sel.IsValid() && !sel.IsNil() {
		switch s := sel.Interface().(type) {
		case *metav1.LabelSelector:
			if ls, err := metav1.LabelSelectorAsSelector(s); err == nil {
				sc.Status.Selector = ls.String()
			}
		case map[string]string: // ReplicationController
			sc.Status.Selector = labels.SelectorFromSet(s).String()
		}
	}
	return sc, nil
}

func (x *reqCtx) setReplicas(precondRV string, replicas int32) (*storage.Object, error) {
	if replicas < 0 {
		return nil, apierrors.NewInvalid(schema.GroupKind{Group: "autoscaling", Kind: "Scale"}, x.ri.Name, nil)
	}
	return x.s.Registry.GuaranteedUpdate(x.store(), x.res, x.ri.Namespace, x.ri.Name, registry.WriteOptions{DryRun: x.dryRun()}, func(cur runtime.Object) (runtime.Object, error) {
		m, _ := meta.Accessor(cur)
		if precondRV != "" {
			m.SetResourceVersion(precondRV)
		}
		r := reflect.ValueOf(cur).Elem().FieldByName("Spec").FieldByName("Replicas")
		v := replicas
		r.Set(reflect.ValueOf(&v))
		return cur, nil
	})
}

func (x *reqCtx) updateScale(sc *autoscalingv1.Scale) error {
	o, err := x.setReplicas(sc.ResourceVersion, sc.Spec.Replicas)
	if err != nil {
		return err
	}
	out, err := x.toScale(o)
	if err != nil {
		return err
	}
	writeJSON(x.w, http.StatusOK, out)
	return nil
}

func (x *reqCtx) patchScale(pt types.PatchType, patch []byte) error {
	o, err := x.s.Registry.Get(x.store(), x.res, x.ri.Namespace, x.ri.Name)
	if err != nil {
		return err
	}
	cur, err := x.toScale(o)
	if err != nil {
		return err
	}
	orig, _ := json.Marshal(cur)
	patched, err := applyPatch(pt, orig, patch, &autoscalingv1.Scale{})
	if err != nil {
		return err
	}
	sc := &autoscalingv1.Scale{}
	if err := json.Unmarshal(patched, sc); err != nil {
		return apierrors.NewBadRequest(err.Error())
	}
	rv := sc.ResourceVersion
	if rv == cur.ResourceVersion {
		rv = "" // the patch did not carry a precondition
	}
	return x.updateScale(&autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{ResourceVersion: rv}, Spec: sc.Spec})
}

// ---- pod subresources ----

func (x *reqCtx) bind() error {
	data, err := x.body()
	if err != nil {
		return err
	}
	b := &corev1.Binding{}
	if err := json.Unmarshal(data, b); err != nil {
		return apierrors.NewBadRequest(err.Error())
	}
	if b.Target.Name == "" {
		return apierrors.NewBadRequest("binding target name is required")
	}
	_, err = x.s.Registry.GuaranteedUpdate(x.store(), x.res, x.ri.Namespace, x.ri.Name, registry.WriteOptions{DryRun: x.dryRun()}, func(cur runtime.Object) (runtime.Object, error) {
		pod := cur.(*corev1.Pod)
		if pod.Spec.NodeName != "" {
			return nil, apierrors.NewConflict(x.res.GVR.GroupResource(), pod.Name, fmt.Errorf("pod %s is already assigned to node %q", pod.Name, pod.Spec.NodeName))
		}
		if pod.DeletionTimestamp != nil {
			return nil, apierrors.NewConflict(x.res.GVR.GroupResource(), pod.Name, fmt.Errorf("pod %s is being deleted, cannot be assigned to a host", pod.Name))
		}
		pod.Spec.NodeName = b.Target.Name
		return pod, nil
	})
	if err != nil {
		return err
	}
	writeJSON(x.w, http.StatusCreated, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess, Code: http.StatusCreated})
	return nil
}

func (x *reqCtx) evict() error {
	data, err := x.body()
	if err != nil {
		return err
	}
	ev := &policyv1.Eviction{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, ev); err != nil {
			return apierrors.NewBadRequest(err.Error())
		}
	}
	opts := registry.DeleteOptions{DryRun: x.dryRun()}
	if ev.DeleteOptions != nil {
		opts.GracePeriod = ev.DeleteOptions.GracePeriodSeconds
		opts.Preconditions = ev.DeleteOptions.Preconditions
	}
	if _, _, err := x.s.Registry.Delete(x.store(), x.res, x.ri.Namespace, x.ri.Name, opts); err != nil {
		return err
	}
	writeJSON(x.w, http.StatusCreated, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess, Code: http.StatusCreated})
	return nil
}

// ---- deletes ----

func (x *reqCtx) deleteOptions() (registry.DeleteOptions, error) {
	do := &metav1.DeleteOptions{}
	data, err := x.body()
	if err != nil {
		return registry.DeleteOptions{}, err
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, do); err != nil {
			return registry.DeleteOptions{}, apierrors.NewBadRequest(err.Error())
		}
	}
	if g := x.param("gracePeriodSeconds"); g != "" {
		n, err := strconv.ParseInt(g, 10, 64)
		if err != nil {
			return registry.DeleteOptions{}, apierrors.NewBadRequest("invalid gracePeriodSeconds")
		}
		do.GracePeriodSeconds = &n
	}
	if p := x.param("propagationPolicy"); p != "" {
		pp := metav1.DeletionPropagation(p)
		do.PropagationPolicy = &pp
	}
	if o := x.param("orphanDependents"); o != "" {
		b := o == "true"
		do.OrphanDependents = &b
	}
	if do.OrphanDependents != nil && do.PropagationPolicy == nil {
		pp := metav1.DeletePropagationBackground
		if *do.OrphanDependents {
			pp = metav1.DeletePropagationOrphan
		}
		do.PropagationPolicy = &pp
	}
	if pp := do.PropagationPolicy; pp != nil {
		switch *pp {
		case metav1.DeletePropagationOrphan, metav1.DeletePropagationBackground, metav1.DeletePropagationForeground:
		default:
			return registry.DeleteOptions{}, apierrors.NewInvalid(schema.GroupKind{Group: "meta.k8s.io", Kind: "DeleteOptions"}, "",
				field.ErrorList{field.NotSupported(field.NewPath("propagationPolicy"), *pp, []string{string(metav1.DeletePropagationForeground), string(metav1.DeletePropagationBackground), string(metav1.DeletePropagationOrphan)})})
		}
	}
	dry := x.dryRun()
	for _, v := range do.DryRun {
		if v == "All" {
			dry = true
		}
	}
	return registry.DeleteOptions{DryRun: dry, Preconditions: do.Preconditions, PropagationPolicy: do.PropagationPolicy, GracePeriod: do.GracePeriodSeconds}, nil
}

func (x *reqCtx) delete() error {
	if x.ri.Subresource != "" {
		return apierrors.NewMethodNotSupported(x.res.GVR.GroupResource(), "DELETE")
	}
	opts, err := x.deleteOptions()
	if err != nil {
		return err
	}
	o, deleted, err := x.s.Registry.Delete(x.store(), x.res, x.ri.Namespace, x.ri.Name, opts)
	if err != nil {
		return err
	}
	if !deleted {
		return x.writeObject(http.StatusOK, o)
	}
	writeJSON(x.w, http.StatusOK, &metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusSuccess,
		Details:  &metav1.StatusDetails{Name: x.ri.Name, Group: x.res.GVR.Group, Kind: x.res.GVR.Resource, UID: o.UID},
	})
	return nil
}

func (x *reqCtx) deleteCollection() error {
	opts, err := x.deleteOptions()
	if err != nil {
		return err
	}
	pred, err := x.predicate()
	if err != nil {
		return err
	}
	lr, err := x.store().List(x.res.ID, memory.ListOptions{Namespace: x.ri.Namespace, Pred: pred})
	if err != nil {
		return registry.MapError(x.res, "", err)
	}
	for _, o := range lr.Items {
		if _, _, err := x.s.Registry.Delete(x.store(), x.res, o.Namespace, o.Name, opts); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	writeJSON(x.w, http.StatusOK, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess})
	return nil
}
