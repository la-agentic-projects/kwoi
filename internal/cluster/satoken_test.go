package cluster

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestServiceAccountToken(t *testing.T) {
	r := testRegistry(t)
	a, err := r.Create("a", r.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Create("b", r.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claims := func(aud ...string) TokenClaims {
		return TokenClaims{Audiences: aud, IssuedAt: now.Unix(), NotBefore: now.Unix(), Expiry: now.Add(time.Hour).Unix(),
			Subject:    "system:serviceaccount:ns:sa",
			Kubernetes: KubernetesClaims{Namespace: "ns", ServiceAccount: ObjectRef{Name: "sa", UID: "u1"}}}
	}
	tok := a.SignServiceAccountToken(claims(DefaultTokenAudience))
	if !IsServiceAccountToken(tok) || IsServiceAccountToken(a.Token()) {
		t.Fatal("IsServiceAccountToken misclassifies tokens")
	}
	cl, ok := a.VerifyServiceAccountToken(tok, now)
	if !ok || cl.Kubernetes.ServiceAccount.UID != "u1" || cl.Cluster != a.UID || cl.Issuer != DefaultTokenAudience {
		t.Fatalf("valid token rejected or claims wrong: %v %+v", ok, cl)
	}
	if a.Authenticate(tok) {
		t.Fatal("ServiceAccount token accepted as cluster token")
	}

	parts := strings.Split(tok, ".")
	forged := strings.Replace(string(mustDecode(t, parts[1])), `"sa"`, `"sb"`, 1)
	cases := map[string]struct {
		c     *Cluster
		token string
		at    time.Time
	}{
		"other cluster":   {b, tok, now},
		"expired":         {a, tok, now.Add(time.Hour)},
		"not yet valid":   {a, tok, now.Add(-time.Minute)},
		"other audience":  {a, a.SignServiceAccountToken(claims("vault")), now},
		"tampered claims": {a, parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(forged)) + "." + parts[2], now},
		"no signature":    {a, parts[0] + "." + parts[1] + ".", now},
		"garbage":         {a, "a.b.c", now},
	}
	for name, tc := range cases {
		if _, ok := tc.c.VerifyServiceAccountToken(tc.token, tc.at); ok {
			t.Errorf("%s: token accepted", name)
		}
	}

	if _, err := r.RotateToken("a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.VerifyServiceAccountToken(tok, now); ok {
		t.Error("token still valid after cluster token rotation")
	}
}

func mustDecode(t *testing.T, s string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
