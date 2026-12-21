package main

import (
	"context"
	"log"
	"net"
	"strings"
	"time"

	"github.com/miekg/dns"
)

const blockTTL = 10 // seconds; short so an allowlist change reaches clients fast

// Names answered NXDOMAIN whatever the lists say.
var forcedNXDomain = map[string]struct{}{
	// Firefox turns off its automatic DoH (which would bypass us) when this fails to resolve.
	"use-application-dns.net": {},
}

type Server struct {
	cfg      Config
	lists    *Lists
	cache    *Cache
	upstream Upstream
	recent   recentLog
}

func NewServer(cfg Config, lists *Lists, up Upstream) *Server {
	return &Server{cfg: cfg, lists: lists, cache: NewCache(defaultCacheSize), upstream: up}
}

func (s *Server) handle(w dns.ResponseWriter, req *dns.Msg) {
	resp := s.Resolve(context.Background(), req)
	if _, udp := w.RemoteAddr().(*net.UDPAddr); udp {
		size := dns.MinMsgSize
		if opt := req.IsEdns0(); opt != nil {
			size = int(max(opt.UDPSize(), dns.MinMsgSize))
		}
		resp.Truncate(size) // sets TC so the client retries over TCP
	}
	_ = w.WriteMsg(resp)
}

// Resolve answers one query. Every front door (UDP, TCP, and later DoH and DoT) calls this.
func (s *Server) Resolve(ctx context.Context, req *dns.Msg) *dns.Msg {
	start := time.Now()
	status, qtype := "upstream", "unknown"
	var name, cname string
	var allowed bool
	defer func() {
		took := time.Since(start)
		queryLatency.WithLabelValues(status, qtype).Observe(took.Seconds())
		if name != "" {
			s.recent.add(lookup{At: start.UnixMilli(), Name: name, Type: qtype, Status: status, Allowed: allowed, CNAME: cname, Micros: took.Microseconds()})
		}
	}()

	// RFC allows multiple questions, but no real resolver uses them.
	if len(req.Question) != 1 {
		status = "format_error"
		return rcode(req, dns.RcodeFormatError)
	}
	q := req.Question[0]
	qtype = dns.TypeToString[q.Qtype]
	if q.Qtype == dns.TypeANY {
		status = "refused"
		return rcode(req, dns.RcodeRefused)
	}
	name = strings.TrimSuffix(strings.ToLower(q.Name), ".")
	if _, ok := forcedNXDomain[name]; ok {
		status = "block"
		return rcode(req, dns.RcodeNameError)
	}
	allowed = s.lists.Allowed(name)
	// The block check comes before the cache, so a list change applies at once.
	if !allowed && s.lists.Blocked(name) {
		status = "block"
		s.logf("block %s", name)
		return blocked(req)
	}

	do := false
	if opt := req.IsEdns0(); opt != nil {
		do = opt.Do()
	}
	if m, ok := s.cache.Get(q, do); ok {
		status = "cache"
		m.Id = req.Id
		return m
	}

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	resp, err := s.upstream.Exchange(ctx, prepare(req))
	if err != nil {
		status = "upstream_error"
		s.logf("upstream error for %s: %v", name, err)
		return rcode(req, dns.RcodeServerFailure)
	}
	// CNAME cloaking: an allowed name that aliases a tracker is blocked too.
	if !allowed {
		for _, rr := range resp.Answer {
			if c, ok := rr.(*dns.CNAME); ok && !s.lists.Allowed(c.Target) && s.lists.Blocked(c.Target) {
				status, cname = "block_cname", strings.TrimSuffix(strings.ToLower(c.Target), ".")
				s.logf("block %s (cname %s)", name, c.Target)
				return blocked(req)
			}
		}
	}
	s.cache.Set(q, do, resp)
	resp.Id = req.Id
	return resp
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Verbose {
		log.Printf(format, args...)
	}
}

func rcode(req *dns.Msg, code int) *dns.Msg {
	m := new(dns.Msg)
	m.SetRcode(req, code)
	return m
}

// blocked answers like Pi-hole's default NULL mode: 0.0.0.0 / :: so clients
// stop at once, NODATA for other types, plus the EDNS "Blocked" extended error.
func blocked(req *dns.Msg) *dns.Msg {
	m := new(dns.Msg)
	m.SetReply(req)
	q := req.Question[0]
	hdr := dns.RR_Header{Name: q.Name, Rrtype: q.Qtype, Class: dns.ClassINET, Ttl: blockTTL}
	switch q.Qtype {
	case dns.TypeA:
		m.Answer = []dns.RR{&dns.A{Hdr: hdr, A: net.IPv4zero}}
	case dns.TypeAAAA:
		m.Answer = []dns.RR{&dns.AAAA{Hdr: hdr, AAAA: net.IPv6zero}}
	}
	if opt := req.IsEdns0(); opt != nil {
		m.SetEdns0(dns.DefaultMsgSize, opt.Do())
		m.IsEdns0().Option = append(m.IsEdns0().Option, &dns.EDNS0_EDE{InfoCode: dns.ExtendedErrorCodeBlocked})
	}
	return m
}

// ListenAndServe serves plain DNS on UDP and TCP at the same address.
func (s *Server) ListenAndServe() error {
	mux := dns.NewServeMux()
	mux.HandleFunc(".", s.handle)
	errc := make(chan error, 2)
	for _, network := range []string{"udp", "tcp"} {
		srv := &dns.Server{Addr: s.cfg.Listen, Net: network, Handler: mux}
		go func() { errc <- srv.ListenAndServe() }()
	}
	log.Printf("dns listening on %s (udp+tcp), upstream=%s", s.cfg.Listen, s.cfg.Upstream)
	return <-errc
}
