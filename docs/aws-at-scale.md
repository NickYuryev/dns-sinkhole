# From laptop sinkhole to "the next NextDNS" on AWS

This is a systems-design drilldown. It starts from what runs today (laptop mode, Track A0), passes through the two tracks in [`design.md`](design.md) (A1 and B), and ends at a multi-tenant, multi-region, encrypted DNS-filtering service.

**How claims are marked**
- **[S1]…[S20]** refer to the source list at the end. All sources were checked on 2026-12-11.
- **[T]** is a test or measurement in this repo.
- **(assumption)** is a number I chose for the model. It is not measured. Change it and the conclusions scale with it.
- **(unverified)** means I looked and couldn't confirm it from a primary source.

Prices are AWS list prices for eu-west-2 (London) in USD, from AWS's Price List feed on 2026-12-11 [S1].

---

## 0. The one-paragraph answer

Keep the per-query path exactly as it is today: one Go process that applies policy in under a microsecond and forwards misses upstream [T: `docs/evidence/throughput.md`]. Scaling it means putting that process behind encrypted front doors and making it multi-tenant:
1. TLS passthrough on an NLB, so the instance can read the customer ID from the SNI (DoT) or the URL path (DoH).
2. Profiles in DynamoDB global tables, pushed to nodes as change events.
3. Blocklists compiled once by a pipeline outside the request path and shipped through S3.
4. Query logs batched into Firehose → S3 Parquet → Athena, with per-profile retention.
5. Two or more regions behind Route 53 latency records first, and Global Accelerator once failover must beat DNS TTLs.

At an assumed 10,000 queries per user per day, the marginal AWS cost comes out around **$0.05 per million queries**, about $0.18 per user per year (§9). Revenue at NextDNS's price is about £4.90 per million queries. So infrastructure is not where a NextDNS competitor wins or loses. List quality, client setup and trust are.

---

## 1. Where we start, and what scales unchanged

| Property | Today (laptop, Track A0) | Evidence |
|---|---|---|
| Suffix blocking, allowlist wins, hosts entries exact | yes | [T] `TestListMatching`, `TestAllowlistBeatsBlocklist` |
| Block answer 0.0.0.0 / ::, NODATA otherwise, EDNS EDE 15 "Blocked", TTL 10 s | yes | [T] `TestBlockedAnswers` |
| CNAME-cloaking detection | yes | [T] `TestCNAMECloakingIsBlocked` |
| Block check *before* cache, so policy changes apply at once | yes | [T] `TestBlockAppliesBeforeCache` |
| Bounded LRU, TTL counts down, RFC 2308 negative caching | yes | [T] `TestCacheIsBounded`, `TestCacheTTLCountsDownAndExpires`, `TestCacheNegativeUsesSOAMinimum` |
| UDP + TCP, TC bit set on oversize | yes | [T] `TestLargeAnswerOverTruncationAndTCP` |
| DoH upstream, ECS stripped | yes | [T] `TestDoHUpstream`, `TestCacheServesRepeatsAndStripsECS` |
| Safe list reload (reject non-200/HTML/empty/small, keep last good) | yes | [T] `TestReloadKeepsPreviousListOnBadDownload`, `TestReloadFallsBackToCacheAtStartup` |
| ANY refused; Firefox canary NXDOMAIN | yes | [T] `TestSpecialQueries` |
| Policy cost per query | ~150 ns suffix lookup; ~270–350 ns full blocked resolve | [T] `docs/evidence/throughput.md` |
| Plain UDP end to end, one M2 laptop | ≈114k qps (client on the same cores) | [T] `docs/evidence/throughput.md` |
| Memory with 235k-domain list | 34 MB RSS | [T] `docs/evidence/laptop-live-2026-12-11.md` |
| DoH/DoT front doors, tokens, rate limits, multi-tenancy | **no** | not built |

**The design consequence:** the data plane stays one stateless binary, `Resolve()` is the single entry point (`server.go`), and everything below is about what goes *around* it.

---

## 2. Clients decide the front doors

