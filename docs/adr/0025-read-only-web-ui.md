# ADR 0025: Read-only web UI (`kwoi serve --ui`)

Status: Accepted (2026-12-24)

## Context
KWOI has a CLI to look at the fleet (`kwoi get clusters`, `kwoi get stats`). It has no visual
overview. With thousands of clusters, users want to see at a glance:
- how many clusters, nodes, deployments and pods there are;
- which clusters are in an outage, have a fault profile or are part of a scenario;
- what one cluster contains.

General Kubernetes UIs (Headlamp, Freelens, Radar) show one cluster at a time through its API.
They know nothing of simulator state such as outages, fault profiles or scenarios. Pointing one
at 10,000 kubeconfigs is not a fleet view. A mockup was approved before implementation (design
canvas, 2026-12-23).

## Decision
- **Separate listener.** `kwoi serve --ui` serves the UI on its own plain-HTTP listener,
  `--ui-listen`, which defaults to `127.0.0.1:6480`. Setting `--ui-listen` implies `--ui`.
  - The UI is never on the API port. Cluster API traffic and admin API authentication stay
    unchanged.
  - The address is written to `admin.json` (`ui`). `kwoi ui` prints it and opens the browser.
- **Read-only, no credentials.**
  - Only GET and HEAD are allowed.
  - Answers contain no cluster or admin token. The detail view offers the command
    `kwoi kubeconfig NAME` instead of a kubeconfig.
  - The UI has no authentication. On a loopback listener only loopback `Host` headers are
    accepted (`localhost`, `127.0.0.0/8`, `::1`), so a web page cannot read it through DNS
    rebinding.
  - A non-loopback `--ui-listen` is allowed (containers) but logs a warning.
  - Security headers: a CSP with `default-src 'self'`, `nosniff`, `no-referrer` and
    `frame-ancestors 'none'`.
- **Data straight from the in-memory stores.** No Kubernetes API calls are made and no fault
  injection is applied, so clusters in an outage are still shown. Three endpoints:
  - `/api/summary`: status counts, object counts, scenarios, process values and the fleet map.
  - `/api/clusters`: search (name substrings and `key=value` labels), status filter, sorted by
    status, paginated (at most 200 per page).
  - `/api/clusters/{name}`: deployments, nodes, pods per node, fault profile and the 10 newest
    Events. Lists are capped at 200.
- **Status per cluster, worst first.** `outage` (Available=false), `scenario` (target of an
  active scenario), `faults` (manual fault or workload profile), `degraded` (node not ready, a
  failing pod, or a deployment that is not available), `healthy`.
  - Failing pods are Failed pods, or pods with a container waiting in `Err*`, `*BackOff` or
    `*Error`.
- **Fleet map.** At most 400 cells. Each cell is a contiguous range of clusters in name order.
  - Its colour is the worst status in the range, its strength the share of affected clusters.
    Without the share, 2,000 clusters spread at random over 100,000 coloured every cell.
- **Cost bounded and zero when nobody looks.**
  - One snapshot serves all requests for 2 s.
  - Per-cluster counts are reused while the store's resourceVersion is unchanged, so an idle
    cluster costs one resourceVersion read per refresh.
  - Changed clusters are recounted in parallel on GOMAXPROCS/2 workers.
  - The cache is dropped 60 s after the last request.
  - Without `--ui`, nothing runs. The browser stops polling in hidden tabs.
- **Frontend.** Vanilla HTML, CSS and JS, embedded with `go:embed`: 36 KB, no npm, no build step,
  no external requests. Dark and light follow `prefers-color-scheme`. All data is escaped before
  rendering. Cluster names and labels come from users.

## Measured (2026-12-24, MacBook M-series, 100,000 empty clusters with 3 nodes each)
| Request | Time |
|---|---|
| `/api/summary`, first (all clusters counted) | 0.48 s |
| `/api/summary`, from the 2 s cache | 2 ms |
| `/api/summary`, refresh with an idle fleet | 62–66 ms |
| `/api/clusters` page / search / status filter | 1.5–7 ms |
| `/api/clusters/{name}` | < 1 ms |

The cache added about 160 MiB RSS (2.98 → 3.14 GiB). Worst case, with every cluster changing
all the time, is one full recount (about 0.5 s on half the cores) every 2 s, and only while a
browser has the page open.

## Consequences
- A second port when enabled. The UI is off by default.
- The counts are a snapshot up to 2 s old. Pagination is over that snapshot.
- The UI decodes stored JSON with its own minimal structs. If a field it reads changes shape, the
  count shows 0 instead of failing. `tests/integration/ui_test.go` covers the fields used.
- KWOI emits no Events (docs/compatibility.md). The Events card shows only Events written by
  clients.
- Not in scope: editing, logs, exec, other resource kinds, authentication. For those, use
  `kwoi kubeconfig` with kubectl or a full UI.
