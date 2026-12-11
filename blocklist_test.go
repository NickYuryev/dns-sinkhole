package main

import (
	"fmt"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleHosts = `# comment line
127.0.0.1 localhost
255.255.255.255 broadcasthost
::1 ip6-localhost
0.0.0.0 googleadservices.com
0.0.0.0 Tracker.Example.com   # inline comment
`

const sampleDomains = `# HaGeZi-style: a domain covers its subdomains
doubleclick.net
||adnxs.com^
*.scorecardresearch.com
com
! adblock comment
[Adblock Plus]
@@||allowed.example^
`

func parse(t *testing.T, body string) *List {
	t.Helper()
	l, err := ParseList(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestListMatching(t *testing.T) {
	l := parse(t, sampleHosts+sampleDomains)
	cases := []struct {
		name string
		want bool
	}{
		{"googleadservices.com", true},
		{"GoogleAdServices.COM.", true},
		{"tracker.example.com", true},
		{"sub.googleadservices.com", false}, // hosts entries are exact
		{"doubleclick.net", true},
		{"stats.g.doubleclick.net", true}, // the bug the old exact match had
		{"notdoubleclick.net", false},
		{"ib.adnxs.com", true},
		{"b.scorecardresearch.com", true},
		{"example.com", false}, // a stray "com" line must not block .com
		{"allowed.example", false},
		{"localhost", false},
		{"broadcasthost", false},
	}
	for _, tc := range cases {
		if got := l.Contains(tc.name); got != tc.want {
			t.Errorf("Contains(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLoadListMissingFile(t *testing.T) {
	if _, err := LoadListFile(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func goodList(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "ad%d.example\n", i)
	}
	return b.String()
}

// Every bad download must leave the previous list in place (definition of done, check 5).
func TestReloadKeepsPreviousListOnBadDownload(t *testing.T) {
	bad := map[string]http.HandlerFunc{
		"500":   func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		"html":  func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<!DOCTYPE html><html>rate limited</html>")) },
		"empty": func(w http.ResponseWriter, r *http.Request) {},
		"tiny":  func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("a.example\nb.example\n")) },
	}
	for name, h := range bad {
		t.Run(name, func(t *testing.T) {
			good := true
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if good {
					w.Write([]byte(goodList(200) + "doubleclick.net\n"))
					return
				}
				h(w, r)
			}))
			defer srv.Close()
			ls := &Lists{source: srv.URL, cachePath: filepath.Join(t.TempDir(), "cache"), minDomains: 100}
			if err := ls.Reload(context.Background()); err != nil {
				t.Fatal(err)
			}
			good = false
			if err := ls.Reload(context.Background()); err == nil {
				t.Fatal("bad download should report an error")
			}
			if !ls.Blocked("x.doubleclick.net") {
				t.Fatal("previous list was dropped")
			}
		})
	}
}

func TestReloadFallsBackToCacheAtStartup(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(cache, []byte(goodList(200)+"doubleclick.net\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	ls := &Lists{source: srv.URL, cachePath: cache, minDomains: 100}
	err := ls.Reload(context.Background())
	if err == nil || ls.block.Load() == nil || !ls.Blocked("doubleclick.net") {
		t.Fatalf("want degraded start from cache, got err=%v", err)
	}
}

func TestReloadWritesCache(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(goodList(200))) }))
	defer srv.Close()
	cache := filepath.Join(t.TempDir(), "cache")
	ls := &Lists{source: srv.URL, cachePath: cache, minDomains: 100}
	if err := ls.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l, err := LoadListFile(cache); err != nil || l.Len() != ls.block.Load().Len() {
		t.Fatalf("cache not written: %v", err)
	}
}

func TestAllowlistFollowsFileEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allow.txt")
	ls := &Lists{allowPath: path}
	if _, err := ls.ReloadAllow(); err != nil || ls.Allowed("x.example") {
		t.Fatalf("missing file should mean empty allowlist (err=%v)", err)
	}
	os.WriteFile(path, []byte("x.example\n"), 0o600)
	if changed, _ := ls.ReloadAllow(); !changed || !ls.Allowed("a.x.example") {
		t.Fatal("new file not picked up")
	}
	if changed, _ := ls.ReloadAllow(); changed {
		t.Fatal("unchanged file reloaded")
	}
	os.Remove(path)
	if changed, _ := ls.ReloadAllow(); !changed || ls.Allowed("x.example") {
		t.Fatal("deleted file should clear the allowlist")
	}
}
