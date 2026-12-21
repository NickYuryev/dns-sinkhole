# dns-sinkhole

A small DNS resolver that blocks ad and tracker domains, subdomains included, before they leave the network.

> Current version: laptop mode, where a Mac uses it as its own DNS on any network. Serving phones over DoH/DoT comes later; see [docs/design.md](docs/design.md).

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

## Laptop mode (macOS)

```
make laptop-install                         # once; asks for your password
make laptop-on                              # this Mac now resolves through it
make laptop-off                             # your previous DNS settings are back
scripts/laptop.sh status                    # on or off, blocking?, query counts
scripts/laptop.sh allow example.com         # a site broke: never block it
sudo scripts/laptop.sh uninstall            # remove everything
```

`install` adds a launchd daemon on `127.0.0.1:53`. Root is needed because macOS only lets root listen on port 53, which is also how AdGuard Home installs. The daemon does nothing until DNS points at it.

`on` and `off` only flip the Mac's DNS setting, so they need no password. `on` refuses if the daemon isn't answering, saves your current DNS settings, then points every network service at it. `off` puts the saved settings back. The allowlist file is yours, and the daemon re-reads it within 2 seconds of a change.

### The app

```
make app                                    # builds bin/Sinkhole.app; needs Xcode's command line tools
open bin/Sinkhole.app
```

One switch turns blocking on and off. Beside it, the path a lookup takes is drawn live: click any stop to see what went through it, allow or block a name from there, or edit your own lists. "Trace a domain" shows where one name would end up and why. Closing the window leaves blocking as it is.

The window is a small Swift shell around `sinkhole app`, which serves the page on a random loopback port, runs as you rather than root, and exits with the window. It turns away requests from other websites. `./bin/sinkhole app` serves the same page to a browser.

If you installed the daemon before the app existed, run `make laptop-install` again to get the live view and your own blocklist.

For the live view the daemon keeps the last 300 lookups in memory, never on disk. Any program on this Mac can read them at `/status` on the metrics port; nothing outside it can.

Known limits:
- Internal names that only your university or office DNS knows won't resolve while it is on, because queries go to Quad9.
- VPN apps that set their own DNS bypass it.
- Safari with iCloud Private Relay on bypasses it.

## Configuration

| Flag | Default | Purpose |
|---|---|---|
| `--listen` | `127.0.0.1:8053` | Plain DNS, UDP and TCP. Don't expose it to the internet. |
| `--metrics-listen` | `127.0.0.1:9090` | Prometheus |
| `--upstream` | `https://9.9.9.9/dns-query` (Quad9) | DoH URL or `host:port` |
| `--blocklist` | HaGeZi Multi PRO | Path or URL; domain, hosts or `\|\|x^` format |
| `--list-cache` | `./blocklist.cache` | Last good download |
| `--allowlist` | `./allowlist.txt` | Optional, one domain per line |
| `--custom-blocklist` | none | Optional, your own additions, one domain per line |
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
