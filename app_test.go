package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// testApp runs the app against a live test daemon, with a fake networksetup so
// nothing can touch this machine's DNS.
func testApp(t *testing.T) (*App, *Server, http.Handler) {
	t.Helper()
	s := testServer(t, &fakeUpstream{}, "")
	s.lists.customPath = filepath.Join(t.TempDir(), "blocklist.txt")
	mux := http.NewServeMux()
	mux.Handle("/status", s.statusHandler())
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`sinkhole_query_duration_seconds_bucket{qtype="A",status="block",le="1"} 4
sinkhole_query_duration_seconds_sum{qtype="A",status="block"} 0.002
sinkhole_query_duration_seconds_count{qtype="A",status="block"} 1
sinkhole_query_duration_seconds_sum{qtype="AAAA",status="block"} 0.004
sinkhole_query_duration_seconds_count{qtype="AAAA",status="block"} 2
`))
	})
	metrics := httptest.NewServer(mux)
	t.Cleanup(metrics.Close)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(s.handle)}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })

	bin := t.TempDir()
	fake := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake("networksetup", `echo "$*" >>"$SINKHOLE_STATE/calls"
case $1 in
-listallnetworkservices) printf 'header\nWi-Fi\nUSB LAN\n*Off LAN\n' ;;
-getdnsservers) [ "$2" = Wi-Fi ] && echo 9.8.7.6 || echo "There aren't any DNS Servers set on $2." ;;
esac`)
	fake("dig", "echo 192.0.2.1")
	fake("scutil", "echo '  nameserver[0] : 192.168.0.1'")
	fake("dscacheutil", "")
	fake("killall", "")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	state := t.TempDir()
	if err := os.Mkdir(filepath.Join(state, "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &App{dnsAddr: pc.LocalAddr().String(), metrics: strings.TrimPrefix(metrics.URL, "http://"), state: state, http: http.Client{Timeout: time.Second}}
	return a, s, a.handler()
}

func call(t *testing.T, h http.Handler, method, path, body string, out any) int {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	r.Header.Set("X-Sinkhole", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
		}
	}
	return w.Code
}

