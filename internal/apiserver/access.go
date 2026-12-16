package apiserver

import (
	"encoding/json"
	"io"
	"net/http"

	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// serveAccessReview answers SelfSubjectAccessReview and SelfSubjectRulesReview. KWOI has no
// RBAC: every authenticated cluster identity is allowed everything (ADR 0006). These endpoints
// are not listed in discovery; they exist because kubectl and some controllers call them.
func (s *Server) serveAccessReview(w http.ResponseWriter, r *http.Request, path string) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	switch path {
	case "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
		rev := &authzv1.SelfSubjectAccessReview{}
		if err := json.Unmarshal(body, rev); err != nil {
			writeError(w, apierrors.NewBadRequest(err.Error()))
			return
		}
		rev.APIVersion, rev.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
		rev.Status = authzv1.SubjectAccessReviewStatus{Allowed: true, Reason: "kwoi: no RBAC, all authenticated requests are allowed"}
		writeJSON(w, http.StatusCreated, rev)
	case "/apis/authorization.k8s.io/v1/selfsubjectrulesreviews":
		rev := &authzv1.SelfSubjectRulesReview{}
		if err := json.Unmarshal(body, rev); err != nil {
			writeError(w, apierrors.NewBadRequest(err.Error()))
			return
		}
		rev.APIVersion, rev.Kind = "authorization.k8s.io/v1", "SelfSubjectRulesReview"
		rev.Status = authzv1.SubjectRulesReviewStatus{
			ResourceRules:    []authzv1.ResourceRule{{Verbs: []string{"*"}, APIGroups: []string{"*"}, Resources: []string{"*"}}},
			NonResourceRules: []authzv1.NonResourceRule{{Verbs: []string{"*"}, NonResourceURLs: []string{"*"}}},
		}
		writeJSON(w, http.StatusCreated, rev)
	default:
		writeError(w, notFoundPath())
	}
}

var _ = authnv1.SchemeGroupVersion
