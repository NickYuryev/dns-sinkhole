package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

//go:embed web
var webFiles embed.FS

//go:embed scripts/laptop.sh
var laptopScript string

// App is the local control panel. It runs as you, not as root: it flips DNS
// through laptop.sh, edits your two list files, and reads the daemon's counters.
type App struct {
	dnsAddr string // the daemon's DNS address
	metrics string // the daemon's metrics address
	state   string // the daemon's state directory
	http    http.Client

	power sync.Mutex // one on/off at a time
	files sync.Mutex // one list edit at a time

	sysMu  sync.Mutex
	sysDNS string
	sysAt  time.Time
}

func runApp(args []string) error {
	a := &App{http: http.Client{Timeout: 2 * time.Second}}
	fl := flag.NewFlagSet("app", flag.ExitOnError)
	listen := fl.String("listen", "127.0.0.1:9154", "address for the app (loopback only)")
	fl.StringVar(&a.dnsAddr, "dns", "127.0.0.1:53", "the daemon's DNS address")
	fl.StringVar(&a.metrics, "metrics", "127.0.0.1:9153", "the daemon's metrics address")
	fl.StringVar(&a.state, "state", "/Library/Application Support/dns-sinkhole", "the daemon's state directory")
	child := fl.Bool("child", false, "exit when stdin closes (set by the Mac window)")
	_ = fl.Parse(args)
	if !loopbackHost(*listen) {
		return errors.New("--listen must be a loopback address: this app can change your DNS")
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if *child {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			a.power.Lock() // let an on/off in progress finish
			os.Exit(0)
		}()
	}
	fmt.Printf("http://%s/\n", ln.Addr())
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second}
	return srv.Serve(ln)
}

func (a *App) handler() http.Handler {
	web, err := fs.Sub(webFiles, "web")
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(web))
	mux.HandleFunc("GET /api/state", a.getState)
	mux.HandleFunc("POST /api/power", a.setPower)
	mux.HandleFunc("GET /api/trace", a.trace)
	mux.HandleFunc("GET /api/lists", a.getLists)
	mux.HandleFunc("POST /api/lists/{list}", a.editList)
	return guard(mux)
}

// guard keeps other websites out. The Host check stops DNS rebinding. The custom
// header can't be sent cross-origin without a CORS preflight, which never passes.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) || (strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-Sinkhole") == "") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

type count struct {
	N  int64   `json:"n"`
	Ms float64 `json:"ms"` // mean
}

type appState struct {
	On        bool             `json:"on"`
	Installed bool             `json:"installed"`
	Running   bool             `json:"running"`
	SystemDNS string           `json:"systemDNS"`
	Counts    map[string]count `json:"counts"`           // by status, since the daemon started
	Daemon    *daemonStatus    `json:"daemon,omitempty"` // nil: a daemon older than this app
}

func (a *App) isOn() bool { return exists(filepath.Join(a.state, "user", "dns-backup.tsv")) }

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (a *App) getState(w http.ResponseWriter, r *http.Request) {
	st := appState{On: a.isOn(), Installed: exists(filepath.Join(a.state, "user")), SystemDNS: a.systemDNS()}
	st.Counts, st.Running = a.counts(r.Context())
	if st.Running {
		since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
		st.Daemon = a.daemon(r.Context(), since)
	}
	reply(w, st)
}

func (a *App) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+a.metrics+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.http.Do(req)
	if err == nil && resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		err = fmt.Errorf("status %d", resp.StatusCode)
	}
	return resp, err
}

func (a *App) daemon(ctx context.Context, since uint64) *daemonStatus {
	resp, err := a.get(ctx, "/status?since="+strconv.FormatUint(since, 10))
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var d daemonStatus
	if json.NewDecoder(resp.Body).Decode(&d) != nil {
		return nil
	}
	return &d
}

var queryMetric = regexp.MustCompile(`^sinkhole_query_duration_seconds_(sum|count)\{.*status="([a-z_]+)"\} (\S+)$`)

