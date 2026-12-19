// Package feeds reads real news from RSS and Atom feeds for the Newsroom's
// scouts.
//
// Feed text is untrusted: anyone who controls a feed controls what lands in a
// prompt and on a web page. This package therefore (1) fetches only over http
// and https, refuses to connect to loopback, private, link-local and similar
// addresses so a feed list cannot be used to probe your own network, (2) caps
// download size and time, and (3) cleans every field to plain single-line text
// (see Clean). It does not follow instructions found in feeds and it never
// executes anything it downloads.
package feeds

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed default.json
var defaultJSON []byte

const (
	defaultMax     = 15
	hardMax        = 40
	defaultMaxAge  = 7
	hardMaxAge     = 60
	maxFeedsPerSrc = 8
)

// SourceConfig lists the feeds behind one scout.
type SourceConfig struct {
	Feeds []string `json:"feeds"`
	Max   int      `json:"max,omitempty"` // newest items kept per run, default 15, at most 40
}

// Config maps scout source names (without the "scout-" prefix) to feeds.
type Config struct {
	MaxAgeDays int                     `json:"maxAgeDays,omitempty"` // items older than this are dropped, default 7
	Sources    map[string]SourceConfig `json:"sources"`
}

// Default is the feed list that ships with the Newsroom.
func Default() Config {
	c, err := parseConfig(defaultJSON)
	if err != nil {
		panic("feeds: embedded default.json is invalid: " + err.Error())
	}
	return c
}

// Load reads a feed list from a JSON file.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c, err := parseConfig(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parseConfig(data []byte) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Validate checks the list against the scout names the Newsroom actually has.
func (c Config) Validate(known []string) error {
	if c.MaxAgeDays < 0 || c.MaxAgeDays > hardMaxAge {
		return fmt.Errorf("maxAgeDays must be between 1 and %d", hardMaxAge)
	}
	ks := map[string]bool{}
	for _, k := range known {
		ks[k] = true
	}
	for name, s := range c.Sources {
		if !ks[name] {
			return fmt.Errorf("unknown source %q (known: %s)", name, strings.Join(known, ", "))
		}
		if s.Max < 0 || s.Max > hardMax {
			return fmt.Errorf("source %q: max must be between 1 and %d", name, hardMax)
		}
		if len(s.Feeds) > maxFeedsPerSrc {
			return fmt.Errorf("source %q: at most %d feeds", name, maxFeedsPerSrc)
		}
		for _, f := range s.Feeds {
			u, err := url.Parse(f)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
				return fmt.Errorf("source %q: %q is not an http or https URL without credentials", name, f)
			}
		}
	}
	for _, k := range known {
		if len(c.Sources[k].Feeds) == 0 {
			return fmt.Errorf("source %q has no feeds", k)
		}
	}
	return nil
}

// Options tune a Fetcher. The zero value is right for real use.
type Options struct {
	Timeout   time.Duration // per feed, default 15s
	MaxBytes  int64         // per feed, default 2 MiB
	UserAgent string
	// AllowLocal lets the fetcher reach loopback and private addresses. It
	// exists only so tests can use a local server; the command line has no
	// way to set it.
	AllowLocal bool
	Now        func() time.Time
}

// Fetcher downloads and cleans feeds. It is safe for concurrent use.
type Fetcher struct {
	cfg    Config
	opt    Options
	client *http.Client
}

// FeedError is one feed that failed while others may have worked.
type FeedError struct {
	URL string
	Err error
}

func (e FeedError) Error() string { return e.URL + ": " + e.Err.Error() }

// Result is what one source produced.
type Result struct {
	Items  []Item
	Errors []FeedError // feeds that failed; Items is still usable if non-empty
}

