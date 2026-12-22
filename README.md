# dns-sinkhole

A small DNS resolver that blocks ad and tracker domains, subdomains included, before they leave the network.

It is one Go program with two ways to run it:

- **[On a Mac](#laptop-mode-macos)**, as that Mac's own DNS on any network, with a small app to switch it on and off and watch lookups live. This is the everyday setup.
- **[On a server](#on-a-server-aws-lightsail)**, tested on AWS Lightsail in December 2026 as a short-lived demo.

Serving phones over DoH/DoT is designed but not built; see [docs/design.md](docs/design.md).

## How it works

```mermaid
flowchart LR
    Q["DNS query"] --> A["Allowlist"]
    A -- "not listed" --> B["Blocklist"]
    A -- "listed" --> C["Cache"]
    B -- "not listed" --> C
    C -- "miss" --> U["Quad9<br>over HTTPS"]
    U --> N["Alias check"]
    B -- "listed" --> X(["Blocked<br>0.0.0.0 or ::"])
    N -- "tracker" --> X
    C -- "hit" --> R(["Answer"])
    N -- "clean" --> R
```

Each query goes through these checks in order:

1. The allowlist always wins.
2. The blocklist is checked by suffix, so listing `doubleclick.net` also blocks `stats.g.doubleclick.net`. Hosts-file entries match exactly, as in AdGuard Home.
3. Blocked names get `0.0.0.0` / `::` (other record types get an empty answer), with a 10-second TTL and the EDNS "Blocked" error code.
4. Everything else is forwarded to an upstream resolver over DNS-over-HTTPS (Quad9 by default). The client's subnet is never sent.
5. Answers that alias a tracker through a CNAME are blocked too, unless the name you asked for is on the allowlist.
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

## On a server (AWS Lightsail)

The same program runs on a Linux server under systemd. It was deployed to the smallest Lightsail instance on 21 December 2026 and tested from a Mac at home, with deletion scheduled for 23 December. It isn't a public service.

```mermaid
flowchart LR
    M["Mac at home"] -- "DNS, port 53" --> F
    subgraph AWS["AWS, London (eu-west-2)"]
        F["Lightsail firewall<br>one home address only"] --> S
        subgraph L["Lightsail Nano, Debian 12"]
            S["sinkhole<br>systemd service"]
        end
        E["EventBridge Scheduler<br>one-time delete"] -. "deletes the instance" .-> L
    end
    S -- "allowed names, HTTPS" --> Q["Quad9"]
    G["Blocklist on GitHub"] -- "every 24 hours" --> S
```

| Part | What was used |
|---|---|
| Server | Nano instance: 512 MB, IPv4 only, $5 a month billed hourly |
| Access | Ports 22 and 53 open to a single home address |
| Service | [`deploy/sinkhole.service`](deploy/sinkhole.service): runs as an unprivileged user, restarts on failure, starts at boot |
| Clean-up | A one-time schedule whose IAM role can only delete this instance |

Measured from the Mac, with 40 lookups of each kind on an idle server:

| | Median | 95th percentile |
|---|---|---|
| Blocked | 10 ms | 13 ms |
| Allowed, from cache | 11 ms | 15 ms |

Nearly all of that is the network: the server itself spent about 0.02 ms or less on each. It used 47 MB of memory with 240,143 domains loaded, and came back by itself after a reboot. The full results and limits are in [docs/evidence/lightsail-2026-12-21.md](docs/evidence/lightsail-2026-12-21.md).

### Deploy your own

Plain DNS has no passwords, and a DNS server open to everyone gets used in attacks on others. **Before you start the service, limit port 53 (UDP and TCP) and port 22 to your own IP address in the Lightsail firewall.**

1. Create a Debian 12 instance and set those firewall rules.

2. Build for Linux and copy the files over:

   ```
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/sinkhole-linux .
   scp bin/sinkhole-linux deploy/sinkhole.service admin@SERVER_IP:/tmp/
   ```

3. On the server, install it. The unit file listens on localhost, so the drop-in moves it to the server's private address, which Lightsail maps to the public one:

   ```
   sudo install -m755 /tmp/sinkhole-linux /usr/local/bin/sinkhole
   sudo install -m644 /tmp/sinkhole.service /etc/systemd/system/
   sudo mkdir -p /etc/sinkhole /etc/systemd/system/sinkhole.service.d
   sudo touch /etc/sinkhole/allowlist.txt

   PRIVATE_IP=$(hostname -I | cut -d' ' -f1)
   sudo tee /etc/systemd/system/sinkhole.service.d/listen.conf <<EOF
   [Service]
   ExecStart=
   ExecStart=/usr/local/bin/sinkhole --listen=$PRIVATE_IP:53 --list-cache=\${STATE_DIRECTORY}/blocklist.cache --allowlist=/etc/sinkhole/allowlist.txt
   EOF

   sudo systemctl daemon-reload
   sudo systemctl enable --now sinkhole
   ```

4. From your own machine, check it:

   ```
   dig @SERVER_IP example.com                 # resolves normally
   dig @SERVER_IP stats.g.doubleclick.net     # 0.0.0.0
   ```

Delete the instance when you're done, because a stopped one is still billed. Queries to the server aren't encrypted, so your network can still see them. For the design of an encrypted, multi-user version, see [docs/aws-at-scale.md](docs/aws-at-scale.md).

## Configuration

| Flag | Default | Purpose |
|---|---|---|
| `--listen` | `127.0.0.1:8053` | Plain DNS, UDP and TCP. Never open it to the whole internet. |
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
