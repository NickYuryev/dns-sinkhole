package main

import (
	"context"
	"net"
	"testing"

	"github.com/miekg/dns"
)

// Throughput evidence for docs/aws-at-scale.md: how many queries one process
// answers when the upstream is never on the path (blocked names, cache hits).

func benchServer(b *testing.B) *Server {
	ls := &Lists{}
	ls.block.Store(benchList(b)) // 250k domains, about the size of HaGeZi Multi PRO
	ls.allow.Store(&List{})
	return NewServer(Config{}, ls, &fakeUpstream{})
}

func benchQuery(name string) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), dns.TypeA)
	m.SetEdns0(1232, false)
	return m
}

func BenchmarkResolveBlocked(b *testing.B) {
	s := benchServer(b)
	q := benchQuery("a.b.bench-54321.example.com")
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.Resolve(context.Background(), q.Copy())
		}
	})
}

func BenchmarkResolveCacheHit(b *testing.B) {
	s := benchServer(b)
	q := benchQuery("www.example.org")
	s.Resolve(context.Background(), q.Copy()) // warm the cache
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.Resolve(context.Background(), q.Copy())
		}
	})
}

// End to end over loopback UDP, mixing blocked names and cache hits. The
// client runs on the same machine, so this understates a dedicated server.
func BenchmarkUDPEndToEnd(b *testing.B) {
	s := benchServer(b)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	mux := dns.NewServeMux()
	mux.HandleFunc(".", s.handle)
	srv := &dns.Server{PacketConn: pc, Handler: mux}
	go func() { _ = srv.ActivateAndServe() }()
	defer func() { _ = srv.Shutdown() }()
	addr := pc.LocalAddr().String()
	s.Resolve(context.Background(), benchQuery("www.example.org"))

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		c := new(dns.Client)
		conn, err := c.Dial(addr)
		if err != nil {
			b.Error(err)
			return
		}
		defer conn.Close()
		names := []string{"a.b.bench-54321.example.com", "www.example.org"}
		for i := 0; pb.Next(); i++ {
			if _, _, err := c.ExchangeWithConn(benchQuery(names[i%2]), conn); err != nil {
				b.Error(err)
				return
			}
		}
	})
}
