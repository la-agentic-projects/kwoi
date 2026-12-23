package cluster

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// ServiceAccount tokens (TokenRequest, ADR 0024) are stateless JWTs signed with HMAC-SHA256.
// The key is derived from the cluster's bearer token, so tokens are bound to one cluster, survive
// restarts with persistence and are invalidated by token rotation. Nothing is stored per token.

// DefaultTokenAudience is the audience kube-apiserver uses when a TokenRequest names none (as
// in kind); the simulated API accepts only tokens for it, like kube-apiserver's --api-audiences.
const DefaultTokenAudience = "https://kubernetes.default.svc.cluster.local"

// ObjectRef names an object a token refers to.
type ObjectRef struct {
	Name string `json:"name"`
	UID  string `json:"uid"`
}

// KubernetesClaims is the "kubernetes.io" claim of a ServiceAccount token.
type KubernetesClaims struct {
	Namespace      string     `json:"namespace"`
	Node           *ObjectRef `json:"node,omitempty"`
	Pod            *ObjectRef `json:"pod,omitempty"`
	Secret         *ObjectRef `json:"secret,omitempty"`
	ServiceAccount ObjectRef  `json:"serviceaccount"`
}

// TokenClaims are the claims of a ServiceAccount token, as kube-apiserver issues them plus the
// UID of the simulated cluster.
type TokenClaims struct {
	Audiences  []string         `json:"aud"`
	Expiry     int64            `json:"exp"`
	IssuedAt   int64            `json:"iat"`
	Issuer     string           `json:"iss"`
	ID         string           `json:"jti"`
	Kubernetes KubernetesClaims `json:"kubernetes.io"`
	NotBefore  int64            `json:"nbf"`
	Subject    string           `json:"sub"`
	Cluster    string           `json:"kwoi.dev/cluster"`
}

const tokenHeader = `{"alg":"HS256","kid":"kwoi","typ":"JWT"}`

var encodedTokenHeader = base64.RawURLEncoding.EncodeToString([]byte(tokenHeader))

func (c *Cluster) tokenKey() []byte {
	c.mu.RLock()
	t := c.token
	c.mu.RUnlock()
	m := hmac.New(sha256.New, []byte(t))
	m.Write([]byte("kwoi serviceaccount token signing key"))
	return m.Sum(nil)
}

// SignServiceAccountToken returns a token for the claims; Cluster and Issuer are set here.
func (c *Cluster) SignServiceAccountToken(cl TokenClaims) string {
	cl.Cluster, cl.Issuer = c.UID, DefaultTokenAudience
	payload, _ := json.Marshal(cl)
	s := encodedTokenHeader + "." + base64.RawURLEncoding.EncodeToString(payload)
	m := hmac.New(sha256.New, c.tokenKey())
	m.Write([]byte(s))
	return s + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// VerifyServiceAccountToken checks signature, cluster, audience and validity period. Whether the
// ServiceAccount (and a bound object) still exists is checked by the caller.
func (c *Cluster) VerifyServiceAccountToken(token string, now time.Time) (*TokenClaims, bool) {
	h, rest, ok := strings.Cut(token, ".")
	if !ok || h != encodedTokenHeader {
		return nil, false
	}
	p, sig, ok := strings.Cut(rest, ".")
	if !ok {
		return nil, false
	}
	want := hmac.New(sha256.New, c.tokenKey())
	want.Write([]byte(token[:len(h)+1+len(p)]))
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, want.Sum(nil)) {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return nil, false
	}
	var cl TokenClaims
	if json.Unmarshal(payload, &cl) != nil || cl.Cluster != c.UID {
		return nil, false
	}
	if t := now.Unix(); t >= cl.Expiry || t < cl.NotBefore {
		return nil, false
	}
	for _, a := range cl.Audiences {
		if a == DefaultTokenAudience {
			return &cl, true
		}
	}
	return nil, false
}

// IsServiceAccountToken reports whether a bearer token has the form of a ServiceAccount token
// (cheap pre-check before signature verification).
func IsServiceAccountToken(token string) bool {
	return strings.HasPrefix(token, encodedTokenHeader+".")
}
