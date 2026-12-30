package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"kwoi.dev/kwoi/internal/cluster"
)

// TokenRequest (serviceaccounts/token, ADR 0024): stateless signed tokens, accepted by the
// cluster that issued them while the ServiceAccount (and a bound object) exists.

const (
	defaultTokenSeconds = 3600
	minTokenSeconds     = 600
	maxTokenSeconds     = 1 << 32
)

var (
	gvrServiceAccounts = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
	tokenBindable      = map[string]schema.GroupVersionResource{
		"Pod":    {Version: "v1", Resource: "pods"},
		"Secret": {Version: "v1", Resource: "secrets"},
		"Node":   {Version: "v1", Resource: "nodes"},
	}
)

func (x *reqCtx) tokenRequest() error {
	data, err := x.body()
	if err != nil {
		return err
	}
	tr := &authnv1.TokenRequest{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, tr); err != nil {
			return apierrors.NewBadRequest(err.Error())
		}
	}
	if tr.Spec.ExpirationSeconds == nil {
		s := int64(defaultTokenSeconds)
		tr.Spec.ExpirationSeconds = &s
	}
	if s := *tr.Spec.ExpirationSeconds; s < minTokenSeconds || s > maxTokenSeconds {
		msg := "may not specify a duration less than 10 minutes"
		if s > maxTokenSeconds {
			msg = "may not specify a duration larger than 2^32 seconds"
		}
		return apierrors.NewInvalid(schema.GroupKind{Group: "authentication.k8s.io", Kind: "TokenRequest"}, "",
			field.ErrorList{field.Invalid(field.NewPath("spec", "expirationSeconds"), s, msg)})
	}
	if len(tr.Spec.Audiences) == 0 {
		tr.Spec.Audiences = []string{cluster.DefaultTokenAudience}
	}
	sa, err := x.s.Registry.Get(x.store(), x.res, x.ri.Namespace, x.ri.Name)
	if err != nil {
		return err
	}
	now := time.Now()
	exp := now.Add(time.Duration(*tr.Spec.ExpirationSeconds) * time.Second)
	cl := cluster.TokenClaims{
		Audiences: tr.Spec.Audiences, IssuedAt: now.Unix(), NotBefore: now.Unix(), Expiry: exp.Unix(),
		ID: string(uuid.NewUUID()), Subject: "system:serviceaccount:" + x.ri.Namespace + ":" + x.ri.Name,
		Kubernetes: cluster.KubernetesClaims{Namespace: x.ri.Namespace,
			ServiceAccount: cluster.ObjectRef{Name: sa.Name, UID: string(sa.UID)}},
	}
	if ref := tr.Spec.BoundObjectRef; ref != nil {
		if err := x.bindToken(ref, &cl.Kubernetes); err != nil {
			return err
		}
	}
	// dryRun issues a token as well (as kube-apiserver does): nothing is stored either way.
	tr.TypeMeta = metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest"}
	tr.ObjectMeta = metav1.ObjectMeta{Name: sa.Name, Namespace: sa.Namespace, UID: sa.UID, CreationTimestamp: metav1.NewTime(now)}
	tr.Status = authnv1.TokenRequestStatus{Token: x.c.SignServiceAccountToken(cl), ExpirationTimestamp: metav1.NewTime(exp)}
	writeJSON(x.w, http.StatusCreated, tr)
	return nil
}

// bindToken checks the bound object (Pod or Secret in the ServiceAccount's namespace, or a Node)
// and records it in the claims; the token is valid only while it exists.
func (x *reqCtx) bindToken(ref *authnv1.BoundObjectReference, k *cluster.KubernetesClaims) error {
	gvk := schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
	gvr, ok := tokenBindable[gvk.Kind]
	if !ok || gvk.Group != "" {
		return apierrors.NewBadRequest(fmt.Sprintf("cannot bind token to object of type %s", gvk.String()))
	}
	res, ok := x.c.Resources().ByGVR(gvr)
	if !ok {
		return apierrors.NewInternalError(fmt.Errorf("%s not served", gvr.Resource))
	}
	ns := x.ri.Namespace
	if !res.Namespaced {
		ns = ""
	}
	o, err := x.s.Registry.Get(x.store(), res, ns, ref.Name)
	if err != nil {
		return err
	}
	if ref.UID != "" && ref.UID != o.UID {
		return apierrors.NewConflict(schema.GroupResource{Resource: gvk.Kind}, ref.Name, fmt.Errorf(
			"the UID in the bound object reference (%s) does not match the UID in record. The object might have been deleted and then recreated", ref.UID))
	}
	r := &cluster.ObjectRef{Name: o.Name, UID: string(o.UID)}
	switch gvk.Kind {
	case "Pod":
		k.Pod = r
	case "Secret":
		k.Secret = r
	case "Node":
		k.Node = r
	}
	return nil
}

// authenticate accepts the cluster's bearer token or a valid ServiceAccount token of the cluster.
func (s *Server) authenticate(c *cluster.Cluster, token string) bool {
	if c.Authenticate(token) {
		return true
	}
	if !cluster.IsServiceAccountToken(token) {
		return false
	}
	cl, ok := c.VerifyServiceAccountToken(token, time.Now())
	if !ok {
		return false
	}
	k := cl.Kubernetes
	if !objectExists(c, gvrServiceAccounts, k.Namespace, k.ServiceAccount) {
		return false
	}
	for kind, ref := range map[string]*cluster.ObjectRef{"Pod": k.Pod, "Secret": k.Secret, "Node": k.Node} {
		ns := k.Namespace
		if kind == "Node" {
			ns = ""
		}
		if ref != nil && !objectExists(c, tokenBindable[kind], ns, *ref) {
			return false
		}
	}
	return true
}

func objectExists(c *cluster.Cluster, gvr schema.GroupVersionResource, ns string, ref cluster.ObjectRef) bool {
	res, ok := c.Resources().ByGVR(gvr)
	if !ok {
		return false
	}
	o, err := c.Store.Get(res.ID, ns, ref.Name)
	return err == nil && o != nil && string(o.UID) == ref.UID && !o.Terminating()
}

// userInfo is the authenticated user of a request: the cluster's bearer token is the cluster
// administrator (like kind's kubernetes-admin), a ServiceAccount token its ServiceAccount.
type userInfo struct {
	Name, UID string
	Groups    []string
}

const adminUser = "kwoi-admin"

func (s *Server) userFor(c *cluster.Cluster, token string) userInfo {
	if cluster.IsServiceAccountToken(token) {
		if cl, ok := c.VerifyServiceAccountToken(token, time.Now()); ok {
			k := cl.Kubernetes
			return userInfo{
				Name:   "system:serviceaccount:" + k.Namespace + ":" + k.ServiceAccount.Name,
				UID:    k.ServiceAccount.UID,
				Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + k.Namespace, "system:authenticated"},
			}
		}
	}
	return userInfo{Name: adminUser, Groups: []string{"system:masters", "system:authenticated"}}
}
