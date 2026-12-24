// Package netx is the single door to the network: pooled HTTP/2 connections,
// per-host concurrency limits, bounded retries, request de-duplication and a
// disk cache that can serve stale data when a source is down.
package netx

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
	// AppUA identifies us honestly to community-run services.
	AppUA    = "SteamLookup/2.0 (+https://github.com/Panos-Jr/SteamLookup)"
	maxBody  = 24 << 20
	maxStale = 30 * 24 * time.Hour
)

// Meta describes where a response came from.
type Meta struct {
	FetchedAt time.Time
	FromCache bool
	Stale     bool // served from an expired cache entry because the source failed
}

// StatusError is a non-2xx response.
type StatusError struct {
	Code       int
	Host       string
	retryAfter time.Duration
}

func (e *StatusError) Error() string {
	switch e.Code {
	case 403:
		return e.Host + " refused the request (403)"
	case 404:
		return "not found on " + e.Host
	case 429:
		return e.Host + " is rate limiting requests (429)"
	}
	return fmt.Sprintf("%s answered HTTP %d", e.Host, e.Code)
}

// Request options.
type Request struct {
	URL   string
	TTL   time.Duration
	Force bool // skip a fresh cache entry
	UA    string
}

type call struct {
	done chan struct{}
	body []byte
	meta Meta
	err  error
}

// Client is safe for concurrent use.
type Client struct {
	http *http.Client
	dir  string

	mu     sync.Mutex
	hosts  map[string]chan struct{}
	flight map[string]*call
}

// New creates a client caching below dir ("" disables the disk cache).
func New(dir string) *Client {
	if dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 6 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
	}
	return &Client{
		http:   &http.Client{Transport: tr, Timeout: 25 * time.Second},
		dir:    dir,
		hosts:  map[string]chan struct{}{},
		flight: map[string]*call{},
	}
}

func (c *Client) slot(host string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.hosts[host]
	if !ok {
		s = make(chan struct{}, 6)
		c.hosts[host] = s
	}
	return s
}

// Get fetches a URL through the cache.
func (c *Client) Get(ctx context.Context, r Request) ([]byte, Meta, error) {
	if !r.Force {
		if b, at, ok := c.load(r.URL); ok && time.Since(at) < r.TTL {
			return b, Meta{FetchedAt: at, FromCache: true}, nil
		}
	}

	c.mu.Lock()
	if f, ok := c.flight[r.URL]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.body, f.meta, f.err
		case <-ctx.Done():
			return nil, Meta{}, ctx.Err()
		}
	}
	f := &call{done: make(chan struct{})}
	c.flight[r.URL] = f
	c.mu.Unlock()

	// The shared fetch must not die because the first caller navigated away.
	go func() {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
		defer cancel()
		f.body, f.meta, f.err = c.fetch(fctx, r)
		c.mu.Lock()
		delete(c.flight, r.URL)
		c.mu.Unlock()
		close(f.done)
	}()

	select {
	case <-f.done:
		return f.body, f.meta, f.err
	case <-ctx.Done():
		if b, at, ok := c.load(r.URL); ok && time.Since(at) < maxStale {
			return b, Meta{FetchedAt: at, FromCache: true, Stale: true}, nil
		}
		return nil, Meta{}, ctx.Err()
	}
}

// GetJSON fetches and decodes.
func (c *Client) GetJSON(ctx context.Context, r Request, out any) (Meta, error) {
	b, m, err := c.Get(ctx, r)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, out); err != nil {
		c.drop(r.URL) // never keep a poisoned entry
		u, _ := url.Parse(r.URL)
		return m, fmt.Errorf("%s sent an unreadable response", u.Host)
	}
	return m, nil
}