| Client | What it can be pointed at | Source |
|---|---|---|
| iOS / macOS, profile | `com.apple.dnsSettings.managed` payload: DoH `ServerURL` or DoT `ServerName`. "When installed manually, this setting also applies to cellular networks." `AllowFailover` exists from iOS 26. The payload's availability ends at iOS 27 (`deprecatedAt: 27.0`), and the declarative `com.apple.configuration.network.dns-settings` is available from iOS 27. | [S2], [S3] |
| Android | Private DNS takes a **hostname** and speaks DoT. Android 11+ uses DoH3 only for well-known providers (Google, Cloudflare at launch), and it isn't user-configurable. | [S4], [S5] |
| Browsers | Firefox honours the `use-application-dns.net` canary (already handled [T] `TestSpecialQueries`). | `design.md` §3 |

**What this means**
- **We need DoT on 853 with a per-customer hostname**, `<id>.dns.example`, for Android. **We need DoH on 443 with a per-customer path**, `/dns-query/<id>`, for Apple. That needs a wildcard certificate.
- The iOS 27 deprecation doesn't change the design. The declarative configuration carries the same DoH/DoT server fields [S3]. But a 2027 onboarding page should generate both formats. Exact field parity is **(unverified)**; I read the declaration page, not a full field-by-field diff.
- NextDNS identifies configurations the same way, with an ID in the DoT SNI subdomain. The evidence is only a NextDNS community thread [S6], so it is **(unverified)** from official docs. AdGuard Home documents the same scheme [design.md §3].

**Certificates.** Wildcards from Let's Encrypt need the DNS-01 challenge. Their challenge-types page lists wildcard support only under DNS-01 [S7]. Two operational facts matter:
- **Rate limits.** 50 certificates per registered domain every 7 days [S8]. That is fine for one wildcard, renewed by one job (not by every node).
- **Shorter lifetimes.** The default profile moves to 64-day certificates on 10 Feb 2027 and 45-day on 16 Feb 2028 [S9] (dates via a summariser, re-check before quoting). Renewal must be automated and alarmed from day one.

At AWS scale the alternative is **ACM**. But ACM certificates only attach to AWS-terminated TLS (ELB/CloudFront), which conflicts with passthrough (§3). So we keep Let's Encrypt via Route 53 DNS-01 with an instance role, as in Track A1/B.

---

## 3. TLS termination: NLB passthrough, not NLB TLS or ALB

**The question:** where does TLS end, given that the customer ID lives in the SNI (DoT) or the HTTP path (DoH)?

| Option | Customer ID survives? | Protocols | Cost driver | Verdict |
|---|---|---|---|---|
| **NLB TCP listener (passthrough) on 443 + 853, TLS on the instance** | Yes. AWS says TCP traffic is passed "as is, without decrypting it" [S10], so the instance sees the ClientHello (SNI) and the HTTP path. | DoH + DoT | NLCU, TCP dimension: 800 new conns/s, 100k active, 1 GB/h per NLCU [S11] | **Chosen** (Track B already uses it) |
| NLB TLS listener | DoH path: yes (inside the decrypted stream). **DoT SNI: no.** The NLB decrypts and opens its own connection to the target [S10]. AWS does not document forwarding the client's SNI, so this is an **inference from termination, not a quoted statement**. | DoH + DoT | TLS dimension: **50** new TLS conns/s and 3,000 active per NLCU [S11], 16× fewer new connections per NLCU than TCP | Rejected: loses Android identity and costs more NLCUs per handshake |
| ALB + ACM | DoH path yes. No DoT (ALB is HTTP only). | DoH only | LCU | Rejected as the only door. Would need a second LB for 853. |
| CloudFront in front of DoH | path yes | DoH only | per-request + egress | Rejected. No DoT, and adds a cache layer DNS doesn't benefit from. |

**Trade-offs we accept with passthrough**
- **TLS CPU lands on our instances.** That is fine: it scales horizontally with the ASG, and it is the cheaper NLCU dimension.
- **The certificate must be distributed to every node.** Track B: one renewal job writes it to Secrets Manager, and nodes pull it at boot and on rotation.
- **Client IP.** With instance targets the client IP is preserved [S12], which we need for per-IP handshake limits (§8).

---

## 4. Global routing: Route 53 latency records first, Global Accelerator later

