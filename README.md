# dns-sinkhole

A small DNS resolver that blocks ad and tracker domains, subdomains included, before they leave the network.

> Work in progress. Encrypted DNS for phones (DoH/DoT), per-user tokens and a web page are next; see [docs/design.md](docs/design.md).

## How it works

Each query goes through these checks in order:

1. The allowlist always wins.
2. The blocklist is checked by suffix, so listing `doubleclick.net` also blocks `stats.g.doubleclick.net`. Hosts-file entries match exactly, as in AdGuard Home.
3. Blocked names get `0.0.0.0` / `::` (other record types get an empty answer), with a 10-second TTL and the EDNS "Blocked" error code.
4. Everything else is forwarded to an upstream resolver over DNS-over-HTTPS (Quad9 by default). The client's subnet is never sent.
5. Answers that alias a tracker through a CNAME are blocked too.
6. Answers are kept in a bounded cache whose TTLs count down.

The blocklist is HaGeZi Multi PRO by default. It is refreshed every 24 hours in place, and on `SIGHUP`. A failed download, an HTML error page, an empty file or a list under `--min-domains` is rejected and the previous list stays live. The last good copy is kept on disk for the next start.

## Quick start

```
make run
```

In another shell:

```
dig @127.0.0.1 -p 8053 example.com               # resolves normally
dig @127.0.0.1 -p 8053 stats.g.doubleclick.net   # 0.0.0.0
```

Metrics are at `http://127.0.0.1:9090/metrics`.

## Configuration

| Flag | Default | Purpose |
|---|---|---|
| `--listen` | `127.0.0.1:8053` | Plain DNS, UDP and TCP. Don't expose it to the internet. |
| `--metrics-listen` | `127.0.0.1:9090` | Prometheus |
| `--upstream` | `https://dns.quad9.net/dns-query` | DoH URL or `host:port` |
| `--blocklist` | HaGeZi Multi PRO | Path or URL; domain, hosts or `\|\|x^` format |
| `--list-cache` | `./blocklist.cache` | Last good download |
| `--allowlist` | `./allowlist.txt` | Optional, one domain per line |
| `--min-domains` | `1000` | Reject smaller lists |
| `--refresh` | `24h` | Blocklist refresh interval |
| `--verbose` | `false` | Log blocks and upstream errors |

## Testing

```
make test
make bench
```

## License

MIT