func (a *App) counts(ctx context.Context) (map[string]count, bool) {
	resp, err := a.get(ctx, "/metrics")
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	out := map[string]count{}
	sums := map[string]float64{}
	ours := false // another program's metrics on this port must not pass for a running sinkhole
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		ours = ours || strings.HasPrefix(sc.Text(), metricsNamespace+"_")
		m := queryMetric.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		v, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			continue
		}
		if m[1] == "sum" {
			sums[m[2]] += v
		} else {
			c := out[m[2]]
			c.N += int64(v)
			out[m[2]] = c
		}
	}
	for k, c := range out {
		if c.N > 0 {
			c.Ms = sums[k] / float64(c.N) * 1000
			out[k] = c
		}
	}
	return out, ours && sc.Err() == nil
}

var nameserver = regexp.MustCompile(`nameserver\[0\] : (\S+)`)

// systemDNS is the resolver macOS really uses, which a VPN can override.
func (a *App) systemDNS() string {
	a.sysMu.Lock()
	defer a.sysMu.Unlock()
	if time.Since(a.sysAt) > 3*time.Second {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, _ := exec.CommandContext(ctx, "scutil", "--dns").Output()
		a.sysDNS = ""
		if m := nameserver.FindSubmatch(out); m != nil {
			a.sysDNS = string(m[1])
		}
		a.sysAt = time.Now()
	}
	return a.sysDNS
}

func (a *App) setPower(w http.ResponseWriter, r *http.Request) {
	var in struct{ On *bool }
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil || in.On == nil {
		fail(w, http.StatusBadRequest, "Say whether to turn it on or off.")
		return
	}
	a.power.Lock()
	defer a.power.Unlock()
	verb := "off"
	if *in.On {
		verb = "on"
	}
	// Not tied to the request: stopping halfway would leave some network services switched and others not.
	out, err := a.laptop(verb)
	a.sysMu.Lock()
	a.sysAt = time.Time{}
	a.sysMu.Unlock()
	if err != nil || a.isOn() != *in.On {
		log.Printf("laptop %s: %v: %s", verb, err, out)
		msg := "macOS didn't accept the DNS change. Try again, or change DNS in System Settings > Network."
		if *in.On && strings.Contains(string(out), "isn't answering") {
			msg = "The sinkhole isn't answering lookups, so it was left off. Check your internet connection, then try again."
		}
		fail(w, http.StatusBadGateway, msg)
		return
	}
	reply(w, map[string]bool{"on": *in.On})
}

func (a *App) laptop(verb string) ([]byte, error) {
	cmd := exec.Command("/bin/sh", "-c", laptopScript, "laptop.sh", verb)
	cmd.Env = append(os.Environ(), "SINKHOLE_STATE="+a.state)
	return cmd.CombinedOutput()
}