|  | Route 53 latency-based records | Global Accelerator |
|---|---|---|
| How clients reach a region | DNS answers with the lowest-latency healthy region, as seen from the client's *bootstrap* resolver | Two static anycast IPs; traffic enters the AWS network at the nearest edge and goes to the best healthy regional endpoint [S13] |
| Failover speed | Bounded by record TTL **plus** how long the phone keeps its existing TLS connection. Health checks remove the region from answers. | Edge reroutes on endpoint health without waiting for DNS TTLs [S13]. The exact seconds are **(unverified)**. |
| Protocols | anything | TCP and UDP listeners [S14] |
| Client IP | n/a | preserved for EC2, ALB, and NLB *with security groups* only [S12] |
| Cost | $0.60 per million latency queries; $0.50/health check/month [S15]. Phones cache our hostname, so this is pennies. | $0.025/accelerator-hour (≈$18/month) + DT-Premium, e.g. $0.015/GB Europe→Europe, on top of normal egress [S1], [S16] |

**Recommendation**
- **Launch with Route 53 latency records + health checks** across two regions.
- **Add Global Accelerator when** a measured failover SLO is tighter than DNS TTL plus connection lifetime, or when customers need fixed IPs (enterprise firewall allowlists).

At ~300 B egress per query (assumption), DT-Premium adds about $0.0045 per million queries. So GA's real cost is complexity and the fixed fee, not bandwidth.

Two smaller points:
- **Android needs a hostname anyway.** Static IPs matter less for consumers than for enterprises.
- **Bootstrap resolution is a hidden dependency.** The phone resolves `<id>.dns.example` through the network's resolver, so latency routing sees the carrier resolver's location, not the phone's. That is usually close enough, and GA sidesteps it entirely.

---

## 5. Per-profile policy store and propagation

**Data model.** One DynamoDB item per profile (customer configuration):
- `profile_id` (the token in the SNI/path)
- the enabled list IDs, as a bitmask
- allow and deny entries
- the log retention class
- feature flags such as block-private-relay and the Firefox canary

That is a few KB at most (assumption). Writes are human edits, so they are rare: even 1M profiles editing weekly is about 1.7 writes/s. At $0.7423 per million writes [S1], writes cost nothing.

**The hard part is reads.** Each node needs any profile within ~10 s of a change. The block TTL is 10 s (`server.go: blockTTL`), so faster propagation buys nothing visible to the client.

| Approach | Propagation | Cost at 1M active profiles, 20 nodes | Verdict |
|---|---|---|---|
| Each node polls each profile every 10 s | ≤10 s | 1M × 20 nodes / 10 s = 2M reads/s ≈ 5.2×10¹² reads/month, ≈ **$390k/month** at $0.1487/M eventually-consistent RRU halved [S1] | No |
| Lazy load on first query, 10 s TTL per node | ≤10 s | Proportional to *active* profiles per node. Still large, and adds a DynamoDB round trip to cold queries. | Only for small scale (Track B) |
| **Snapshot + change stream:** a periodic full snapshot to S3 loaded at boot, then DynamoDB Streams → a per-region fan-out pushes deltas to nodes; each node keeps every profile in memory | seconds (stream lag, **unverified** typical figure) | Reads ≈ stream reads + one S3 GET per node per snapshot | **Chosen at scale** |

**Memory check.** 1M profiles × ~1 KB average ≈ 1 GB per node (assumption). That fits in a c7g.xlarge, and it is the point to shard by profile ID if it grows.

**Multi-region.** Global tables replicate writes to every region (replicated writes are also $0.7423/M [S1]). Each region runs its own stream fan-out, so a region needs nothing from another region to serve.

**Consistency trade-off.** A profile edit is eventually consistent across regions, typically sub-second (**unverified**). That is acceptable for a filter: the worst case is a domain staying blocked or allowed for a few extra seconds.

---

## 6. Blocklist pipeline (outside the request path)

```
EventBridge Scheduler (hourly) ─> Lambda/Step Functions per source list
   fetch ─> validate ─> compile ─> S3 (versioned, content-hashed) ─> manifest.json
nodes: poll manifest ETag every 60 s ─> download changed lists ─> build index ─> atomic swap
```

**Validation** is the same rule set already tested [T: `TestReloadKeepsPreviousListOnBadDownload`]:
- reject non-200 responses, HTML, empty bodies and lists under the minimum size;
- new: reject a list that shrinks more than X% versus the last good version, an incident guard (threshold is an assumption).

