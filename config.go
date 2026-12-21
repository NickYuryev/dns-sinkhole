package main

import (
	"flag"
	"time"
)

const defaultBlocklist = "https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard/pro-onlydomains.txt"

type Config struct {
	Listen        string
	MetricsListen string
	Upstream      string
	Blocklist     string
	ListCache     string
	Allowlist     string
	CustomList    string
	MinDomains    int
	Refresh       time.Duration
	Verbose       bool
}

func parseFlags() Config {
	var c Config
	flag.StringVar(&c.Listen, "listen", "127.0.0.1:8053", "address for plain DNS (UDP and TCP); never expose this publicly")
	flag.StringVar(&c.MetricsListen, "metrics-listen", "127.0.0.1:9090", "address for Prometheus metrics")
	flag.StringVar(&c.Upstream, "upstream", "https://9.9.9.9/dns-query", "upstream resolver: a DoH URL or host:port (an IP URL needs no lookup, so it works when this server is the system resolver)")
	flag.StringVar(&c.Blocklist, "blocklist", defaultBlocklist, "path or http(s) URL of the blocklist (domains, hosts or ||x^ format)")
	flag.StringVar(&c.ListCache, "list-cache", "./blocklist.cache", "where the last good downloaded blocklist is kept")
	flag.StringVar(&c.Allowlist, "allowlist", "./allowlist.txt", "domains that are never blocked, subdomains included (optional file)")
	flag.StringVar(&c.CustomList, "custom-blocklist", "", "your own domains to block, on top of the blocklist (optional file)")
	flag.IntVar(&c.MinDomains, "min-domains", 1000, "reject a blocklist smaller than this")
	flag.DurationVar(&c.Refresh, "refresh", 24*time.Hour, "how often to re-download the blocklist")
	flag.BoolVar(&c.Verbose, "verbose", false, "log blocked queries and upstream errors")
	flag.Parse()
	return c
}
