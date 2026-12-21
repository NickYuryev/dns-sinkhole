package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "app" {
		if err := runApp(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	cfg := parseFlags()
	lists := &Lists{source: cfg.Blocklist, cachePath: cfg.ListCache, allowPath: cfg.Allowlist, customPath: cfg.CustomList, minDomains: cfg.MinDomains}
	degraded := false
	if err := lists.Reload(context.Background()); err != nil {
		if lists.block.Load() == nil {
			log.Fatalf("load blocklist: %v", err)
		}
		// Normal at boot when this server is the system resolver: it can't look up the list's host until it is listening.
		log.Printf("blocklist: %v; using the cached copy, retrying in 1m", err)
		degraded = true
	}
	log.Printf("blocklist loaded: %d domains, allowlist: %d", lists.block.Load().Len(), lists.allow.Load().Len())
	go reloadLoop(lists, cfg.Refresh, degraded)

	s := NewServer(cfg, lists, NewUpstream(cfg.Upstream))
	startMetricsServer(cfg.MetricsListen, s)
	if err := s.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

// reloadLoop refreshes on a timer and on SIGHUP, swapping lists in place:
// no restart, so DNS never goes down for an update.
func reloadLoop(lists *Lists, every time.Duration, retrySoon bool) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	tick := time.NewTicker(every)
	allowTick := time.NewTicker(2 * time.Second)
	var soon <-chan time.Time
	if retrySoon {
		soon = time.After(time.Minute)
	}
	for {
		select {
		case <-hup:
		case <-tick.C:
		case <-soon:
		case <-allowTick.C:
			if changed, err := lists.ReloadUser(); err != nil {
				log.Printf("reload: %v", err)
			} else if changed {
				log.Printf("allowlist: %d, custom blocklist: %d", lists.allow.Load().Len(), lists.custom.Load().Len())
			}
			continue
		}
		if err := lists.Reload(context.Background()); err != nil {
			log.Printf("reload: %v", err)
			if retrySoon { // still on the cached copy: keep trying every minute
				soon = time.After(time.Minute)
			}
			continue
		}
		retrySoon, soon = false, nil
		log.Printf("reloaded: %d domains, allowlist: %d", lists.block.Load().Len(), lists.allow.Load().Len())
	}
}