**Multi-tenant lookup without per-profile copies.** Merge every list into one map, `domain → bitmask of lists that contain it`. A lookup walks the labels as today (~150 ns [T]), then ANDs the result with the profile's enabled-lists mask. There is one index per node, not one per profile. Memory today is 34 MB for 235k domains [T]. Ten lists of similar size with overlap fits in a few hundred MB (assumption, measure before relying on it).

**Rollout.**
- Canary one AZ or region first.
- Watch the block-rate and SERVFAIL metrics, which already exist per status (`metrics.go`), then promote.
- A bad list is rolled back by repointing the manifest to the previous S3 version.

---

## 7. Caching across nodes

**Answer: keep the cache per node and in process. No shared cache at first.**
- A cache hit costs ~0.5 µs in process [T: `BenchmarkResolveCacheHit`]. An ElastiCache round trip within an AZ is roughly 0.5 ms (assumption): about 1,000× slower, though still far below an upstream miss (~28 ms mean on the laptop [T]).
- Hit rates rise with users per node. On the single-user laptop, 18% of non-blocked queries hit the cache (173 of 951) [T]. Large shared resolvers see much higher rates (**unverified**, not quoted).
- Cached answers are profile-independent because policy runs before the cache [T: `TestBlockAppliesBeforeCache`]. So one cache serves every tenant on the node, which is what makes a per-node cache effective.

**When to change**
- If misses become the cost or latency driver, run a **regional recursive resolver tier** (e.g. Unbound on a few instances) as the upstream. That replaces Quad9 forwarding, which at scale is both a dependency and a policy question for Quad9.
- Its cache is the shared cache.

**ECS and CDN answers.** We strip ECS today [T]. At scale, CDN-hosted names will be geolocated to the resolver's region, not the user. That is the privacy-first choice NextDNS-style services also face. Multiple regions are what keep answers close to users.

---

## 8. Abuse: open resolver and amplification

- **No amplification surface.**
  - DNS amplification is 28–54× by CISA's table [S17]. It works because UDP source addresses can be spoofed.
  - We expose only TCP (443/853). The TCP handshake means a spoofed source never receives a reply, and plain UDP/53 is never public (security group; the design.md test 8 gate).
- **Not an open resolver.**
  - An unknown or missing profile ID gets REFUSED (DoT) or 401 (DoH) before any upstream work.
  - A free-tier signup is still an ID, so abuse moves to signups. That calls for a per-profile query budget (design.md: 1,000/min, from Pi-hole/AGH defaults) and signup friction.
- **Handshake floods.**
  - Passthrough means TLS handshakes burn *our* CPU.
  - Mitigations: per-source-IP connection-rate limits on the node (client IP is preserved [S12]), ASG scale-out, and Shield Standard, which is included.
  - Shield Advanced is $3,000/month [S1], so it isn't justified until revenue or an incident pays for it.
- **The profile ID is a bearer token in plaintext.** For DoT it rides in the SNI, which anyone on the path can read unless Encrypted Client Hello is used. Make IDs long, random and rotatable. Prefer the DoH path form where the client allows it, since the path is encrypted.
- **No HTTP/3.** DoH over HTTP/3 runs on QUIC (UDP). QUIC limits a server to 3× amplification before the client's address is validated [S21]. That is small, but not zero, and it reopens a UDP surface. Serve DoH on HTTP/2 only until a client needs it.
- **Random IDs against a wildcard certificate.** Every random label completes a TLS handshake before we can refuse it, so a per-profile limit doesn't help. Per-source-IP connection-rate limits do.
- **Data exfiltration via DNS tunnelling.** It is out of scope for v1. The query log makes it detectable later (high-entropy subdomains per profile).

---

## 9. Cost per million queries vs NextDNS

