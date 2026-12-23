# ADR 0002: Path-prefix cluster routing on one HTTPS listener

Status: Accepted (2026-12-17)

## Decision
Each cluster's API is served at `https://<host>:<port>/clusters/<name>`. The kubeconfig
`server` field contains this prefix. One TLS certificate (shared CA) covers the listener.

## Rationale
- client-go `rest.Config.Host` accepts a base path; `Request.AbsPath`/`RequestURI` prepend it,
  including OpenAPI v3 `serverRelativeURL` lookups (verified in client-go v0.37.4
  `rest/request.go:395`). kubectl's discovery cache directory is derived from the full server
  URL, so per-cluster discovery caches do not collide.
- Argo CD cluster Secrets store an arbitrary `server` URL; it uses client-go.
- No DNS or wildcard certificates required; works identically on localhost, in Docker and
  in-cluster.
- Go's HTTP/2 server multiplexes many clusters' requests and watches on one TCP connection
  (client-go shares transports with identical TLS config); `MaxConcurrentStreams` is
  configurable, clients open further connections when the limit is reached.

## Rejected (as the default)
- Hostname routing (`<cluster>.sim.example`): needs wildcard DNS + SANs. Added as an
  optional second router in task 21, see below.
- Port per cluster (CAPI in-memory): violates §8 "no separate TCP port per cluster".

## Addendum (2026-12-23, task 21): optional hostname routing
`kwoi serve --cluster-domain DOMAIN` serves each cluster also at `https://<name>.<DOMAIN>:<port>`
on the same listener: the router takes the cluster name from the Host header (one DNS label
under the domain) before any path routing, and the whole path belongs to that cluster's API.
The serving certificate gets `*.<DOMAIN>` (one certificate, no per-cluster certificates or
SNI lookups). `Credentials`/`ClusterInfo` carry `hostServer`; `kwoi kubeconfig`, `kwoi argocd
clusters|apps` and the admin kubeconfig endpoint select it with `--routing host`
(`?routing=host`). Path routing stays the default: it needs no DNS. Cost: one string
comparison per request when a domain is set. Locally `*.localhost` resolves to loopback
(RFC 6761; verified with Go's resolver on macOS, which kubectl and client-go use), so `--cluster-domain kwoi.localhost` needs no DNS setup; in
Kubernetes a CoreDNS rewrite maps `*.<DOMAIN>` to the KWOI Service (as in the e2e setup).

## Isolation
The cluster is resolved from the path (or the Host header) before authentication; the bearer
token must belong to that cluster. Requests never fall through to another cluster's store: on
a cluster hostname, `/clusters/<other>/...` is a path inside that cluster's API (404).
