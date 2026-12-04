# Performance baseline — 2026-12-04

Recorded before Team Spaces, key-lifecycle and PQC changes, so later results have a comparison
point. These are **baseline** numbers, not targets and not a claim about production hardware.

## Environment

| Item | Value |
| --- | --- |
| Host | Windows 10.0.26300, 12th Gen Intel Core i5-12600KF, 16 logical CPUs |
| Go | 1.27.3 windows/amd64 |
| Store | in-memory (`store.Memory`) for metadata; local NTFS temp dir for blobs |
| PostgreSQL | **not measured** (no instance in this environment) |
| ClamAV | **not measured** (no daemon) |
| HTTP | **not measured** (benchmarks call the storage/gate primitives directly) |

Reproduce:

```sh
go test -run '^$' -bench 'BenchmarkListChildren$|BenchmarkResolvePath$|BenchmarkCreateFile$' \
  -benchtime=200x -count=1 ./internal/store
go test -run '^$' -bench 'BenchmarkGate' -benchtime=2000x -count=1 ./internal/av
go test -run '^$' -bench 'BenchmarkBlob' -benchtime=30x -count=1 ./internal/storage/blobstore
```

## Results

| Operation | Result | Notes |
| --- | --- | --- |
| List 10,000 children | 4.31 ms/op | one directory, in-memory metadata |
| Resolve a path | 2.43 µs/op | metadata walk |
| Create a file (metadata) | 4.51 µs/op | in-memory |
| AV gate, clean verdict | 1.63 µs/op, 2,688 B, 34 allocs | one indexed verdict lookup + transaction wrapper |
| AV gate, pending refusal | 1.04 µs/op, 2,240 B, 33 allocs | refusal allocates a typed error |
| Blob put 1 MiB | 1.52 ms/op, 689 MB/s | local disk + SHA-256 |
| Blob put 10 MiB | 8.64 ms/op, 1,214 MB/s | larger writes amortise syscalls |
| Blob open+read 1 MiB | 0.39 ms/op, 2,663 MB/s | page cache warm |
| Blob open+read 10 MiB | 3.81 ms/op, 2,751 MB/s | page cache warm |

## What these numbers mean

- The read gate costs **~1.6 µs and 34 allocations per read** on the in-memory backend. Against a
  multi-millisecond download this is negligible; against millions of tiny metadata-heavy requests it
  is measurable, and the allocation count is the first thing to reduce if profiling warrants it. A
  PostgreSQL lookup will be slower and is unmeasured.
- At ~700 MB/s–2.7 GB/s, local blob I/O is not the bottleneck in this environment; the HTTP stack and
  TLS will dominate real transfers.
- The 10,000-child listing at 4.3 ms is below the default pagination cap, so no route should hit it;
  it is a ceiling reference.

## Not measured — required before capacity claims

1. PostgreSQL query latency, lock contention, and the same operations on a real database.
2. HTTP end-to-end upload/download throughput through the real server (auth, gate, audit, TLS).
3. Memory and CPU under concurrent load; connection and upload caps.
4. Scan backlog drain rate and queue latency against a real clamd, including a large-file backlog.
5. Tree layout throughput and the cost of the post-open metadata recheck.
6. S3-compatible object storage latency and throughput.

Anything not listed above is UNVERIFIED, not "fast".
