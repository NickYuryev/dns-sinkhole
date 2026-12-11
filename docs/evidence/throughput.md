# Throughput: one process, no upstream on the path (2026-12-11)

**Command:** `go test -run xxx -bench='Resolve|UDP|Contains' -benchmem -count=3 .`

**Machine:** Apple M2, 8 cores (4 performance cores), Go on darwin/arm64. The blocklist is 250,000 synthetic domains, about the size of HaGeZi Multi PRO (234,969 on 2026-12-11).

| Benchmark (file) | What it measures | ns/op (3 runs) | ≈ queries/s |
|---|---|---|---|
| `BenchmarkContainsHitSubdomain` (`blocklist_bench_test.go`) | one suffix lookup, single goroutine | 151 | 6.6M |
| `BenchmarkResolveBlocked` (`server_bench_test.go`) | full `Resolve()` for a blocked name, 8 goroutines | 272 / 283 / 354 | ≈ 3.5M |
| `BenchmarkResolveCacheHit` (`server_bench_test.go`) | full `Resolve()` served from the LRU, 8 goroutines | 607 / 518 / 492 | ≈ 1.9M |
| `BenchmarkUDPEndToEnd` (`server_bench_test.go`) | real UDP over loopback, client and server on the same 8 cores, half blocked and half cache hits | 9,193 / 8,780 / 8,559 | **≈ 114k** |

**What this shows**
- The policy work (allowlist, suffix blocklist, cache) costs well under a microsecond. Syscalls and packet handling dominate: about 30× more than resolving.
- **For capacity planning, use about 100k qps per 8 cores of plain UDP as an upper bound,** roughly 12k qps per core, with the load generator eating part of it.

**What this does not show (unmeasured, needed before trusting a cost model)**
- **TLS.** DoH and DoT add a handshake per connection and AEAD per message. Phones reuse connections, but a cold handshake is far more expensive than a query.
- **Upstream misses.** These are bound by latency (about 28 ms on the laptop, see `laptop-live-2026-12-11.md`), not CPU. They need concurrency, not cores.
- **Graviton EC2.** No EC2 instance has been tested; the M2 figures are only a proxy.
- **A separate load generator** such as `dnsperf` from another host. It wasn't installed.
