package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func answer(t *testing.T, name string, rrs ...string) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(name, dns.TypeA)
	m.Response = true
	for _, s := range rrs {
		rr, err := dns.NewRR(s)
		if err != nil {
			t.Fatal(err)
		}
		m.Answer = append(m.Answer, rr)
	}
	return m
}

func fakeClock(c *Cache) *time.Time {
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	return &now
}

func qA(name string) dns.Question {
	return dns.Question{Name: name, Qtype: dns.TypeA, Qclass: dns.ClassINET}
}

func TestCacheTTLCountsDownAndExpires(t *testing.T) {
	c := NewCache(10)
	now := fakeClock(c)
	c.Set(qA("example.com."), false, answer(t, "example.com.", "example.com. 300 IN A 1.2.3.4", "example.com. 60 IN A 1.2.3.5"))

	*now = now.Add(40 * time.Second)
	m, ok := c.Get(qA("example.com."), false)
	if !ok {
		t.Fatal("miss")
	}
	if got := m.Answer[0].Header().Ttl; got != 260 {
		t.Fatalf("ttl=%d want 260", got)
	}
	*now = now.Add(20 * time.Second) // 60 s in: the lowest TTL has run out
	if _, ok := c.Get(qA("example.com."), false); ok {
		t.Fatal("entry should expire with its lowest TTL")
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := NewCache(100)
	for i := 0; i < 10_000; i++ {
		n := fmt.Sprintf("r%d.example.com.", i)
		c.Set(qA(n), false, answer(t, n, n+" 300 IN A 1.2.3.4"))
	}
	if c.Len() != 100 {
		t.Fatalf("len=%d want 100", c.Len())
	}
	if _, ok := c.Get(qA("r9999.example.com."), false); !ok {
		t.Fatal("most recent entry evicted")
	}
}

func TestCacheNegativeUsesSOAMinimum(t *testing.T) {
	c := NewCache(10)
	now := fakeClock(c)
	m := answer(t, "nx.example.com.")
	m.Rcode = dns.RcodeNameError
	soa, _ := dns.NewRR("example.com. 3600 IN SOA ns. host. 1 7200 900 1209600 30")
	m.Ns = []dns.RR{soa}
	c.Set(qA("nx.example.com."), false, m)
	*now = now.Add(29 * time.Second)
	if _, ok := c.Get(qA("nx.example.com."), false); !ok {
		t.Fatal("negative answer not cached")
	}
	*now = now.Add(2 * time.Second)
	if _, ok := c.Get(qA("nx.example.com."), false); ok {
		t.Fatal("negative answer outlived SOA minimum")
	}
}

func TestCacheSkipsServfail(t *testing.T) {
	c := NewCache(10)
	m := answer(t, "x.example.")
	m.Rcode = dns.RcodeServerFailure
	c.Set(qA("x.example."), false, m)
	if c.Len() != 0 {
		t.Fatal("SERVFAIL must not be cached")
	}
}

func TestCacheKeySeparatesQtype(t *testing.T) {
	c := NewCache(10)
	c.Set(qA("example.com."), false, answer(t, "example.com.", "example.com. 60 IN A 1.2.3.4"))
	if _, ok := c.Get(dns.Question{Name: "example.com.", Qtype: dns.TypeAAAA, Qclass: dns.ClassINET}, false); ok {
		t.Fatal("AAAA should not hit A cache entry")
	}
}
