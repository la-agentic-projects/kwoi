# ADR 0016: Compressed object storage (zstd with a built-in dictionary)

Status: Accepted (2026-12-23)

## Context
Task 22: memory at 15,000 clusters / 75,000 workloads (765,000 objects) was ~8.3 GiB RSS at
readiness. A heap profile at that point (`/debug/pprof/heap?gc=1`, 2026-12-23) showed 4.05 GB
in use, 3.29 GB (81 %) of it allocated by `storage.(*Object).Finalize`, i.e. the stored JSON of
the objects. Everything else (indexes, maps, watch history structs, simulation queues) was
below 5 % each.

Options evaluated on objects of a simulated cluster (Deployment, ReplicaSet, Pods, Service,
EndpointSlice, ConfigMap, nodes, namespaces, ...; measured in a throwaway test against a
second cluster so names and UIDs differ):

| Option | Ratio | Encode / decode per object |
|---|---:|---|
| flate (stdlib), no dictionary | 2.1x | 70 µs / 13 µs |
| flate with dictionary | 7.8x | 62 µs / 7 µs |
| zstd fastest, no dictionary | 2.1x | 5.2 µs / 2.5 µs |
| zstd fastest, raw dictionary | 10.1x | 6.0 µs / 1.4 µs |
| zstd default, raw dictionary | 10.8x | 25 µs / 1.2 µs |

- Protobuf instead of JSON: about 2x smaller (similar to compression without a dictionary),
  but every read path (JSON lists and watches, which most clients use) would have to
  transcode, and CRDs have no protobuf encoding.
- Deduplication of identical objects across clusters (copy-on-write templates): objects
  differ in names, UIDs, timestamps and resourceVersions, so it only works on field level,
  which is a structural redesign of storage and every reader. A dictionary captures the same
  redundancy (field names, common values, structure) without one.

`github.com/klauspost/compress` was already in the module graph (via the Prometheus client),
so no new module is added.

## Decision
Objects are stored as zstd frames (fastest level, no checksum) compressed against a fixed raw
dictionary embedded in the binary (`internal/storage/objects.dict`, 28 KB: two objects of each
resource of a simulated cluster with example workloads, Pods last). `--compress-objects`
(default true) switches it; `false` restores the previous representation.

- **resourceVersion outside the compressed bytes.** A compressed object keeps the
  resourceVersion sentinel; readers get the object's RV spliced in. Compression therefore does
  not depend on the RV and runs outside the store lock (before `Update`/`Create`), and
  `Finalize` under the lock copies no bytes. DELETED events, whose JSON keeps the deleted
  version's resourceVersion, carry it separately (`WithRV`).
- **Access through methods.** `Object.Data` became private; readers use `Bytes`, `AppendBytes`
  (lists and watch events decode straight into the response buffer), `AppendWithPrefix` (GET
  and watch with apiVersion/kind) or `ReadTemp` (decode into a pooled buffer, for decoding
  into typed objects; JSON decoding copies strings, RawMessage and RawExtension).
  `Terminating()` is computed when an object is prepared, so the simulation engine does not
  decode objects inside the store hook.
- **Encoders and decoders pooled per P** (`sync.Pool`, concurrency 1 each). zstd's own
  concurrent Encoder/Decoder hand their state over one channel; on 18 cores at 15,000 clusters
  that contention (runtime lock and scheduler wake-ups) cost more than the decoding itself
  (CPU profile: `DecodeAll` 21.9 s of which the decoder ran 5.8 s; after pooling 4.4 s).
- **One decode per update.** `GuaranteedUpdate` decodes the current object once for decoding
  and for the no-op check (`sameExceptRV`).
- The dictionary is regenerated with `KWOI_UPDATE_DICT=1 go test -run TestStorageDictionary
  ./tests/integration/`; the test otherwise checks that the embedded dictionary still
  compresses objects of a fresh cluster at least 4x (pods at least 5x). It only affects memory,
  never behavior; there is no persistence, so changing it needs no migration.

## Consequences
- Measured at 15,000 / 75,000 (docs/benchmarks/profiling.md §6): RSS at readiness 8.3 → 4.0
  GiB (−52 %), heap 5.5 → 2.5 GiB; GET, LIST and watch-delivery p99 up to +12 %; the mass
  rollout of 225,000 pods takes about a quarter longer (CPU for compression and more frequent
  GC cycles of the smaller heap). Idle CPU is unchanged (nothing is polled).
- Every read of a stored object costs a decode (~0.3 µs for a small object, ~1.5 µs for a pod),
  every write an encode (~4–6 µs) outside the store lock.
- Objects with content unlike the dictionary (large custom resources, ConfigMaps with bulk
  data) still compress like plain zstd (about 2x).
- A corrupt frame is a programming error (frames never leave the process) and panics.
