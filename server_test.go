package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// fakeUpstream answers A queries with 203.0.113.1, or with a CNAME when the
// name is in cnames. It records whether any query carried ECS.
type fakeUpstream struct {
	cnames  map[string]string
	sawECS  atomic.Bool
	queries atomic.Int32
}

func (f *fakeUpstream) Exchange(_ context.Context, req *dns.Msg) (*dns.Msg, error) {
	f.queries.Add(1)
	if opt := req.IsEdns0(); opt != nil {
		for _, o := range opt.Option {
			if o.Option() == dns.EDNS0SUBNET {
				f.sawECS.Store(true)
			}
		}
	}
	m := new(dns.Msg)
	m.SetReply(req)
	q := req.Question[0]
	if target, ok := f.cnames[q.Name]; ok {
		rr, _ := dns.NewRR(q.Name + " 60 IN CNAME " + target)
		m.Answer = append(m.Answer, rr)
	}
	if q.Qtype == dns.TypeA {
		rr, _ := dns.NewRR(q.Name + " 60 IN A 203.0.113.1")
		m.Answer = append(m.Answer, rr)
	}
	return m, nil
}

func testServer(t *testing.T, up Upstream, allow string) *Server {
	t.Helper()
	ls := &Lists{}
	ls.block.Store(parse(t, sampleHosts+sampleDomains))
	ls.allow.Store(parse(t, allow))
	return NewServer(Config{}, ls, up)
}

func ask(s *Server, name string, qtype uint16) *dns.Msg {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	m.SetEdns0(1232, false)
	return s.Resolve(context.Background(), m)
}

func TestBlockedAnswers(t *testing.T) {
	s := testServer(t, &fakeUpstream{}, "")
	a := ask(s, "stats.g.doubleclick.net", dns.TypeA)
	if a.Rcode != dns.RcodeSuccess || len(a.Answer) != 1 || !a.Answer[0].(*dns.A).A.Equal(net.IPv4zero) {
		t.Fatalf("A: want 0.0.0.0, got %v", a)
	}
	if a.Answer[0].Header().Ttl != blockTTL {
		t.Fatalf("block ttl=%d", a.Answer[0].Header().Ttl)
	}
	aaaa := ask(s, "doubleclick.net", dns.TypeAAAA)
	if len(aaaa.Answer) != 1 || !aaaa.Answer[0].(*dns.AAAA).AAAA.Equal(net.IPv6zero) {
		t.Fatalf("AAAA: want ::, got %v", aaaa)
	}
	https := ask(s, "doubleclick.net", dns.TypeHTTPS)
	if https.Rcode != dns.RcodeSuccess || len(https.Answer) != 0 {
		t.Fatalf("HTTPS: want NODATA, got %v", https)
	}
	ede := false
	for _, o := range a.IsEdns0().Option {
		if e, ok := o.(*dns.EDNS0_EDE); ok && e.InfoCode == dns.ExtendedErrorCodeBlocked {
			ede = true
		}
	}
	if !ede {
		t.Fatal("missing EDE Blocked")
	}
}

func TestAllowlistBeatsBlocklist(t *testing.T) {
	s := testServer(t, &fakeUpstream{}, "cdn.doubleclick.net\n")
	m := ask(s, "img.cdn.doubleclick.net", dns.TypeA)
	if len(m.Answer) != 1 || !m.Answer[0].(*dns.A).A.Equal(net.ParseIP("203.0.113.1")) {
		t.Fatalf("allowlisted subdomain should resolve, got %v", m)
	}
	if b := ask(s, "ads.doubleclick.net", dns.TypeA); !b.Answer[0].(*dns.A).A.Equal(net.IPv4zero) {
		t.Fatal("sibling of allowlisted name should stay blocked")
	}
}

func TestCNAMECloakingIsBlocked(t *testing.T) {
	up := &fakeUpstream{cnames: map[string]string{"metrics.shop.example.": "shop.scorecardresearch.com."}}
	s := testServer(t, up, "")
	m := ask(s, "metrics.shop.example", dns.TypeA)
	if len(m.Answer) != 1 || !m.Answer[0].(*dns.A).A.Equal(net.IPv4zero) {
		t.Fatalf("CNAME to tracker should be blocked, got %v", m)
	}
}

func TestBlockAppliesBeforeCache(t *testing.T) {
	up := &fakeUpstream{}
	s := testServer(t, up, "")
	if m := ask(s, "newtracker.example", dns.TypeA); !m.Answer[0].(*dns.A).A.Equal(net.ParseIP("203.0.113.1")) {
		t.Fatal("should resolve before it is listed")
	}
	s.lists.block.Store(parse(t, "newtracker.example\n"))
	if m := ask(s, "newtracker.example", dns.TypeA); !m.Answer[0].(*dns.A).A.Equal(net.IPv4zero) {
		t.Fatal("cached answer leaked past a newly blocked name")
	}
}