func (c *Client) fetch(ctx context.Context, r Request) ([]byte, Meta, error) {
	var last error
	for try := 0; try < 3; try++ {
		if try > 0 {
			wait := time.Duration(300*(1<<try))*time.Millisecond + time.Duration(rand.Intn(200))*time.Millisecond
			var se *StatusError
			if errors.As(last, &se) && se.retryAfter > wait {
				wait = se.retryAfter
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				last = ctx.Err()
			}
			if ctx.Err() != nil {
				break
			}
		}
		b, err := c.once(ctx, r)
		if err == nil {
			now := time.Now()
			c.store(r.URL, b, now)
			return b, Meta{FetchedAt: now}, nil
		}
		last = err
		var se *StatusError
		if errors.As(err, &se) && se.Code != 429 && se.Code < 500 {
			break // a firm answer; retrying will not change it
		}
	}
	if b, at, ok := c.load(r.URL); ok && time.Since(at) < maxStale {
		return b, Meta{FetchedAt: at, FromCache: true, Stale: true}, nil
	}
	return nil, Meta{}, friendly(last)
}

func (c *Client) once(ctx context.Context, r Request) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if err != nil {
		return nil, err
	}
	s := c.slot(req.URL.Host)
	select {
	case s <- struct{}{}:
		defer func() { <-s }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ua := r.UA
	if ua == "" {
		ua = browserUA
	}
	req.Header.Set("User-Agent", ua)
	if r.Force {
		req.Header.Set("Cache-Control", "no-cache")
	}
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	if req.URL.Host == "store.steampowered.com" {
		// Declares an adult viewer so mature titles return data, not an age form.
		req.Header.Set("Cookie", "birthtime=0; mature_content=1; wants_mature_content=1; Steam_Language=english")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		e := &StatusError{Code: resp.StatusCode, Host: req.URL.Host}
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 && n <= 5 {
			e.retryAfter = time.Duration(n) * time.Second
		}
		return nil, e
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBody))
}

func friendly(err error) error {
	var se *StatusError
	var de *net.DNSError
	switch {
	case err == nil:
		return errors.New("request failed")
	case errors.As(err, &se):
		return se
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("timed out")
	case errors.As(err, &de):
		return errors.New("no connection (could not resolve " + de.Name + ")")
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return errors.New("timed out")
		}
		return fmt.Errorf("connection failed: %v", ue.Err)
	}
	return err
}

// ---- disk cache ----------------------------------------------------------

func (c *Client) path(u string) string {
	h := sha1.Sum([]byte(u))
	return filepath.Join(c.dir, hex.EncodeToString(h[:])+".bin")
}

func (c *Client) load(u string) ([]byte, time.Time, bool) {
	if c.dir == "" {
		return nil, time.Time{}, false
	}
	p := c.path(u)
	st, err := os.Stat(p)
	if err != nil {
		return nil, time.Time{}, false
	}
	b, err := os.ReadFile(p)
	return b, st.ModTime(), err == nil && len(b) > 0
}

func (c *Client) store(u string, b []byte, _ time.Time) {
	if c.dir == "" || len(b) == 0 {
		return
	}
	// Write-then-rename so a crash can never leave half an entry behind.
	t, err := os.CreateTemp(c.dir, "tmp-*")
	if err != nil {
		return
	}
	_, werr := t.Write(b)
	cerr := t.Close()
	if werr != nil || cerr != nil || os.Rename(t.Name(), c.path(u)) != nil {
		_ = os.Remove(t.Name())
	}
}

func (c *Client) drop(u string) {
	if c.dir != "" {
		_ = os.Remove(c.path(u))
	}
}

// Prune removes entries older than maxStale and abandoned temp files.
func (c *Client) Prune() { c.sweep(maxStale) }

// Clear empties the cache.
func (c *Client) Clear() { c.sweep(-1) }

func (c *Client) sweep(age time.Duration) {
	if c.dir == "" {
		return
	}
	es, _ := os.ReadDir(c.dir)
	for _, e := range es {
		if i, err := e.Info(); err == nil && !e.IsDir() && time.Since(i.ModTime()) > age {
			_ = os.Remove(filepath.Join(c.dir, e.Name()))
		}
	}
}
