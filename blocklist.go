package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

var preambleNames = map[string]struct{}{
	"0.0.0.0": {}, "localhost": {}, "localhost.localdomain": {},
	"local": {}, "broadcasthost": {},
	"ip6-localhost": {}, "ip6-loopback": {}, "ip6-localnet": {},
	"ip6-mcastprefix": {}, "ip6-allnodes": {}, "ip6-allrouters": {}, "ip6-allhosts": {},
}

// List maps a domain to whether it also covers its subdomains.
// Hosts-file entries are exact (as AdGuard Home treats them); plain domain,
// "*.x" and "||x^" entries cover subdomains too.
type List struct {
	names map[string]bool
}

func (l *List) Len() int {
	if l == nil {
		return 0
	}
	return len(l.names)
}

// Contains checks the name itself, then each parent: a.b.c, b.c, c.
func (l *List) Contains(name string) bool {
	if l.Len() == 0 {
		return false
	}
	start := time.Now()
	defer func() { blocklistLatency.Observe(time.Since(start).Seconds()) }()
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if _, ok := l.names[name]; ok {
		return true
	}
	for i := strings.IndexByte(name, '.'); i >= 0; i = strings.IndexByte(name, '.') {
		name = name[i+1:]
		if suffix, ok := l.names[name]; ok && suffix {
			return true
		}
	}
	return false
}

func ParseList(r io.Reader) (*List, error) {
	l := &List{names: make(map[string]bool)}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" || line[0] == '!' || line[0] == '[' || strings.HasPrefix(line, "@@") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 { // hosts format: "0.0.0.0 name [name...]"
			for _, n := range fields[1:] {
				add(l, n, false)
			}
			continue
		}
		n := strings.TrimPrefix(strings.TrimPrefix(fields[0], "||"), "*.")
		add(l, strings.TrimSuffix(n, "^"), true)
	}
	return l, sc.Err()
}

func add(l *List, name string, suffix bool) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	// Single labels ("localhost", or a stray "com") are never blocked.
	if _, skip := preambleNames[name]; skip || !strings.Contains(name, ".") {
		return
	}
	if name == "" || strings.ContainsAny(name, "/:*^$|") {
		return
	}
	if suffix || !l.names[name] {
		l.names[name] = suffix
	}
}

func LoadListFile(path string) (*List, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseList(f)
}

var errHTML = errors.New("got an HTML page, not a blocklist")

// fetchList downloads a list and rejects what Pi-hole and AdGuard Home reject:
// non-200, empty bodies and HTML error pages.
func fetchList(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: status %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	head := bytes.ToLower(bytes.TrimSpace(body[:min(len(body), 512)]))
	if bytes.HasPrefix(head, []byte("<!doctype")) || bytes.HasPrefix(head, []byte("<html")) {
		return nil, errHTML
	}
	return body, nil
}

// Lists holds the live blocklist and allowlist. Reload never leaves the server
// without a list: a bad download keeps the previous one.
type Lists struct {
	block  atomic.Pointer[List] // the downloaded list
	custom atomic.Pointer[List] // your own additions
	allow  atomic.Pointer[List]

	source     string // file path or http(s) URL
	cachePath  string // last good download, used when the URL is unreachable at startup
	allowPath  string
	allowMod   time.Time // only touched by the goroutine that reloads
	customPath string
	customMod  time.Time // likewise
	minDomains int
}

func (ls *Lists) Blocked(name string) bool {
	return ls.custom.Load().Contains(name) || ls.block.Load().Contains(name)
}
func (ls *Lists) Allowed(name string) bool { return ls.allow.Load().Contains(name) }

func (ls *Lists) Reload(ctx context.Context) error {
	if _, err := ls.ReloadUser(); err != nil {
		return err
	}
	l, err := ls.loadBlock(ctx)
	if err == nil && l.Len() < ls.minDomains {
		err = fmt.Errorf("blocklist has %d domains, want at least %d", l.Len(), ls.minDomains)
	}
	if err != nil {
		if ls.block.Load() != nil {
			return fmt.Errorf("kept previous blocklist: %w", err)
		}
		if ls.cachePath == "" {
			return err
		}
		cached, cerr := LoadListFile(ls.cachePath)
		if cerr != nil || cached.Len() < ls.minDomains {
			return fmt.Errorf("%w (and no usable cached list)", err)
		}
		l = cached
	}
	ls.block.Store(l)
	return err
}

// ReloadUser re-reads the allowlist and the custom blocklist if their files
// changed since the last read, so editing them is enough: no signal, no root.
func (ls *Lists) ReloadUser() (bool, error) {
	allow, err := reloadFile(ls.allowPath, &ls.allow, &ls.allowMod)
	if err != nil {
		return false, fmt.Errorf("allowlist: %w", err)
	}
	custom, err := reloadFile(ls.customPath, &ls.custom, &ls.customMod)
	if err != nil {
		return allow, fmt.Errorf("custom blocklist: %w", err)
	}
	return allow || custom, nil
}

func reloadFile(path string, list *atomic.Pointer[List], mod *time.Time) (bool, error) {
	if path == "" {
		return false, nil
	}
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		changed := list.Load().Len() > 0
		list.Store(nil)
		*mod = time.Time{}
		return changed, nil
	}
	if err != nil {
		return false, err
	}
	if st.ModTime().Equal(*mod) && list.Load() != nil {
		return false, nil
	}
	l, err := LoadListFile(path)
	if err != nil {
		return false, err
	}
	list.Store(l)
	*mod = st.ModTime()
	return true, nil
}

func (ls *Lists) loadBlock(ctx context.Context) (*List, error) {
	if !strings.HasPrefix(ls.source, "http://") && !strings.HasPrefix(ls.source, "https://") {
		return LoadListFile(ls.source)
	}
	body, err := fetchList(ctx, ls.source)
	if err != nil {
		return nil, err
	}
	l, err := ParseList(bytes.NewReader(body))
	if err != nil || l.Len() < ls.minDomains || ls.cachePath == "" {
		return l, err
	}
	// Same-directory temp file + rename, so a crash never leaves a half-written cache.
	tmp, err := os.CreateTemp(filepath.Dir(ls.cachePath), ".blocklist-*")
	if err == nil {
		_, err = tmp.Write(body)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), ls.cachePath)
		}
		if err != nil {
			os.Remove(tmp.Name())
		}
	}
	return l, nil // a failed cache write must not reject a good list
}