func TestSpecialQueries(t *testing.T) {
	s := testServer(t, &fakeUpstream{}, "")
	if m := ask(s, "use-application-dns.net", dns.TypeA); m.Rcode != dns.RcodeNameError {
		t.Fatalf("Firefox canary: rcode=%d want NXDOMAIN", m.Rcode)
	}
	if m := ask(s, "example.com", dns.TypeANY); m.Rcode != dns.RcodeRefused {
		t.Fatalf("ANY: rcode=%d want REFUSED", m.Rcode)
	}
	m := new(dns.Msg)
	m.Question = []dns.Question{qA("a.example."), qA("b.example.")}
	if r := s.Resolve(context.Background(), m); r.Rcode != dns.RcodeFormatError {
		t.Fatalf("multi-question: rcode=%d", r.Rcode)
	}
}

func TestCacheServesRepeatsAndStripsECS(t *testing.T) {
	up := &fakeUpstream{}
	s := testServer(t, up, "")
	m := new(dns.Msg)
	m.SetQuestion("example.com.", dns.TypeA)
	m.SetEdns0(1232, false)
	m.IsEdns0().Option = append(m.IsEdns0().Option, &dns.EDNS0_SUBNET{Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24, Address: net.ParseIP("81.2.69.0")})
	s.Resolve(context.Background(), m)
	s.Resolve(context.Background(), m)
	if up.sawECS.Load() {
		t.Fatal("client subnet was sent upstream")
	}
	if up.queries.Load() != 1 {
		t.Fatalf("upstream queries=%d want 1 (second from cache)", up.queries.Load())
	}
}

// startUDPAndTCP serves handler on one port over both transports.
func startUDPAndTCP(t *testing.T, h dns.HandlerFunc) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	for _, srv := range []*dns.Server{{PacketConn: pc, Handler: h}, {Listener: l, Handler: h}} {
		ready := make(chan struct{})
		srv.NotifyStartedFunc = func() { close(ready) }
		go func() { _ = srv.ActivateAndServe() }()
		t.Cleanup(func() { _ = srv.Shutdown() })
		<-ready
	}
	return pc.LocalAddr().String()
}

// A big answer must survive: upstream truncates over UDP, we retry over TCP,
// and our own TCP listener serves it whole (definition of done, check 4).
func TestLargeAnswerOverTruncationAndTCP(t *testing.T) {
	big := strings.Repeat("x", 250)
	upAddr := startUDPAndTCP(t, func(w dns.ResponseWriter, req *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(req)
		if _, udp := w.RemoteAddr().(*net.UDPAddr); udp {
			m.Truncated = true
		} else {
			for i := 0; i < 20; i++ {
				m.Answer = append(m.Answer, &dns.TXT{Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60}, Txt: []string{big}})
			}
		}
		_ = w.WriteMsg(m)
	})
	s := testServer(t, NewUpstream(upAddr), "")
	addr := startUDPAndTCP(t, s.handle)

	m := new(dns.Msg)
	m.SetQuestion("big.example.", dns.TypeTXT)
	tcp := &dns.Client{Net: "tcp", Timeout: 3 * time.Second}
	resp, _, err := tcp.Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Answer) != 20 {
		t.Fatalf("answers=%d want 20", len(resp.Answer))
	}
	// Over UDP the same answer is too big, so the client is told to retry on TCP.
	udp := &dns.Client{Net: "udp", Timeout: 3 * time.Second}
	resp, _, err = udp.Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Truncated {
		t.Fatal("udp: oversized answer sent without TC")
	}
}

func TestDoHUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/dns-message" {
			http.Error(w, "bad type", 415)
			return
		}
		body, _ := io.ReadAll(r.Body)
		req := new(dns.Msg)
		if err := req.Unpack(body); err != nil || req.Id != 0 {
			http.Error(w, "bad msg", 400)
			return
		}
		resp, _ := (&fakeUpstream{}).Exchange(context.Background(), req)
		wire, _ := resp.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(wire)
	}))
	defer srv.Close()
	up := &dohUpstream{url: srv.URL, client: srv.Client()}
	m := new(dns.Msg)
	m.SetQuestion("example.com.", dns.TypeA)
	resp, err := up.Exchange(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Id != m.Id || len(resp.Answer) != 1 {
		t.Fatalf("got %v", resp)
	}
}
