# ADR 0024: ServiceAccount tokens (TokenRequest) as stateless signed tokens

Status: Accepted (2026-12-23)

## Context
Each simulated cluster had exactly one credential, its bearer token. Clients that hand out
credentials of their own need the TokenRequest API (`POST .../serviceaccounts/<name>/token`,
`kubectl create token`). The Sveltos multi-tenancy lab (docs/sveltos-multitenancy.md) found the
gap: a `RoleRequest` creates a ServiceAccount with roles in the managed cluster and requests a
token for it; on KWOI it failed with 404, so tenants could not deploy to simulated clusters.

## Decision
- `serviceaccounts/token` is served and advertised (core/v1 discovery as captured from kind).
  Requests behave as on kube-apiserver v1.37 (compared with kind, `tests/compatibility`):
  defaults `expirationSeconds` 3600 and audience `https://kubernetes.default.svc.cluster.local`;
  422 below 10 minutes or above 2^32 s; 404 for a missing ServiceAccount or bound object; 400 for
  a bound kind other than Pod, Secret, Node; 409 for a bound UID mismatch; dryRun issues a token
  as well.
- Tokens are JWTs with kube-apiserver's claims (`sub`, `kubernetes.io.serviceaccount`, bound
  object, `aud`, `exp`, ...) plus the cluster UID, signed with HMAC-SHA256. The key is derived
  from the cluster's bearer token. Nothing is stored per token: memory and CPU stay independent
  of the number of tokens; idle cost is zero.
- A token authenticates only on the cluster that issued it, only for the default audience (like
  kube-apiserver's `--api-audiences`), within its validity period, and only while the
  ServiceAccount and the bound object exist with the UIDs in the token (one map lookup each per
  request; the cluster's own token is checked first, so existing clients pay nothing).
- No RBAC: an accepted ServiceAccount token has the same rights as the cluster token (unchanged
  scope decision, SPECIFICATION "Full Kubernetes RBAC is not required").

## Consequences
- Tokens become invalid when the cluster token is rotated (admin API
  `POST /clusters/{name}/rotate-token`), like rotating kube-apiserver's signing key. With
  persistence they should stay valid across restarts, since the cluster token and the
  ServiceAccounts are restored (not tested separately).
- **Deviation:** kube-apiserver caches successful token authentications for 10 s, so a used
  token stays valid up to 10 s after its ServiceAccount or bound object is deleted (measured on
  kind). KWOI rejects it immediately. No client should depend on the delay.
- Not implemented: RS256 signatures and an OIDC discovery / JWKS endpoint (tokens cannot be
  verified outside KWOI), legacy `kubernetes.io/service-account-token` Secrets populated by a
  token controller, the node claim added to Pod-bound tokens, TokenReview.
- Sveltos RoleRequest additionally needs a kubeconfig server URL without a path: register
  clusters with hostname routing (`kwoi kubeconfig NAME --routing host`, ADR 0002).

## Validation
`internal/cluster/satoken_test.go` (signature, cluster binding, expiry, audience, tampering,
rotation); `tests/integration/tokenrequest_test.go` (client-go `CreateToken`, token on another
cluster 401, bound Secret deleted 401, ServiceAccount recreated 401, `kubectl create token`);
`tests/compatibility` 57/57 incl. 9 TokenRequest scenarios against kind v1.37; Sveltos
multi-tenancy lab 34/34 with RoleRequests on 20 simulated clusters.

## Amendment (2026-12-30): user identity for CertificateSigningRequests

CertificateSigningRequests record the requesting user (`spec.username`, `uid`, `groups`), as
kube-apiserver does. KWOI has no user database: a request with the cluster's bearer token is
the cluster administrator `kwoi-admin` (groups `system:masters`, `system:authenticated`; kind's
equivalent is `kubernetes-admin`), a request with a ServiceAccount token is
`system:serviceaccount:<namespace>:<name>` with the ServiceAccount's UID and groups
`system:serviceaccounts`, `system:serviceaccounts:<namespace>`, `system:authenticated`. The
identity is derived from the token when needed; authorization is unchanged (no RBAC).
