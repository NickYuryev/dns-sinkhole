# dns-sinkhole: design

> **Scope decision (2026-12-11): the MVP is laptop mode only (Track A0).** The Mac uses the sinkhole as its own DNS on any network. Phones, DoH/DoT, tokens and AWS (A1, Track B) are deferred. Everything below still describes the full design.
>
> Laptop-mode facts found while building it:
> - macOS refuses an unprivileged bind on `127.0.0.1:53`, so it runs as a root launchd daemon, as AdGuard Home does on macOS.
> - Once it is the system resolver it can't look up its own upstream's name. The upstream is therefore `https://9.9.9.9/dns-query`, which is valid because Quad9's certificate lists the IP.
> - After a reboot the blocklist host can't be resolved until the server is listening. Startup uses the cached list and retries every minute.

Status: draft, 2026-12-11. Nothing in here is built yet. Facts marked **(verified)** were read from primary docs or source on 2026-12-11; **(unverified)** means a secondary source or memory, to be checked during the build.

---

## 1. Problem, solution, user

**User.** Someone who wants ads and trackers blocked on their phone *everywhere*: on 4G and other people's Wi-Fi, not only at home. They don't want to install an app, and they don't want a third party seeing their browsing history. Concretely: me, my household, a few friends. Five people, tens of thousands of lookups a day.

**Headache today.**
- Apps and mobile sites load ad and tracking domains. Most of those are subdomains: `stats.g.doubleclick.net`, not `doubleclick.net`.
- Pi-hole or AdGuard Home at home only protects you on home Wi-Fi.
- NextDNS and AdGuard DNS work everywhere, but a third party then logs every domain you visit.
- When the blocker breaks a site you need, an ordinary user has no way to see why or to unblock it.

**Solution.**
- A private resolver on infrastructure you control. Phones reach it over encrypted DNS: DoH on iOS, DoT on Android. It is set up with one profile or one hostname, and no app is installed.
- Each person gets their own token, so the server knows whose phone asked. That gives you per-person stats and a resolver that strangers can't use.
- A small web page shows what's being blocked and which domains your phone contacts most, and lets you allowlist a domain with one click.

**What it is not.** It is not "better than AdGuard Home"; AdGuard Home can do most of this already. The point is a small, self-hosted resolver where every behaviour on the label is tested, designed by copying what Pi-hole, AdGuard Home and NextDNS learned the hard way.

---

## 2. What the current code does vs. the label

These are confirmed by reading or running the code on `main` (`ff9cf30`):

| # | Problem | Effect |
|---|---|---|
| 1 | Exact-match blocklist only | `stats.g.doubleclick.net` resolves while `doubleclick.net` is blocked. Most ad traffic gets through. |
| 2 | UDP listener only, no TCP | Large answers are truncated and the client's TCP retry gets "connection refused". |
| 3 | Upstream is plain UDP, and the TC (truncated) bit is not retried over TCP | Large answers come back truncated even from upstream. |
| 4 | Cached answers keep their original TTL | Clients get a stale TTL on every hit. A 300 s record served at second 299 still says 300. |
| 5 | Cache is unbounded (`go-cache`) | Random-subdomain queries grow memory without limit. That's a cheap DoS. |
| 6 | Cache is checked *before* the blocklist | After a list change, already-cached answers for newly blocked domains keep resolving. |
| 7 | `curl -sL` with no `-f`, then a restart | An error page can become the blocklist. The restart takes DNS down for the network. |
| 8 | `http.Get` has no timeout, and the temp file is never removed | A hung download hangs startup, and temp files pile up. |
| 9 | Metrics on `:9090`, all interfaces | Anyone who can reach the box can read the metrics. |
| 10 | Plain DNS on port 53, no auth, no rate limit | On a public host this is an open resolver, usable for amplification attacks. |
| 11 | No allowlist, no UI, no per-client view | When a site breaks, the user can do nothing. |

The old Bloom filter plus sorted slice was replaced by a hash set walked label by label for suffix lookups (`blocklist.go`): about 150 ns a lookup on a 250k list (`docs/evidence/throughput.md`).

---

## 3. Lessons copied from the incumbents

