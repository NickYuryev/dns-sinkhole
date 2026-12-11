# Laptop mode in daily use: measured, 2026-12-11

**Setup**
- The binary installed at `/usr/local/bin/dns-sinkhole` is byte-identical to `bin/sinkhole` built from the code now at `08d920c` (same SHA-1, `53a470b2…`).
- It runs as the launchd daemon from `scripts/laptop.sh` on an Apple M2 MacBook on a shared Wi-Fi network.
- Upstream is Quad9 DoH at `https://9.9.9.9/dns-query`.

**Daemon log** (`/Library/Logs/dns-sinkhole.log`, complete):

```
2026/12/11 14:08:12 blocklist loaded: 234969 domains, allowlist: 0
2026/12/11 14:08:12 metrics listening on 127.0.0.1:9153
2026/12/11 14:08:12 dns listening on 127.0.0.1:53 (udp+tcp), upstream=https://9.9.9.9/dns-query
```

**Counters.** The counters below run from 14:08:12 to the scrape at 14:27 UTC. Laptop mode was switched off at some point before the scrape, so they cover the time it was on (19 minutes at most). The raw scrape is in [`laptop-metrics-2026-12-11.txt`](laptop-metrics-2026-12-11.txt).

| Outcome | Queries | Share | Mean handling time |
|---|---|---|---|
| blocked by list | 1,083 | 52.9% | 0.14 ms |
| blocked by CNAME target | 14 | 0.7% | 47.6 ms (includes the upstream round trip) |
| served from cache | 173 | 8.4% | 0.15 ms |
| forwarded upstream | 778 | 38.0% | 27.9 ms |
| **total** | **2,048** | | |

**Memory.** `ps -o rss` reported 34,240 KB resident with the 234,969-domain list loaded, measured about 14:30 UTC.

**Latency percentiles.** These come from the Prometheus histogram buckets in the raw file. The buckets double in size (0.1, 0.2, 0.4 … ms), so each figure is the upper edge of the bucket the percentile falls in, not an exact value.

| Outcome | p50 | p95 | p99 |
|---|---|---|---|
| blocked | ≤ 0.1 ms | ≤ 0.4 ms | ≤ 6.4 ms |
| cache hit | ≤ 0.1 ms | ≤ 0.8 ms | ≤ 6.4 ms |
| forwarded to Quad9 DoH over shared Wi-Fi | ≤ 12.8 ms | ≤ 102 ms | ≤ 410 ms |

The sample is small (173 cache hits) and the network was a shared Wi-Fi, so the tail is noisy.

**How to read the 53.6%.** It is the share of *lookups* that were blocked. It is not the share of traffic or page weight, and it overstates how many distinct trackers there were:
- Blocked answers carry a 10-second TTL, so apps that keep retrying a tracker re-ask every 10 s.
- Allowed answers are cached by macOS for their full TTL (often minutes), so their repeats never reach the daemon.
- The breakdown by query type is in the raw file. Almost half the blocks are HTTPS (type 65) queries, which browsers send alongside A/AAAA.

An earlier session on the same day measured 703 of about 1,540 lookups blocked (about 45%) in about 10 minutes, 8 of them via CNAME. That run's raw counters were not saved, so treat it as anecdotal. This file supersedes it.

**Reproduce**

```
scripts/laptop.sh status
curl -s http://127.0.0.1:9153/metrics | grep sinkhole_query_duration_seconds_count
```
