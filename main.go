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
	cfg := parseFlags()
	lists := &Lists{source: cfg.Blocklist, cachePath: cfg.ListCache, allowPath: cfg.Allowlist, minDomains: cfg.MinDomains}
	if err := lists.Reload(context.Background()); err != nil {
		if lists.block.Load() == nil {
			log.Fatalf("load blocklist: %v", err)
		}
		log.Printf("blocklist: %v; using the cached copy", err)
	}
	log.Printf("blocklist loaded: %d domains, allowlist: %d", lists.block.Load().Len(), lists.allow.Load().Len())
	go reloadLoop(lists, cfg.Refresh)

	startMetricsServer(cfg.MetricsListen)
	s := NewServer(cfg, lists, NewUpstream(cfg.Upstream))
	if err := s.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

// reloadLoop refreshes on a timer and on SIGHUP, swapping lists in place:
// no restart, so DNS never goes down for an update.
func reloadLoop(lists *Lists, every time.Duration) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	tick := time.NewTicker(every)
	for {
		select {
		case <-hup:
		case <-tick.C:
		}
		if err := lists.Reload(context.Background()); err != nil {
			log.Printf("reload: %v", err)
			continue
		}
		log.Printf("reloaded: %d domains, allowlist: %d", lists.block.Load().Len(), lists.allow.Load().Len())
	}
}
