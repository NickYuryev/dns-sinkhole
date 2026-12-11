package main

import (
	"container/list"
	"fmt"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const (
	maxCacheTTL      = 24 * time.Hour
	defaultNegTTL    = 60 * time.Second
	defaultCacheSize = 10_000
)

// Cache is a bounded LRU of upstream answers. TTLs count down on read, so a
// client never sees a record live longer than the upstream said it could.
type Cache struct {
	mu    sync.Mutex
	max   int
	ll    *list.List
	items map[string]*list.Element
	now   func() time.Time
}

type cacheEntry struct {
	key     string
	msg     *dns.Msg
	stored  time.Time
	expires time.Time
}

func NewCache(max int) *Cache {
	return &Cache{max: max, ll: list.New(), items: make(map[string]*list.Element), now: time.Now}
}

func cacheKey(q dns.Question, do bool) string {
	return fmt.Sprintf("%d.%d.%t.%s", q.Qtype, q.Qclass, do, dns.CanonicalName(q.Name))
}

func (c *Cache) Get(q dns.Question, do bool) (*dns.Msg, bool) {
	start := time.Now()
	m, ok := c.get(cacheKey(q, do))
	label := "miss"
	if ok {
		label = "hit"
	}
	cacheGetLatency.WithLabelValues(label).Observe(time.Since(start).Seconds())
	return m, ok
}

func (c *Cache) get(key string) (*dns.Msg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	now := c.now()
	if !now.Before(e.expires) {
		c.ll.Remove(el)
		delete(c.items, key)
		return nil, false
	}
	c.ll.MoveToFront(el)
	m := e.msg.Copy()
	age := uint32(now.Sub(e.stored) / time.Second)
	for _, sec := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range sec {
			if h := rr.Header(); h.Rrtype != dns.TypeOPT {
				h.Ttl = max(h.Ttl, age) - age
			}
		}
	}
	return m, true
}

// Set stores a NOERROR or NXDOMAIN answer for its lowest TTL. Negative answers
// use the SOA minimum (RFC 2308), or 60 s if there is no SOA.
func (c *Cache) Set(q dns.Question, do bool, m *dns.Msg) {
	if m.Rcode != dns.RcodeSuccess && m.Rcode != dns.RcodeNameError || m.Truncated {
		return
	}
	ttl, ok := minTTL(m)
	if !ok {
		ttl = defaultNegTTL
	}
	if ttl <= 0 {
		return
	}
	ttl = min(ttl, maxCacheTTL)
	start := time.Now()
	defer func() { cacheSetLatency.Observe(time.Since(start).Seconds()) }()

	key := cacheKey(q, do)
	now := c.now()
	e := &cacheEntry{key: key, msg: m.Copy(), stored: now, expires: now.Add(ttl)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value = e
		c.ll.MoveToFront(el)
		return
	}
	c.items[key] = c.ll.PushFront(e)
	for c.ll.Len() > c.max {
		old := c.ll.Back()
		c.ll.Remove(old)
		delete(c.items, old.Value.(*cacheEntry).key)
	}
}

func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

func minTTL(m *dns.Msg) (time.Duration, bool) {
	var lowest uint32
	found := false
	for _, sec := range [][]dns.RR{m.Answer, m.Ns} {
		for _, rr := range sec {
			t := rr.Header().Ttl
			if soa, ok := rr.(*dns.SOA); ok && len(m.Answer) == 0 {
				t = min(t, soa.Minttl)
			}
			if !found || t < lowest {
				lowest, found = t, true
			}
		}
	}
	return time.Duration(lowest) * time.Second, found
}