| Area | What they do | Source | We do |
|---|---|---|---|
| List updates | AdGuard Home downloads to a temp file, rejects non-200 responses and HTML (`ErrHTML`), and renames over the old file only on success. Pi-hole builds a temp DB, swaps it as "the last step", keeps the previous DB, and on download failure reuses the cached list. | AGH `filter.go`, `rulelist/parser.go`; Pi-hole `gravity.sh` **(verified)** | The same: temp file, reject non-200, empty, HTML or `< N` domains, then an atomic pointer swap in memory. Never restart to reload. |
| Block answer | Pi-hole defaults to NULL (0.0.0.0 / ::) and says NXDOMAIN makes clients retry more. Block TTL is 2 s, so allowlisting takes effect quickly. AGH also defaults to 0.0.0.0, with a block TTL of 10 s. | Pi-hole blockingmode doc, AGH `config.go` **(verified)** | Return 0.0.0.0 / :: for A and AAAA, NODATA for other types (including HTTPS/type 65), TTL 10 s, plus the EDNS extended error "Blocked" (15). |
| Matching | AGH: `||x^` blocks x and its subdomains; hosts-style entries are exact. Allow rules `@@` beat block rules. | AGH filtering syntax **(verified)** | Default list: HaGeZi Multi PRO in *wildcard domains* format, matched by suffix. Hosts-format lists are matched exactly, as AGH does. The allowlist always wins. |
| CNAME cloaking | Pi-hole (`CNAMEdeepInspect`, on by default) and AGH check CNAME targets in the answer against the lists. | Pi-hole configfile doc, AGH `filter.go` **(verified)** | Check every CNAME target in the upstream answer. If any is blocked, answer as blocked. |
| Client ID | AGH: DoH `/dns-query/<id>`, DoT `<id>.example.org` via SNI (needs a wildcard cert). NextDNS works the same way. | AGH Clients wiki **(verified)**; NextDNS **(unverified)** | The same. An unknown or missing token is refused. That alone makes it not an open resolver. |
| Abuse | AGH: 20 qps per /24 subnet, `refuse_any` on by default. Pi-hole: 1000 queries per 60 s per client. | AGH wiki, Pi-hole configfile **(verified)** | Per-token limit of 1000/min; REFUSED for ANY; port 53 never public. |
| Special names | Pi-hole answers NXDOMAIN for `use-application-dns.net`, which turns off Firefox's automatic DoH. Apple says networks can block Private Relay with NXDOMAIN for `mask.icloud.com` and `mask-h2.icloud.com`. | Pi-hole configfile, Apple Private Relay page **(verified)** | NXDOMAIN for the Firefox canary. Private Relay: leave it alone by default and document it (see §6). Blocking it from a remote resolver is reported not to work reliably, and to break Mail. |
| Query log | Pi-hole keeps 91 days; AGH 90 days with an `anonymize_client_ip` option. | **(verified)** | 7 days by default, since less data means less to leak. Per-token, never IP-based. |
| Cache | AGH: 4 MiB cache, optional serve-stale. Pi-hole: 10,000 entries. | **(verified)** | Bounded LRU of about 10k entries, TTL decremented on read, negative answers cached, min TTL 0, max TTL 1 day. |

---

## 4. Client reality (what the phones actually support)

- **iOS / macOS (verified):** the configuration profile payload `com.apple.dnsSettings.managed` (iOS 14+) supports DoH (`ServerURL`, an RFC 8484 template, which can carry a path) and DoT (`ServerName`). *When installed manually, it applies on cellular as well as Wi-Fi.* `AllowFailover` (iOS 26+) lets the phone fall back to normal DNS if our server is down. The payload is deprecated in iOS 27 in favour of the declarative `com.apple.configuration.network.dns-settings`, but still works.
  → We serve a per-user `.mobileconfig` with `ServerURL=https://dns.<domain>/dns-query/<token>` and `AllowFailover=true`. It is unsigned, so install shows a warning. Exact wording **(unverified)**.
- **Android (verified):** Private DNS's hostname mode is DoT only (port 853). DoH3 is used only for a hard-coded list of big providers. There is no user-enterable DoH URL.
  → Android users type `<token>.dns.<domain>`. This needs DoT on 853 **and a wildcard certificate**.
- **Browsers:**
  - Firefox's automatic DoH respects the canary domain.
  - Chrome's automatic mode only upgrades known providers.
  - A user who manually sets a different secure-DNS provider in the browser bypasses us. We can't fix that, so we document it.
