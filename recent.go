package main

import (
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const recentSize = 300

// lookup is one answered query, as the app shows it.
type lookup struct {
	Seq     uint64 `json:"seq"`
	At      int64  `json:"at"` // Unix ms
	Name    string `json:"name"`
	Type    string `json:"type"`
	Status  string `json:"status"`
	Allowed bool   `json:"allowed,omitempty"` // matched the allowlist
	CNAME   string `json:"cname,omitempty"`   // the blocked alias target
	Micros  int64  `json:"us"`
}

// recentLog keeps the last few lookups in memory only: never on disk, gone on restart.
type recentLog struct {
	mu   sync.Mutex
	buf  [recentSize]lookup
	last uint64 // seq of the newest entry; the first is 1
}

func (r *recentLog) add(l lookup) {
	r.mu.Lock()
	r.last++
	l.Seq = r.last
	r.buf[r.last%recentSize] = l
	r.mu.Unlock()
}

// since returns entries newer than seq, oldest first.
func (r *recentLog) since(seq uint64) []lookup {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last > recentSize && seq < r.last-recentSize {
		seq = r.last - recentSize
	}
	out := []lookup{}
	for s := seq + 1; s <= r.last; s++ {
		out = append(out, r.buf[s%recentSize])
	}
	return out
}

type daemonStatus struct {
	Boot      int64    `json:"boot"` // changes on restart, when seq starts again
	Blocklist int      `json:"blocklist"`
	Custom    bool     `json:"custom"` // whether it reads a custom blocklist
	Cached    int      `json:"cached"`
	Upstream  string   `json:"upstream"`
	Recent    []lookup `json:"recent"`
}

// statusHandler serves browsing history, so it answers this machine only, and
// only under a loopback name: that stops a website reaching it by DNS rebinding.
func (s *Server) statusHandler() http.HandlerFunc {
	boot := time.Now().UnixNano() / 1e6
	return func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64) // absent or bad: everything
		remote, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(remote); ip == nil || !ip.IsLoopback() || !loopbackHost(r.Host) {
			http.Error(w, "local only", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(daemonStatus{
			Boot: boot, Blocklist: s.lists.block.Load().Len(), Custom: s.lists.customPath != "",
			Cached: s.cache.Len(), Upstream: s.cfg.Upstream, Recent: s.recent.since(since),
		})
	}
}

func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
