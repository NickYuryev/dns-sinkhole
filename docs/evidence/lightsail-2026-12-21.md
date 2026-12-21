# Lightsail demo, 21 December 2026

A short-lived deployment to check the server build on a real cloud host.

| Item | Value |
|---|---|
| Server | Lightsail Nano (`nano_3_0`, 512 MB, $5/month billed hourly), Debian 12, eu-west-2a, IPv4 only |
| Binary | linux/amd64 build of the code in `08d920c`, SHA-256 `d1eeae9b…`, same hash on the server |
| Service | `deploy/sinkhole.service` with a drop-in that listens on the private IP (systemd-resolved holds 127.0.0.53:53) |
| Firewall | Ports 22/tcp, 53/udp and 53/tcp, open to one home IPv4 address (/32). No IPv6 rules. |
| Auto-delete | One-time EventBridge schedule, 2026-12-23 23:59 Europe/London, calling `lightsail:DeleteInstance` with a role allowed only that action on this instance |

## Tests, run with `dig` from a Mac at the allowed address

| Test | Result |
|---|---|
| Listed name, A / AAAA | `0.0.0.0` / `::`, TTL 10 |
| Subdomain of a listed name | blocked |
| Listed name, type 65 (HTTPS) | NOERROR, no answers |
| Blocked answers carry EDE 15 (Blocked) | yes |
| Blocked and allowed names over TCP | same answers as UDP |
| Allowed name | resolves, AD flag set |
| Reboot | service back by itself, 240,143 domains loaded |

- Round trip from the Mac, 40 queries each: blocked p50 10 ms, p95 13 ms; allowed (cached) p50 11 ms, p95 15 ms.
- Time inside the server: 43 blocked A queries averaged about 0.011 ms, 42 cache hits about 0.019 ms. So the round trip is nearly all network.
- Memory: 46.9 MB resident.

## Limits

- `doubleclick.net` itself is not blocked: the list has many of its subdomains, not the bare domain.
- The firewall was read back from the Lightsail API. It wasn't probed from a second address.
- The deletion hasn't fired yet and wasn't rehearsed. IAM policy simulation allows the delete call and implicitly denies `lightsail:CreateInstances`.
- Blocked answers don't set the RA flag, so `dig` prints "recursion requested but not available". Allowed answers do set it.
- 40-query samples at idle say nothing about throughput or p99.