func NewFetcher(cfg Config, opt Options) (*Fetcher, error) {
	if opt.Timeout <= 0 {
		opt.Timeout = 15 * time.Second
	}
	if opt.MaxBytes <= 0 {
		opt.MaxBytes = 2 << 20
	}
	if opt.UserAgent == "" {
		opt.UserAgent = "ErgoNewsroom/1.0 (RSS reader; +https://github.com/nds9702/ergo_newsletter)"
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if cfg.MaxAgeDays == 0 {
		cfg.MaxAgeDays = defaultMaxAge
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if !opt.AllowLocal && blockedIP(net.ParseIP(host)) {
			return fmt.Errorf("refusing to connect to %s: not a public internet address", host)
		}
		return nil
	}}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		// No Proxy: the address check above applies to the real destination.
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   opt.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 4 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("redirect to a non-http URL refused")
			}
			return nil
		},
	}
	return &Fetcher{cfg: cfg, opt: opt, client: client}, nil
}

// Config returns the feed list in use.
func (f *Fetcher) Config() Config { return f.cfg }

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 0 || cgnat.Contains(v4) {
			return true
		}
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

// FetchFeed downloads and parses one feed.
func (f *Fetcher) FetchFeed(ctx context.Context, feedURL string) ([]Item, error) {
	u, err := url.Parse(feedURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("not an http or https URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.opt.UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml;q=0.9, text/xml;q=0.8, */*;q=0.5")
	res, err := f.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL is already in FeedError
		}
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, f.opt.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > f.opt.MaxBytes {
		return nil, fmt.Errorf("feed is larger than %d bytes", f.opt.MaxBytes)
	}
	return Parse(data, feedURL)
}

// FetchSource reads every feed of one source in parallel and returns the
// newest distinct items, at most the source's Max. If some feeds fail the
// others still count; the error is returned only if nothing usable came back.
func (f *Fetcher) FetchSource(ctx context.Context, name string) (Result, error) {
	sc, ok := f.cfg.Sources[name]
	if !ok || len(sc.Feeds) == 0 {
		return Result{}, fmt.Errorf("no feeds configured for source %q", name)
	}
	max := sc.Max
	if max <= 0 {
		max = defaultMax
	}
	type one struct {
		items []Item
		err   error
	}
	results := make([]one, len(sc.Feeds))
	var wg sync.WaitGroup
	for i, u := range sc.Feeds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := f.FetchFeed(ctx, u)
			results[i] = one{items, err}
		}()
	}
	wg.Wait()

	var res Result
	var all []Item
	for i, r := range results {
		if r.err != nil {
			res.Errors = append(res.Errors, FeedError{URL: sc.Feeds[i], Err: r.err})
			continue
		}
		all = append(all, r.items...)
	}
	res.Items = f.pick(all, max)
	if len(res.Items) == 0 {
		if len(res.Errors) > 0 {
			return res, fmt.Errorf("no feed of %q could be read (%d failed), first: %v", name, len(res.Errors), res.Errors[0])
		}
		return res, fmt.Errorf("no items newer than %d days in the feeds of %q", f.cfg.MaxAgeDays, name)
	}
	return res, nil
}

// pick drops stale items, removes duplicates (same link or same title), puts
// the newest first and keeps at most max.
func (f *Fetcher) pick(all []Item, max int) []Item {
	now := f.opt.Now()
	cutoff := now.Add(-time.Duration(f.cfg.MaxAgeDays) * 24 * time.Hour)
	var kept []Item
	for _, it := range all {
		if !it.Published.IsZero() {
			if it.Published.Before(cutoff) {
				continue
			}
			if it.Published.After(now.Add(48 * time.Hour)) {
				it.Published = time.Time{} // a date far in the future is not to be trusted to sort first
			}
		}
		kept = append(kept, it)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := kept[i].Published, kept[j].Published
		switch {
		case a.IsZero() != b.IsZero():
			return !a.IsZero() // dated items before undated ones
		default:
			return a.After(b)
		}
	})
	seenLink, seenTitle := map[string]bool{}, map[string]bool{}
	var out []Item
	for _, it := range kept {
		tk := titleKey(it.Title)
		if seenTitle[tk] || (it.Link != "" && seenLink[it.Link]) {
			continue
		}
		seenTitle[tk] = true
		if it.Link != "" {
			seenLink[it.Link] = true
		}
		out = append(out, it)
		if len(out) == max {
			break
		}
	}
	return out
}

func titleKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			b.WriteRune(r)
		}
	}
	return b.String()
}