**Assumptions**
- 10,000 queries per user per day (assumption: the order of NextDNS's 300k/month free cap [S18]).
- ~300 B egress and ~500 B NLB-processed per DoH query including TLS/HTTP overhead (assumption).
- Encrypted throughput of 3,000 qps per vCPU with connection reuse. This is an **assumption**, a quarter of the plain-UDP loopback figure [T], because TLS is unmeasured.
- 50% target utilisation.

| Component | Basis | $/million queries |
|---|---|---|
| Compute | c7g.xlarge $0.1717/h [S1] at 6k qps → 21.6M queries/h | 0.008 |
| NLB | NLCU $0.006/h covers 1 GB/h [S1], [S11]; 0.5 GB per million | 0.003 |
| Egress | $0.09/GB first 10 TB [S1]; 0.3 GB per million | 0.027 |
| Global Accelerator (if used) | $0.015/GB DT-Premium [S1] | 0.0045 |
| Query logs, Firehose **batched** to ≥5 KB records, + Parquet conversion | ($0.035 + $0.021)/GB [S1] × 0.15 GB | 0.008 |
| S3 + Athena | Parquet is compressed; $5/TB scanned [S1] | <0.001 |
| **Total** | | **≈ $0.05** |

**Three cost traps the model exposes**
1. **Firehose bills each record rounded up to 5 KB** [S19]. Sending one 150 B log line per query costs 5 KB × $0.035/GB = **$0.175 per million**, 3× the whole data plane. Batch on the node.
2. **CloudWatch Logs at $0.5985/GB** [S1] would cost $0.09 per million for the same lines. Use it for operational logs, not query logs.
3. **Egress is the largest line.** Response size, and so EDNS padding and HTTP/2 framing, is the lever.

**Fixed baseline.** Per region: one NLB ($0.02646/h) + 2 × c7g.large ($0.0859/h) + 2 public IPv4 ($0.005/h) ≈ $152/month [S1]. Two regions + GA ≈ **$322/month** before any traffic.

**Against NextDNS**
- **Price.** NextDNS Pro is £1.79/month or £17.90/year with unlimited queries; free is 300k queries/month [S18] (GBP page; USD not checked).
- **Margin per user.** At 10k queries/day, £17.90/year is about **£4.90 per million queries**, against roughly $0.05 of marginal AWS cost.
- **Break-even.** $322 is about £255 at an assumed $1 = £0.79. At £1.49/month per annual subscriber, the fixed baseline is covered by about 170 subscribers (my arithmetic, ignoring VAT and payment fees).
- **What actually limits margin:** free-tier users, support, list curation, and running in 100+ locations. NextDNS says "132 server locations" [S20]. Whether those are anycast or on which provider is **(unverified)**. I would not claim they run on AWS.

---

## 10. Query-log analytics, privacy and retention

**Pipeline**

```
node: batch log lines in memory (≤1 s or ≤1 MB) ─> Firehose Direct PUT ─> Parquet ─> S3
  s3://logs/retention=<class>/dt=YYYY-MM-DD/hour=HH/   (Athena partition projection)
dashboards: hourly Athena CTAS / scheduled query ─> per-profile aggregates ─> DynamoDB
```

**Why not a time-series database?**
- The dashboard questions are "top domains for profile X". That is high-cardinality (profile × domain), which time-series stores handle badly.
- Timestream for InfluxDB also starts at $0.14/hour per instance [S1].
- S3 + Athena is pay-per-scan.
- Per-profile aggregates in DynamoDB make dashboards single-digit-millisecond reads, so no dashboard view triggers an Athena query.

**Privacy by design**
- Log the profile ID, never the client IP. Drop it at the node; keep only a truncated /24 for abuse, and only in operational metrics.
- **Retention is a profile setting** (none / 1 h / 1 day / 7 days / 30 days), implemented as an S3 prefix per retention class with a lifecycle rule. "None" means the node never sends to Firehose at all.
- The default is 7 days, as in design.md §3. Pi-hole keeps 91 and AGH 90.
- **Right to erasure** inside Parquet files is hard. Either partition so that deletion is "drop the profile's prefix", or use Iceberg tables with row-level deletes. That is an open decision; I haven't measured either.
- **Data residency.** Logs stay in the region that served the query. An EU-only profile pins log delivery to the EU region.

---

## 11. Multi-region failover

**The data plane is stateless per region.** Each region needs only:
- the profile snapshot and its stream (global tables);
- the list manifest (S3, a per-region bucket fed by the same pipeline);
- its own Firehose.

No request path crosses regions.

| Failure | Detection | What clients see | Mitigation |
|---|---|---|---|
| One instance dies | NLB health check | Connections on it reset; reconnect to another target | ASG min 2 per AZ (Track B test: kill one mid-load, count failures) |
| One AZ lost | NLB cross-zone | Brief reconnects | 2+ AZs per region |
| Whole region down | Route 53 health check / GA endpoint health | Up to TTL + connection lifetime (R53), or faster (GA, **unverified** seconds) | Second region at ≥50% headroom, or accept a brief brownout |
| Everything down | — | **iOS with `AllowFailover`** falls back to system DNS: unfiltered, but online [S2]. **Android strict Private DNS has no fallback.** That means "no internet". | Fail-open on iOS by design; tell Android users how to revert (design.md §6) |
| Bad list or config push | Block-rate / SERVFAIL anomaly | Over-blocking | Canary region, manifest rollback (§6) |

**The deliberate stance.** A DNS filter should **fail open, unfiltered, rather than closed, offline**, where the client lets us choose. Losing ads for an hour is better than losing the internet for an hour.

---

## 12. Mapping to the tracks in design.md

| Stage | Users | Shape | $/month |
|---|---|---|---|
| **A0** (running today) | 1 laptop | launchd daemon on 127.0.0.1:53 | 0 |
| **A1** | 5 | One t4g.nano, Let's Encrypt via Route 53 DNS-01 with an instance role; state in local files | ≈ $8 (design.md) |
| **B** | 50–50,000 | NLB passthrough, 2-AZ ASG, DynamoDB, S3 list pipeline, Firehose logs | ≈ $40–45 idle (design.md) |
| **C** (this doc) | 1M+ | B in ≥2 regions; global tables + stream fan-out; merged list index; Route 53 latency → GA; per-profile retention | ≈ $322 fixed + ≈ $0.05 per million queries |

Each stage adds exactly the components whose absence would fail at the next order of magnitude. Nothing here requires rewriting `Resolve()`.

---

## 13. What I would deliberately not build

| Not building | Why |
|---|---|
| Our own anycast/BGP network | Global Accelerator gives anycast as a service. Own PoPs are NextDNS's moat and cost, not a v1 problem. |
| A shared cache tier (ElastiCache) | ~1,000× slower than an in-process hit (§7); regional recursion is the better lever |
| Our own recursive resolver at launch | Forward to Quad9 until misses dominate cost or latency, then Unbound per region |
| DNSSEC validation in the filter | Pass the DO bit through (design.md §7); validation belongs to the recursive tier |
| DoQ / DoH3 | No client we target lets a user enter them. Android's DoH3 is for hard-coded providers only [S5]. |
| Kubernetes | One static binary on an ASG; EKS adds a control plane and cost for no benefit at this size |
| Shield Advanced | $3,000/month [S1]; Shield Standard plus a TCP-only surface first |
| ML domain classification, parental-control categories, native apps | Product features, not infrastructure. Lists from HaGeZi and others are the curation. |
| Multi-cloud | Doubles ops for a resilience gain that multi-region already gives |

---

## 14. Verified vs unverified summary

**Verified today**
- NLB TCP passthrough, NLB TLS termination, NLCU dimensions, client IP preservation rules [S10–S12].
- iOS payload availability and deprecation, cellular scope, `AllowFailover` iOS 26 [S2–S3].
- Android Private DNS is a hostname over DoT [S4–S5].
- Let's Encrypt DNS-01 for wildcards, rate limits [S7–S8].
- All prices [S1].
- NextDNS price and location count [S18], [S20].
- CISA amplification factor [S17].

**Inferred, not stated by AWS**
- The NLB TLS listener does not pass the client's SNI to targets. Follows from termination [S10]; no AWS sentence says it.

**Unverified**
- NextDNS official config-ID scheme (forum only [S6]); whether NextDNS uses anycast.
- GA failover time in seconds.
- Global-tables and Streams lag figures.
- Field parity between the old and declarative Apple DNS payloads.
- LE 2027/2028 lifetime dates (via a summariser [S9]; re-check).
- AdGuard DNS pricing (page 404).

**Assumptions to replace with measurements**
- 10k queries/user/day; bytes per query; 3k encrypted qps per vCPU.
- 1 KB per profile; ElastiCache RTT.
- **First measurement to run:** `dnsperf`/`flamethrower` with DoH/DoT from a separate host against a c7g instance. That one number moves the compute line.

---

## Sources (all accessed 2026-12-11)

- [S1] AWS Price List bulk API, eu-west-2 offer files (`https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/<Offer>/current/eu-west-2/index.json`) for ELB, EC2, VPC, data transfer, Firehose, Kinesis, S3, Athena, DynamoDB, CloudWatch, Timestream. Global Accelerator, Route 53 and Shield use the global offer files. The human pages are at `aws.amazon.com/<service>/pricing/`. The Firehose London Direct PUT row ($0.035/GB) is the feed's `EUW2-BilledBytes` row, which I couldn't cross-check against the page (it shows Ohio).
- [S2] Apple, DNSSettings payload: https://developer.apple.com/documentation/devicemanagement/dnssettings, with its data dictionary at https://developer.apple.com/tutorials/data/documentation/devicemanagement/dnssettings/dnssettings-data.dictionary.json (availability iOS 14.0–27.0, `deprecatedAt: "27.0"`, `AllowFailover` iOS 26+, cellular scope when installed manually).
- [S3] Apple, declarative DNS settings: https://developer.apple.com/documentation/devicemanagement/networkdnssettings (`com.apple.configuration.network.dns-settings`, iOS 27.0+).
- [S4] Android Developers Blog, "DNS over TLS support in Android P", 13 Apr 2018: https://android-developers.googleblog.com/2018/04/dns-over-tls-support-in-android-p.html
- [S5] Google Security Blog, "DNS-over-HTTP/3 in Android", 19 Jul 2022: https://security.googleblog.com/2022/07/dns-over-http3-in-android.html
- [S6] NextDNS help forum (community, not official docs): https://help.nextdns.io/t/g9hlpql/dns-over-tls-certificate-validation-hostname
- [S7] Let's Encrypt, Challenge Types: https://letsencrypt.org/docs/challenge-types/
- [S8] Let's Encrypt, Rate Limits (updated 5 Aug 2026): https://letsencrypt.org/docs/rate-limits/
- [S9] Let's Encrypt, "From 90 to 45", 2 Dec 2025: https://letsencrypt.org/2025/12/02/from-90-to-45.html; and https://letsencrypt.org/docs/cert-lifetimes/
- [S10] AWS, Listeners for your Network Load Balancers: https://docs.aws.amazon.com/elasticloadbalancing/latest/network/load-balancer-listeners.html
- [S11] AWS, Elastic Load Balancing pricing (NLCU dimensions): https://aws.amazon.com/elasticloadbalancing/pricing/
- [S12] AWS, NLB target group attributes (client IP preservation): https://docs.aws.amazon.com/elasticloadbalancing/latest/network/edit-target-group-attributes.html; and Global Accelerator client IP preservation: https://docs.aws.amazon.com/global-accelerator/latest/dg/preserve-client-ip-address.html
- [S13] AWS Networking blog, "Configuring client IP address preservation with a Network Load Balancer in AWS Global Accelerator": https://aws.amazon.com/blogs/networking-and-content-delivery/configuring-client-ip-address-preservation-with-a-network-load-balancer-in-aws-global-accelerator/
- [S14] AWS Networking blog, "Improving real-time communication (RTC) client experience with AWS Global Accelerator" ("Global Accelerator supports both TCP and UDP protocols"): https://aws.amazon.com/blogs/networking-and-content-delivery/improving-real-time-communication-rtc-client-experience-with-aws-global-accelerator/
- [S15] AWS, Route 53 pricing: https://aws.amazon.com/route53/pricing/
- [S16] AWS, Global Accelerator pricing: https://aws.amazon.com/global-accelerator/pricing/
- [S17] CISA, Alert TA14-017A "UDP-Based Amplification Attacks" (DNS 28 to 54): https://www.cisa.gov/ncas/alerts/TA14-017A
- [S18] NextDNS pricing (page served GBP): https://nextdns.io/pricing
- [S19] AWS, Amazon Data Firehose pricing (5 KB increments): https://aws.amazon.com/firehose/pricing/
- [S20] NextDNS home page ("132 server locations"): https://nextdns.io/
- [S21] RFC 9000 (QUIC), §8 "Address Validation" (the 3× anti-amplification limit): https://www.rfc-editor.org/rfc/rfc9000.html#section-8