- **Windows 11:** custom DoH templates are possible via PowerShell, but the Settings UI is awkward. Desktop is out of scope for v1.

**Design consequence:** we need both DoH and DoT, a domain we own, and a wildcard certificate. Let's Encrypt only issues wildcards through the **DNS-01** challenge (**unverified**, but widely known; to confirm), so the server must be able to write TXT records. The natural fit is a **Route 53 hosted zone ($0.50/mo)** with an IAM permission scoped to that one zone.

---

## 5. Architecture

```
 iPhone ──DoH :443 /dns-query/<token>──┐
 Android ─DoT :853 SNI <token>.dns.d──┤      one Go binary on one small instance
 home LAN ─UDP/TCP :53 (LAN only)─────┤
                                       v
   identify token ─> rate limit ─> special names ─> allowlist ─> blocklist (suffix, hash set)
                                                                     │ miss
                                                         cache (LRU) ┤
                                                                     │ miss
                                     upstream DoH (Quad9 / Cloudflare), no ECS sent
                                                                     │
                                          CNAME-chain check ─> answer ─> query log (per token)
   web UI on :443 (same cert): stats, top blocked, top contacted, allowlist, per-user profile download
   certs: certmagic + Route 53 DNS-01, wildcard *.dns.<domain>, auto-renew in process
   lists: fetch every 24 h -> validate -> atomic swap; the last good list is kept on disk
```

