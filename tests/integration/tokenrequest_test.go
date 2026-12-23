package integration

import (
	"context"
	"strings"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// TestTokenRequest: ServiceAccount tokens from serviceaccounts/token authenticate against the
// issuing cluster only, while the ServiceAccount (and a bound object) exists (ADR 0024).
func TestTokenRequest(t *testing.T) {
	ctx := context.Background()
	c, rc := newCluster(t, 0)
	_, rcOther := newCluster(t, 0)
	cs, _ := clients(t, rc)

	if _, err := cs.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "deployer"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	tr, err := cs.CoreV1().ServiceAccounts("default").CreateToken(ctx, "deployer", &authnv1.TokenRequest{}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if tr.Status.Token == "" || tr.Spec.ExpirationSeconds == nil || *tr.Spec.ExpirationSeconds != 3600 ||
		len(tr.Spec.Audiences) != 1 || tr.Name != "deployer" {
		t.Fatalf("unexpected TokenRequest: %+v", tr)
	}
	withToken := func(base *rest.Config, token string) *kubernetes.Clientset {
		cfg := rest.CopyConfig(base)
		cfg.BearerToken = token
		cl, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return cl
	}
	sa := withToken(rc, tr.Status.Token)
	if _, err := sa.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); err != nil {
		t.Fatalf("ServiceAccount token rejected: %v", err)
	}
	if _, err := withToken(rcOther, tr.Status.Token).CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); !apierrors.IsUnauthorized(err) {
		t.Fatalf("token of cluster %s accepted by another cluster: %v", c.Name, err)
	}

	// Errors as kube-apiserver (compared with kind in tests/compatibility).
	short := int64(60)
	if _, err := cs.CoreV1().ServiceAccounts("default").CreateToken(ctx, "deployer", &authnv1.TokenRequest{Spec: authnv1.TokenRequestSpec{ExpirationSeconds: &short}}, metav1.CreateOptions{}); !apierrors.IsInvalid(err) {
		t.Errorf("expirationSeconds 60: want Invalid, got %v", err)
	}
	if _, err := cs.CoreV1().ServiceAccounts("default").CreateToken(ctx, "missing", &authnv1.TokenRequest{}, metav1.CreateOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("missing ServiceAccount: want NotFound, got %v", err)
	}

	// Token bound to a Secret: invalid once the Secret is deleted.
	if _, err := cs.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "binding"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	bound, err := cs.CoreV1().ServiceAccounts("default").CreateToken(ctx, "deployer", &authnv1.TokenRequest{Spec: authnv1.TokenRequestSpec{
		BoundObjectRef: &authnv1.BoundObjectReference{Kind: "Secret", APIVersion: "v1", Name: "binding"}}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bsa := withToken(rc, bound.Status.Token)
	if _, err := bsa.CoreV1().Namespaces().Get(ctx, "default", metav1.GetOptions{}); err != nil {
		t.Fatalf("bound token rejected: %v", err)
	}
	if err := cs.CoreV1().Secrets("default").Delete(ctx, "binding", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := bsa.CoreV1().Namespaces().Get(ctx, "default", metav1.GetOptions{}); !apierrors.IsUnauthorized(err) {
		t.Errorf("token bound to a deleted Secret accepted: %v", err)
	}

	// Deleting the ServiceAccount invalidates its tokens, also after re-creating it (new UID).
	if err := cs.CoreV1().ServiceAccounts("default").Delete(ctx, "deployer", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "deployer"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := sa.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{}); !apierrors.IsUnauthorized(err) {
		t.Errorf("token of a deleted ServiceAccount accepted: %v", err)
	}

	// kubectl create token works and its token authenticates.
	out, err := kubectl(t, c, "create", "token", "deployer", "-n", "default")
	if err != nil {
		t.Fatalf("kubectl create token: %v: %s", err, out)
	}
	if _, err := withToken(rc, strings.TrimSpace(out)).CoreV1().Pods("default").List(ctx, metav1.ListOptions{}); err != nil {
		t.Errorf("token from kubectl create token rejected: %v", err)
	}
}