func TestAppRefusesOtherSites(t *testing.T) {
	_, _, h := testApp(t)
	for name, tc := range map[string]struct {
		host, header string
		want         int
	}{
		"own page":            {"127.0.0.1:9154", "1", 200},
		"no custom header":    {"127.0.0.1:9154", "", 403},
		"DNS rebinding":       {"evil.example:9154", "1", 403},
		"address on the LAN":  {"192.168.0.9:9154", "1", 403},
		"looks like loopback": {"127.0.0.1.evil.example", "1", 403},
	} {
		r := httptest.NewRequest("GET", "/api/lists", nil)
		r.Host = tc.host
		if tc.header != "" {
			r.Header.Set("X-Sinkhole", tc.header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d", name, w.Code, tc.want)
		}
	}
}

func TestStatusIsLocalOnly(t *testing.T) {
	s := testServer(t, &fakeUpstream{}, "")
	for _, tc := range []struct {
		remote, host string
		want         int
	}{{"127.0.0.1:1", "127.0.0.1:9153", 200}, {"192.168.0.5:1", "127.0.0.1:9153", 403}, {"127.0.0.1:1", "evil.example", 403}} {
		r := httptest.NewRequest("GET", "/status", nil)
		r.RemoteAddr, r.Host = tc.remote, tc.host
		w := httptest.NewRecorder()
		s.statusHandler()(w, r)
		if w.Code != tc.want {
			t.Errorf("%+v: got %d", tc, w.Code)
		}
	}
}

func TestAppPowerSavesAndRestoresDNS(t *testing.T) {
	a, _, h := testApp(t)
	var st appState
	call(t, h, "GET", "/api/state", "", &st)
	if st.On || !st.Installed || !st.Running || st.SystemDNS != "192.168.0.1" {
		t.Fatalf("before: %+v", st)
	}
	if c := st.Counts["block"]; c.N != 3 || c.Ms < 1.9 || c.Ms > 2.1 {
		t.Errorf("counts: %+v", c)
	}
	if code := call(t, h, "POST", "/api/power", `{"on":true}`, nil); code != 200 || !a.isOn() {
		t.Fatalf("on: %d, isOn %v", code, a.isOn())
	}
	if code := call(t, h, "POST", "/api/power", `{"on":false}`, nil); code != 200 || a.isOn() {
		t.Fatalf("off: %d, isOn %v", code, a.isOn())
	}
	calls, _ := os.ReadFile(filepath.Join(a.state, "calls"))
	for _, want := range []string{"-setdnsservers Wi-Fi 127.0.0.1", "-setdnsservers USB LAN 127.0.0.1", "-setdnsservers Wi-Fi 9.8.7.6", "-setdnsservers USB LAN empty"} {
		if !strings.Contains(string(calls), want+"\n") {
			t.Errorf("missing %q in:\n%s", want, calls)
		}
	}
	if code := call(t, h, "POST", "/api/power", `{}`, nil); code != 400 {
		t.Errorf("empty body: %d", code)
	}
}

func TestAppPowerRefusesWhenDaemonIsSilent(t *testing.T) {
	a, _, h := testApp(t)
	dig := filepath.Join(strings.Split(os.Getenv("PATH"), ":")[0], "dig")
	if err := os.WriteFile(dig, []byte("#!/bin/sh\necho ';; connection timed out'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var e struct{ Error string }
	if code := call(t, h, "POST", "/api/power", `{"on":true}`, &e); code != 502 || !strings.Contains(e.Error, "isn't answering") || a.isOn() {
		t.Fatalf("got %d %q, on %v", code, e.Error, a.isOn())
	}
}

func TestAppListEdits(t *testing.T) {
	a, _, h := testApp(t)
	allow := a.listPath("allow")
	if err := os.WriteFile(allow, []byte("# mine\nkeep.example # note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	post := func(list, body string, want int) {
		t.Helper()
		if code := call(t, h, "POST", "/api/lists/"+list, body, nil); code != want {
			t.Errorf("%s %s: got %d, want %d", list, body, code, want)
		}
	}
	post("allow", `{"add":"https://Shop.Example.com/x?y"}`, 200)
	post("allow", `{"add":"shop.example.com"}`, 200) // no duplicate
	post("block", `{"add":"ads.example.net"}`, 200)
	post("block", `{"add":"shop.example.com"}`, 200) // moves off the allowlist
	post("block", `{"remove":"ads.example.net"}`, 200)
	post("block", `{"add":"two words.com"}`, 400)
	post("block", `{"add":"evil.com\n0.0.0.0 x.com"}`, 400)
	post("block", `{}`, 400)
	post("other", `{"add":"a.com"}`, 400)
	if b, _ := os.ReadFile(allow); string(b) != "# mine\nkeep.example # note\n" {
		t.Errorf("allowlist: %q", b)
	}
	var got map[string][]string
	call(t, h, "GET", "/api/lists", "", &got)
	if strings.Join(got["block"], ",") != "shop.example.com" || strings.Join(got["allow"], ",") != "keep.example" {
		t.Errorf("lists: %v", got)
	}
}

func TestCustomBlocklistAndTrace(t *testing.T) {
	a, s, h := testApp(t)
	if err := os.WriteFile(s.lists.customPath, []byte("mine.example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.lists.ReloadUser(); !changed || err != nil {
		t.Fatal(changed, err)
	}
	var out struct {
		Status, Rcode string
		Answers       []string
	}
	call(t, h, "GET", "/api/trace?name=sub.mine.example", "", &out)
	if out.Status != "block" || strings.Join(out.Answers, "") != "0.0.0.0" {
		t.Errorf("trace: %+v", out)
	}
	a.metrics = "127.0.0.1:1" // an older daemon has no /status; the answer alone still shows a block
	call(t, h, "GET", "/api/trace?name=sub.mine.example", "", &out)
	if out.Status != "block" {
		t.Errorf("trace without status: %+v", out)
	}
}

func TestRecentIsBounded(t *testing.T) {
	var r recentLog
	for i := 0; i < recentSize+50; i++ {
		r.add(lookup{Name: "a"})
	}
	all := r.since(0)
	if len(all) != recentSize || all[0].Seq != 51 || all[len(all)-1].Seq != recentSize+50 {
		t.Errorf("got %d entries, %d to %d", len(all), all[0].Seq, all[len(all)-1].Seq)
	}
	if got := r.since(recentSize + 48); len(got) != 2 {
		t.Errorf("since: %d", len(got))
	}
	if got := r.since(9999); len(got) != 0 {
		t.Errorf("a seq from before a restart: %d", len(got))
	}
}

func TestOtherProgramOnMetricsPortIsNotTheDaemon(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "some_other_total 4")
	}))
	defer other.Close()
	a := &App{metrics: strings.TrimPrefix(other.URL, "http://"), http: http.Client{}}
	if _, running := a.counts(context.Background()); running {
		t.Fatal("took another program for the sinkhole")
	}
}
