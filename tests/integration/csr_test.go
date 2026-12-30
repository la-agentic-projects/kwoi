package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"strings"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// TestCertificateSigningRequests: CSRs record the requesting user (cluster administrator or
// ServiceAccount), keep their spec on update and can be approved through /approval
// (kubectl certificate approve). No signer issues certificates.
func TestCertificateSigningRequests(t *testing.T) {
	ctx := context.Background()
	c, rc := newCluster(t, 0)
	cs, _ := clients(t, rc)

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "agent"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	req := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	newCSR := func(name string) *certificatesv1.CertificateSigningRequest {
		return &certificatesv1.CertificateSigningRequest{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: certificatesv1.CertificateSigningRequestSpec{
				Request: req, SignerName: "example.com/agents", Username: "spoofed",
				Usages: []certificatesv1.KeyUsage{certificatesv1.UsageClientAuth},
			},
		}
	}

	admin, err := cs.CertificatesV1().CertificateSigningRequests().Create(ctx, newCSR("by-admin"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if admin.Spec.Username != "kwoi-admin" || !contains(admin.Spec.Groups, "system:authenticated") {
		t.Fatalf("admin requestor: %+v", admin.Spec)
	}

	sa, err := cs.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "agent"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := cs.CoreV1().ServiceAccounts("default").CreateToken(ctx, "agent", &authnv1.TokenRequest{}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := rest.CopyConfig(rc)
	cfg.BearerToken, cfg.CertData, cfg.KeyData = tr.Status.Token, nil, nil
	saClient := kubernetes.NewForConfigOrDie(cfg)
	byAgent, err := saClient.CertificatesV1().CertificateSigningRequests().Create(ctx, newCSR("by-agent"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if byAgent.Spec.Username != "system:serviceaccount:default:agent" || byAgent.Spec.UID != string(sa.UID) ||
		!contains(byAgent.Spec.Groups, "system:serviceaccounts:default") {
		t.Fatalf("ServiceAccount requestor: %+v", byAgent.Spec)
	}

	byAgent.Spec.Usages = []certificatesv1.KeyUsage{certificatesv1.UsageServerAuth}
	upd, err := cs.CertificatesV1().CertificateSigningRequests().Update(ctx, byAgent, metav1.UpdateOptions{})
	if err != nil || upd.Spec.Usages[0] != certificatesv1.UsageClientAuth {
		t.Fatalf("spec must be kept on update: %v %+v", err, upd)
	}

	if out, err := kubectl(t, c, "certificate", "approve", "by-agent"); err != nil {
		t.Fatalf("kubectl certificate approve: %v\n%s", err, out)
	}
	got, err := cs.CertificatesV1().CertificateSigningRequests().Get(ctx, "by-agent", metav1.GetOptions{})
	if err != nil || len(got.Status.Conditions) != 1 || got.Status.Conditions[0].Type != certificatesv1.CertificateApproved {
		t.Fatalf("approval: %v %+v", err, got.Status)
	}
	out, err := kubectl(t, c, "get", "csr")
	if err != nil || !strings.Contains(out, "REQUESTOR") || !strings.Contains(out, "Approved") || !strings.Contains(out, "Pending") {
		t.Fatalf("kubectl get csr: %v\n%s", err, out)
	}
}

func contains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}
