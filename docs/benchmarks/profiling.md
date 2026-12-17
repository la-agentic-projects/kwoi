# Profiling and optimizations

How to profile: start the server with `--pprof`; profiles require the admin token.

```bash
TOKEN=$(jq -r .token ~/.kwoi/admin.json)
curl -sk -H "Authorization: Bearer $TOKEN" "https://127.0.0.1:6443/debug/pprof/heap?gc=1" -o heap.pb.gz
curl -sk -H "Authorization: Bearer $TOKEN" "https://127.0.0.1:6443/debug/pprof/profile?seconds=30" -o cpu.pb.gz
go tool pprof -sample_index=inuse_space -top heap.pb.gz
```

## 1. HTTP/2 framer buffers (fixed)

**Observation** (Argo CD stage 3: 100 clusters, 500 Applications, 3,219 watches; in-cluster
KWOI): heap in use 346 MiB, working set 532 MiB for only 7,286 objects. Heap profile:

```text
132.77MB 56.19%  golang.org/x/net/http2.(*Framer).startWriteDataPadded
 32.05MB 13.57%  kwoi.dev/kwoi/internal/storage.(*Object).Finalize
 10.54MB  4.46%  bufio.NewWriterSize
```

**Cause:** Go's HTTP/2 server writes one DATA frame per handler write (bounded by the peer's
max frame size, 16 MiB for Go clients). Each connection's framer keeps a write buffer as large
as the largest frame written. Argo CD opens many connections and downloads multi-MB documents
(OpenAPI protobuf, lists), so each connection retained ~1–3 MB.

**Fix:** response bodies are written in 32 KiB chunks (`internal/apiserver/responses.go`).

**Result** (same stage re-run, measured): heap in use 346 → 162 MiB, KWOI working set
532 → 282 MiB; framer buffers 132.8 → 8.7 MB.

## 2. Watch history retained previous object versions (fixed)

**Observation** (simulator-only `initial`, 1,000 clusters / 5,000 workloads): heap 370 MiB for
51,000 live objects right after readiness. Every MODIFIED event in the per-cluster history ring
kept both the new and the previous object version (the previous one is needed only for live
selector-transition filtering), and history entries lived 120 s.

**Fix:** history entries drop `Prev` (replays use conservative selector semantics: matching
object → MODIFIED, non-matching → DELETED; informers treat both idempotently); history TTL
lowered to kube-apiserver's 75 s watch-cache freshness.

**Result (measured, `initial`):** heap at readiness 369.9 → 357.8 MiB (history still within its
TTL at that moment); steady-state heap after TTL expiry 268.8 MiB. History size per cluster was
then lowered from 256 to 128 events, which bounds the readiness peak at large cluster counts.

## 3. OpenAPI document size (fixed)

Definitions of unserved API groups were published (624 definitions, 1.7 MB JSON). Pruned to
schemas reachable from served paths: 381 definitions, 1.28 MB JSON / 1.12 MB protobuf. Every
client (Argo CD per cluster) downloads and parses this document.

## 4. Remaining cost centers (not optimized)

- Live objects: ~1.5 KB JSON per object plus map/header overhead (heap profile at steady
  state: `Object.Finalize` 62%, `putLocked` 11%). Primary scenario (765,000 objects):
  steady-state heap 3.8 GiB (includes allocator fragmentation; RSS is not returned to the OS
  promptly by the Go runtime — use `--memory-limit` to cap peaks).
- Peak memory during mass rollout is dominated by watch history of superseded versions (bounded
  by `--watch-history-size`, default 128 events per cluster, and `--watch-history-ttl` 75 s).
- Candidate next optimization: compressing stored JSON (e.g. zstd with a shared dictionary);
  trades read CPU for memory. Not implemented.
