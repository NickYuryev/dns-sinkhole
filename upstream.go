package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/miekg/dns"
)

type Upstream interface {
	Exchange(ctx context.Context, req *dns.Msg) (*dns.Msg, error)
}

// NewUpstream returns a DoH upstream for https:// URLs, otherwise plain DNS to host:port.
func NewUpstream(target string) Upstream {
	if strings.HasPrefix(target, "https://") {
		return &dohUpstream{url: target, client: &http.Client{Timeout: 5 * time.Second}}
	}
	return &plainUpstream{addr: target}
}

// prepare copies the query without EDNS Client Subnet, so the user's network
// location is never sent upstream.
func prepare(req *dns.Msg) *dns.Msg {
	out := req.Copy()
	if opt := out.IsEdns0(); opt != nil {
		kept := opt.Option[:0]
		for _, o := range opt.Option {
			if o.Option() != dns.EDNS0SUBNET {
				kept = append(kept, o)
			}
		}
		opt.Option = kept
	}
	return out
}

type plainUpstream struct{ addr string }

func (u *plainUpstream) Exchange(ctx context.Context, q *dns.Msg) (*dns.Msg, error) {
	udp := &dns.Client{Net: "udp", Timeout: 3 * time.Second}
	resp, _, err := udp.ExchangeContext(ctx, q, u.addr)
	if err == nil && !resp.Truncated {
		return resp, nil
	}
	// Truncated (or UDP failed): retry over TCP, as RFC 7766 expects.
	tcp := &dns.Client{Net: "tcp", Timeout: 3 * time.Second}
	resp, _, err = tcp.ExchangeContext(ctx, q, u.addr)
	return resp, err
}

type dohUpstream struct {
	url    string
	client *http.Client
}

func (u *dohUpstream) Exchange(ctx context.Context, req *dns.Msg) (*dns.Msg, error) {
	q := req.Copy()
	q.Id = 0 // RFC 8484 4.1: id 0 makes responses cacheable
	wire, err := q.Pack()
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.url, bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/dns-message")
	hreq.Header.Set("Accept", "application/dns-message")
	resp, err := u.client.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("doh upstream: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65535))
	if err != nil {
		return nil, err
	}
	out := new(dns.Msg)
	if err := out.Unpack(body); err != nil {
		return nil, err
	}
	out.Id = req.Id
	return out, nil
}
