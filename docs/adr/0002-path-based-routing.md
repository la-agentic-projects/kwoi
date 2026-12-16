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

## Rejected
- Hostname routing (`<cluster>.sim.example`): needs wildcard DNS + SANs; may be added later as
  an alternative router.
- Port per cluster (CAPI in-memory): violates §8 "no separate TCP port per cluster".

## Isolation
The cluster is resolved from the path before authentication; the bearer token must belong to
that cluster. Requests never fall through to another cluster's store.