// trace asks the daemon for one name and reports what it did with it.
func (a *App) trace(w http.ResponseWriter, r *http.Request) {
	name, err := cleanDomain(r.URL.Query().Get("name"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	q := new(dns.Msg).SetQuestion(dns.Fqdn(name), dns.TypeA)
	q.SetEdns0(dns.DefaultMsgSize, false)
	c := dns.Client{Timeout: 5 * time.Second}
	m, rtt, err := c.ExchangeContext(r.Context(), q, a.dnsAddr)
	if err == nil && m.Truncated {
		c.Net = "tcp"
		m, rtt, err = c.ExchangeContext(r.Context(), q, a.dnsAddr)
	}
	if err != nil {
		fail(w, http.StatusBadGateway, "The sinkhole didn't answer. Check that it is installed and running.")
		return
	}
	out := struct {
		lookup
		Rcode   string   `json:"rcode"`
		Answers []string `json:"answers"`
	}{lookup: lookup{Name: name, Type: "A", Micros: rtt.Microseconds()}, Rcode: dns.RcodeToString[m.Rcode], Answers: []string{}}
	for _, rr := range m.Answer {
		if rec, ok := rr.(*dns.A); ok {
			out.Answers = append(out.Answers, rec.A.String())
		}
	}
	if opt := m.IsEdns0(); opt != nil {
		for _, o := range opt.Option {
			if ede, ok := o.(*dns.EDNS0_EDE); ok && ede.InfoCode == dns.ExtendedErrorCodeBlocked {
				out.Status = "block"
			}
		}
	}
	if d := a.daemon(r.Context(), 0); d != nil {
		for i := len(d.Recent) - 1; i >= 0; i-- {
			if l := d.Recent[i]; l.Name == name && l.Type == "A" {
				out.lookup = l
				break
			}
		}
	}
	reply(w, out)
}

var listFiles = map[string]string{"allow": "allowlist.txt", "block": "blocklist.txt"}

func (a *App) listPath(list string) string { return filepath.Join(a.state, "user", listFiles[list]) }

func (a *App) getLists(w http.ResponseWriter, _ *http.Request) {
	a.files.Lock()
	defer a.files.Unlock()
	out := map[string][]string{}
	for list := range listFiles {
		lines, err := readLines(a.listPath(list))
		if err != nil {
			fail(w, http.StatusInternalServerError, "Couldn't read "+a.listPath(list)+".")
			return
		}
		out[list] = entries(lines)
	}
	reply(w, out)
}

// editList adds or removes one domain. Adding to one list takes the same entry
// off the other, because the allowlist would silently win.
func (a *App) editList(w http.ResponseWriter, r *http.Request) {
	list := r.PathValue("list")
	var in struct{ Add, Remove string }
	if listFiles[list] == "" || json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in) != nil || (in.Add == "") == (in.Remove == "") {
		fail(w, http.StatusBadRequest, "Name one domain to add or remove.")
		return
	}
	a.files.Lock()
	defer a.files.Unlock()
	var err error
	if in.Remove != "" {
		_, err = a.rewrite(list, in.Remove, "")
	} else {
		var name string
		if name, err = cleanDomain(in.Add); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		other := map[string]string{"allow": "block", "block": "allow"}[list]
		if _, err = a.rewrite(list, name, name); err == nil {
			_, err = a.rewrite(other, name, "")
		}
	}
	if err != nil {
		log.Printf("edit %s: %v", list, err)
		fail(w, http.StatusInternalServerError, "Couldn't save "+a.listPath(list)+". Check that the sinkhole is installed.")
		return
	}
	_ = exec.Command("dscacheutil", "-flushcache").Run() // best effort; blocked answers expire in 10 s anyway
	reply(w, map[string]bool{"ok": true})
}

// rewrite drops an entry and optionally appends one, leaving comments and other lines alone.
func (a *App) rewrite(list, drop, add string) (bool, error) {
	path := a.listPath(list)
	lines, err := readLines(path)
	if err != nil {
		return false, err
	}
	var out []string
	changed := add != ""
	for _, l := range lines {
		if entry(l) == drop {
			changed = true
			continue
		}
		out = append(out, l)
	}
	if !changed {
		return false, nil
	}
	if add != "" {
		out = append(out, add)
	}
	body := strings.Join(out, "\n")
	if body != "" {
		body += "\n"
	}
	// Same-directory temp file + rename, so the daemon never reads half a list.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".list-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	_, err = tmp.WriteString(body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return err == nil, err
}

func readLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(b) == 0) {
		return nil, nil
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n"), err
}

func entry(line string) string {
	line, _, _ = strings.Cut(line, "#")
	return strings.TrimSpace(line)
}

func entries(lines []string) []string {
	out := []string{}
	for _, l := range lines {
		if e := entry(l); e != "" {
			out = append(out, e)
		}
	}
	return out
}

var hostname = regexp.MustCompile(`^([a-z0-9_]([a-z0-9_-]*[a-z0-9_])?\.)+[a-z0-9]([a-z0-9-]*[a-z0-9])$`)

// cleanDomain accepts what people paste (a URL, "*.x", a trailing dot) and returns a bare domain.
func cleanDomain(in string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(in))
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "*."), ".")
	if _, ok := dns.IsDomainName(s); !ok || !hostname.MatchString(s) || net.ParseIP(s) != nil {
		return "", errors.New("Enter a full domain, like example.com.")
	}
	return s, nil
}