**Why these choices:**
- **One binary, no Redis or Postgres.** Five users don't need a database server. State is the token file, the allowlist and a SQLite or append-only log. Boring is the point.
- **miekg/dns (already used)** gives UDP, TCP and DoT listeners. DoH is about 50 lines over `net/http` (RFC 8484: GET with `?dns=` base64url, POST with `application/dns-message`).
- **certmagic** (Caddy's cert library) handles ACME, DNS-01 via the libdns Route 53 provider, and renewal, all in process. This saves building cert renewal ourselves. That's taking the incumbents' lesson rather than writing it.
- **Upstream over DoH,** so the hosting provider's network doesn't see plaintext queries either. ECS (EDNS Client Subnet) is stripped so the user's location isn't leaked upstream.

### Hosting (eu-west-2, prices verified 2026-12-11)

| Option | $/mo | Notes |
|---|---|---|
| **EC2 t4g.nano + public IPv4 + 8 GB gp3** | about $3.43 + $3.65 + about $0.70 = **about $8** | Has an **instance role**, so the Route 53 DNS-01 permission needs no long-lived keys. EC2 auto-recovery on a status-check alarm. |
| Lightsail $5 bundle (IPv4 included) | **$5** | Cheapest. But Lightsail instances have no IAM role, so certmagic needs a static IAM access key on the box. |
| Add an NLB for TLS | +$24 | Not worth it for five users. |
| DoH on Lambda | about $0.30 | No DoT (no raw TCP) and no persistent cache, so Android is impossible. It can't be the whole solution. |
| Route 53 zone + domain | $0.50 + domain about $3–15/yr | Needed for the wildcard cert either way. |

**Recommendation:** EC2 t4g.nano. The extra $3/mo buys no static credentials on the box, plus auto-recovery. Terraform for everything, with port 53 closed in the security group and only 443 and 853 open.

### Two tracks, one binary

The code is the same in both tracks. Only the deployment and two config switches differ: where certificates come from, and where tokens and the allowlist are stored.

**Domain.**
- Both `coulddrinks.com` and `drinkcould.co.uk` are live. Each has a Squarespace website and mail (Google Workspace and Outlook), and DNS sits on Squarespace/Google nameservers.
- We don't touch either apex. We **delegate one subdomain, `dns.coulddrinks.com`**, to a Route 53 hosted zone with 4 NS records added at Squarespace. The website and mail are unaffected. Route 53 owns only that subdomain, which is all the wildcard certificate needs.
- Names:
  - iPhone: `https://dns.coulddrinks.com/dns-query/<token>`
  - Android: `<token>.dns.coulddrinks.com`
  - Certificate: `dns.coulddrinks.com` + `*.dns.coulddrinks.com`
- ⚠ `coulddrinks.com` registry expiry is **2027-01-30**. Make sure it auto-renews.

**Track A: low budget, runs 24/7 (build now, use daily)**

| Mode | Where | Who it protects | Cost |
|---|---|---|---|
| A0 laptop | Your Mac. Listens on `127.0.0.1:53`, macOS DNS set to it. | The laptop itself, on any network (it travels with you). Also LAN devices while at home, if you point them at the laptop. | $0 |
| A1 always-on | One EC2 t4g.nano in eu-west-2. certmagic gets the wildcard cert via Route 53 DNS-01 using the instance role. State lives in local files with a nightly snapshot. | Phones anywhere, 24/7. | about $8/mo + $0.50 zone |

- **Why the laptop alone can't serve phones:** it has no public IP and it sleeps. A tunnel such as Tailscale could reach it, but a sleeping laptop means phones lose DNS. That's exactly the pre-mortem's "no internet" failure. So A0 is for the laptop and A1 is for phones.
- **`make demo`** remains the no-cloud, no-domain path for trying it out: localhost plus a self-signed DoH certificate, with the same UI.

**Track B: higher budget, highly available (spin up about Dec 19–23, then destroy)**

```
 Route 53 (dns.coulddrinks.com, health-checked)
        │
   NLB, 2 AZs ── TCP passthrough 443 + 853 (so the instance still sees SNI and the path token)
        │
   ASG, min 2 t4g.nano across 2 AZs ── same binary; TLS on the instance
        │            │
        │            └─ tokens + allowlist: DynamoDB (on-demand), read every 10 s
        ├─ certificate: issued once by a renewal job, stored in Secrets Manager, pulled at boot
        ├─ blocklist: EventBridge daily -> Lambda validates -> S3 (versioned); instances poll the ETag
        └─ query logs: CloudWatch Logs -> (optional) Firehose -> S3 -> Athena for "top domains per user"
 Teardown: EventBridge Scheduler auto-destroy, reusing the budget-governor pattern
```

- **The key design point: why the NLB passes TCP through instead of terminating TLS.** If the NLB terminates TLS, the instance never sees the SNI hostname, so the Android `<token>.` identity is lost **(unverified: confirm the NLB TLS listener doesn't forward SNI)**. DoH alone could sit behind an ALB with ACM, since the path survives, but that means two load balancers. Passthrough keeps one.
- **Cost:**
  - NLB about $24/mo + 2 × t4g.nano about $7 + NLB IPv4 addresses (2 AZs) about $7.30 + DynamoDB, S3 and Lambda at pennies ≈ **$40–45/mo**.
  - That's **about $6 for 4 days**.
- **What it shows that Track A can't:**
  - surviving an AZ or instance failure (a test: kill an instance mid-`dnsperf`, count failed queries)
  - a validated blocklist pipeline outside the request path
  - per-user analytics without a database server
- **What it costs in complexity:**
  - shared state
  - certificate distribution
  - a 2–3× larger Terraform
  - For five users, Track A is the right answer. Track B is the answer to "what would you change for 50,000 users?", which is a different problem.

---

## 6. Pre-mortem: it's Dec 23, what broke?

| Failure | Why it would happen | Mitigation |
|---|---|---|
| **Phone has "no internet"** | The server is down and Android strict Private DNS has no fallback. | iOS profile sets `AllowFailover`. EC2 auto-recovery plus a CloudWatch alarm on an external health probe. The README tells Android users how to switch back. |
| Cert expired | Renewal failed silently. | certmagic renews at about 30 days left. A `/healthz` reports the cert's days-to-expiry, and an alarm fires below 14. |
| Blocklist update blanked blocking | GitHub served an error or empty page. | Validation (§3) plus keeping the last good list. A test feeds HTML and an empty body. |
| A site the user needs is broken | False positive in the list. | One-click allowlist in the UI, effective within 10 s (the block TTL). |
| Safari still shows trackers | iCloud Private Relay is on and bypasses us. | Document it. The UI shows "no queries from this device in the last hour" so the user notices. |
| Port 853 blocked on some Wi-Fi | Captive or corporate networks. | Android falls back only in opportunistic mode. Document it. iOS uses 443, which is rarely blocked. |
| Token leaked | Shared screenshot of the profile. | Rotate the token from the UI. Rate limit per token. |
| Someone clones it and it doesn't start | Needs a domain and cloud. | A `make demo` local mode: plain UDP/TCP on localhost plus a self-signed DoH, with the same UI and no domain needed. |
| README claims outrun the code | Docs written ahead of the work. | An evidence table (§8). No number goes in the README without a file behind it. |

---

## 7. Definition of done

**v1 is done when each of these passes and the evidence is committed under `docs/evidence/`.**

*Blocking does what the label says*
1. With `doubleclick.net` on the list, `stats.g.doubleclick.net` returns `0.0.0.0`. *(unit + `dig`)*
2. An allowlisted subdomain of a blocked parent resolves. The allowlist wins. *(unit)*
3. A CNAME-cloaked tracker (an allowed name whose CNAME target is blocked) is blocked. *(unit with a fake upstream)*
4. A large answer (for example a big TXT record) resolves over UDP via TC→TCP, and over TCP, DoH and DoT. *(integration)*

*Safe operations*

5. Feeding the updater a 500, an HTML page, an empty body or a 10-line list leaves the old list active and logs a reason. *(unit)*
6. A list reload under 1k qps load drops zero queries. *(load test with `dnsperf` or k6)*
7. The cache is bounded: 1M random subdomains keep RSS under a set limit. TTLs count down. *(test)*

*Not an open resolver*

8. DoH without a valid token returns 401 or REFUSED. DoT with an unknown SNI token is refused. Port 53 is unreachable from the internet. *(integration + external `nmap` against the deployed host)*
9. More than 1000 queries a minute per token gets REFUSED. ANY gets REFUSED. *(test)*

*Real phones, real networks*

10. An iPhone on **4G**, with the profile installed: a chosen news site loads, the UI shows that phone's queries climbing and the share blocked. Before/after screenshots or screen recording.
11. An Android phone with Private DNS set to `<token>.dns.<domain>`: the same check.
12. A domain allowlisted in the UI resolves on the phone within about 10 s.
13. Stop the server, and the iPhone keeps browsing (failover). Restart it, and the phone uses it again.

*Ops*

14. `terraform apply` from clean gives a working host. `terraform destroy` leaves nothing billable. The cost per month is written down from the actual bill, not an estimate.
15. Cert renewal is tested against Let's Encrypt staging.

**Out of scope for v1:** DoQ, local DNSSEC validation (we pass the DO bit through), multi-region or HA, a Windows or desktop guide, a native app.

---

## 8. Evidence table (fill in as results land)

| Claim | Evidence file | Status |
|---|---|---|
| Blocks subdomains of listed domains | test 1 | todo |
| Works on iOS and Android over 4G | `docs/evidence/phone-*.md` | todo |
| Not an open resolver | `docs/evidence/exposure.md` (nmap output) | todo |
| N domains blocked | log line at load, with the list name and date | todo |
| Throughput / latency | `docs/evidence/load.md` | todo |
| $X/month on AWS | the billing console line | todo |

---

## 9. Build order

1. Correctness core: suffix match, allowlist, block answers, bounded TTL-correct cache, TCP listener, upstream DoH with TC handling, safe reload. Done when tests 1–7 pass. *This alone fixes everything in §2 except the UI and exposure.*
2. Encrypted front doors and tokens: DoH handler, DoT listener, SNI and path token, rate limit, `make demo` with a self-signed cert. Done when tests 8–9 pass locally.
3. UI: stats, top domains per token, allowlist, profile download.
4. AWS: Terraform (EC2, security group, IAM role scoped to one hosted zone, Route 53, alarms), certmagic DNS-01. Done when tests 10–15 pass.
5. Evidence, then the README rewrite.

The build steps run as two parallel tracks:
- Steps 1–3 are shared code and unlock A0 (laptop) immediately.
- Step 4 is A1.
- Track B is Terraform plus small state adapters (DynamoDB, Secrets Manager, S3 list source). It is written alongside, applied about Dec 19, and destroyed after the 23rd.

## 10. Open decisions

- ~~Domain~~: use `dns.coulddrinks.com`, delegated to Route 53. This needs 4 NS records added at Squarespace by you.
- **A1 on EC2 (about $8/mo, recommended) or Lightsail (about $5/mo, static key on the box).**
- **Blocklist default:** HaGeZi Multi PRO (about 235k entries, suffix semantics, CNAME-optimised) or HaGeZi Light (about 91k entries, fewer false positives).
