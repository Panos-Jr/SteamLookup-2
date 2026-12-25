// Package sources checks the download sites the original SteamLookup knew about.
// The site list lives in sites.json, which is built into the program, so a
// site that goes down can be fixed without touching the Go code. A sites.json
// next to the exe, or in %AppData%\SteamLookup2, overrides the built-in one.
package sources

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

//go:embed sites.json
var embedded []byte

// Site is one download site. Kind marks the sites that need a different check;
// "gog" uses the JSON catalogue instead of the search page. Selenium is kept
// from the original list as a hint that the site needs JavaScript to search;
// it does not change how the check runs (a Cloudflare/JS page is detected and
// reported as "unknown" rather than "not found").
type Site struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	QueryURL string `json:"queryUrl"`
	Kind     string `json:"kind,omitempty"`
	Selenium bool   `json:"selenium,omitempty"`
}

// Sites is the list in use: an override file if one exists, otherwise the
// list built into the program.
var Sites []Site

func init() { Sites = load() }

func load() []Site {
	for _, p := range overridePaths() {
		b, err := os.ReadFile(p)
		if err != nil || len(b) == 0 {
			continue
		}
		var l []Site
		if json.Unmarshal(b, &l) == nil && len(l) > 0 {
			return l
		}
		log.Printf("sources: %s is not a valid site list; using the built-in one", p)
	}
	var l []Site
	if err := json.Unmarshal(embedded, &l); err != nil {
		log.Printf("sources: the built-in site list is damaged: %v", err)
		return nil
	}
	return l
}

// overridePaths returns the files that can override the built-in list, most
// preferred first: next to the exe (like the assets folder), then AppData.
func overridePaths() []string {
	var out []string
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), "sites.json"))
	}
	if d, err := os.UserConfigDir(); err == nil {
		out = append(out, filepath.Join(d, "SteamLookup2", "sites.json"))
	}
	return out
}

type Result struct {
	Name   string   `json:"name"`
	URL    string   `json:"url"`
	Status string   `json:"status"` // found | notfound | unknown | error
	Links  []string `json:"links,omitempty"`
	Error  string   `json:"error,omitempty"`
}

const (
	// searchTimeout is the longest a whole search can take. Lower is faster,
	// but sites slower than this are reported as errors.
	searchTimeout = 8 * time.Second

	catalogTimeout = 60 * time.Second // downloading the GOG catalogue
	catalogMaxAge  = 30 * time.Minute // before it is downloaded again
)

// httpClient keeps connections open between searches, which saves the DNS, TCP
// and TLS round trips from the second search on.
var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 5 * time.Second,
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     5 * time.Minute,
	},
}

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"

var (
	reTrademark = regexp.MustCompile(`[™®©]`)
	reNotWord   = regexp.MustCompile(`[^\w\s\-]`)
	reSpace     = regexp.MustCompile(`\s+`)
	reTags      = regexp.MustCompile(`(?is)<[^>]*>`)
	reLink      = regexp.MustCompile(`(?is)<a\s+[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
)

// CleanSearchName matches steam_lookup/utils.py.
func CleanSearchName(s string) string {
	s = reTrademark.ReplaceAllString(s, "")
	s = reNotWord.ReplaceAllString(s, "")
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// clean matches the original clean() used for GOG title matching.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > 127 || unicode.IsSpace(r) {
			continue
		}
		if strings.ContainsRune("\\/:*?\"<>|{}$!'\"&%`@+=,;.-", r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func stripTags(s string) string {
	s = reTags.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// CheckAll checks every site at the same time, so a search takes as long as the
// slowest site rather than the sum of several.
func CheckAll(ctx context.Context, game string) []Result {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	out := make([]Result, len(Sites))
	var wg sync.WaitGroup
	for i, site := range Sites {
		wg.Add(1)
		go func(i int, site Site) {
			defer wg.Done()
			out[i] = Check(ctx, site, game)
		}(i, site)
	}
	wg.Wait()
	return out
}

func Check(ctx context.Context, site Site, game string) Result {
	res := Result{Name: site.Name, URL: site.URL, Status: "notfound"}
	if site.Kind == "gog" {
		return checkGOG(ctx, site, game)
	}
	q := CleanSearchName(game)
	if q == "" {
		res.Status, res.Error = "error", "empty game name"
		return res
	}
	u := site.QueryURL + url.QueryEscape(q)
	res.URL = u
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		res.Status, res.Error = "error", "could not build the request"
		return res
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := httpClient.Do(req)
	if err != nil {
		res.Status, res.Error = "error", "request failed"
		return res
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return res
	}
	if resp.StatusCode >= 400 {
		res.Status, res.Error = "error", fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	body := string(raw)
	if links := extractLinks(body, q, site.URL); len(links) > 0 {
		res.Status, res.Links = "found", links
		return res
	}
	if readErr != nil {
		res.Status, res.Error = "error", "request failed"
		return res
	}
	low := strings.ToLower(body)
	challenge := strings.Contains(low, "just a moment") ||
		strings.Contains(low, "checking your browser") ||
		strings.Contains(low, "verifying you are human") ||
		strings.Contains(low, "enable javascript") || len(body) < 150
	if challenge {
		res.Status, res.Error = "unknown", "Cloudflare/JS challenge; open the site manually"
	}
	return res
}

// checkGOG looks the game up in the site's JSON catalogue. The catalogue
// lives at /catalog/games.json and each game at /games/<slug>/. The decoder
// accepts either an array of objects or a slug-keyed map, and several common
// title keys, so a schema change on the site's end does not kill the check.
// It is kept in memory, so only the first search has to download it.
func checkGOG(ctx context.Context, site Site, game string) Result {
	res := Result{Name: site.Name, URL: site.URL, Status: "notfound"}
	if q := CleanSearchName(game); q != "" {
		res.URL = site.QueryURL + url.QueryEscape(q)
	}
	base := strings.TrimRight(site.URL, "/")
	items, err := loadCatalog(ctx, base+"/catalog/games.json")
	if err != nil {
		res.Status, res.Error = "error", err.Error()
		return res
	}
	q := clean(game)
	for _, it := range items {
		if q != "" && strings.Contains(it.Title, q) {
			res.Status = "found"
			if it.Slug != "" {
				res.Links = []string{base + "/games/" + it.Slug + "/"}
			}
			return res
		}
	}
	return res
}

// catalogLoad is one download of a catalogue; done is closed when it finishes.
type catalogLoad struct {
	done  chan struct{}
	at    time.Time
	items []catalogItem
	err   error
}

var (
	catalogMu sync.Mutex
	catalogs  = map[string]*catalogLoad{}
)

// loadCatalog returns the catalogue at u, from memory if it is recent. The
// download is not tied to ctx: if a search gives up on it, it still completes
// and the next search can use it.
func loadCatalog(ctx context.Context, u string) ([]catalogItem, error) {
	catalogMu.Lock()
	c := catalogs[u]
	if c == nil || time.Since(c.at) > catalogMaxAge {
		c = &catalogLoad{done: make(chan struct{}), at: time.Now()}
		catalogs[u] = c
		go func() {
			c.items, c.err = fetchCatalog(u)
			if c.err != nil {
				catalogMu.Lock()
				delete(catalogs, u) // try again next time
				catalogMu.Unlock()
			}
			close(c.done)
		}()
	}
	catalogMu.Unlock()

	select {
	case <-c.done:
		return c.items, c.err
	case <-ctx.Done():
		return nil, errors.New("request failed")
	}
}

// fetchCatalog downloads the catalogue. Titles are returned already cleaned.
func fetchCatalog(u string) ([]catalogItem, error) {
	ctx, cancel := context.WithTimeout(context.Background(), catalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("could not build the request")
	}
	req.Header.Set("User-Agent", browserUA)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, errors.New("request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, errors.New("request failed")
	}
	items, ok := decodeArray(raw)
	if !ok {
		items, ok = decodeMap(raw)
	}
	if !ok {
		return nil, errors.New("unreadable site response")
	}
	for i := range items {
		items[i].Title = clean(items[i].Title)
	}
	return items, nil
}

type catalogItem struct{ Slug, Title string }

func decodeArray(raw json.RawMessage) ([]catalogItem, bool) {
	var arr []map[string]any
	if json.Unmarshal(raw, &arr) != nil || len(arr) == 0 {
		return nil, false
	}
	out := make([]catalogItem, 0, len(arr))
	for _, m := range arr {
		out = append(out, catalogItem{str(m, "slug", "id"), str(m, "title", "name", "game", "game_name", "full_title")})
	}
	return out, true
}

func decodeMap(raw json.RawMessage) ([]catalogItem, bool) {
	var mp map[string]map[string]any
	if json.Unmarshal(raw, &mp) != nil || len(mp) == 0 {
		return nil, false
	}
	out := make([]catalogItem, 0, len(mp))
	for slug, m := range mp {
		t := str(m, "title", "name", "game", "game_name", "full_title")
		if t == "" {
			t = slug
		}
		out = append(out, catalogItem{slug, t})
	}
	return out, true
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// extractLinks returns the links whose text contains query. Running reLink over
// a whole page is slow, so it is only used on links that mention the game.
func extractLinks(body, query, base string) []string {
	q := clean(query)
	if q == "" {
		return nil
	}
	baseU, _ := url.Parse(base)
	seen := map[string]bool{}
	var out []string
	for pos := 0; ; {
		start := indexTag(body, pos, "<a")
		if start < 0 {
			return out
		}
		pos = start + 2
		if pos >= len(body) || !strings.ContainsRune(" \t\r\n\f", rune(body[pos])) {
			continue // <article>, <abbr> and so on
		}
		end := indexTag(body, pos, "</a>")
		if end < 0 {
			return out
		}
		end += len("</a>")
		link := body[start:end]
		if !strings.Contains(clean(textOf(link)), q) {
			continue
		}
		m := reLink.FindStringSubmatch(link)
		if m == nil || !strings.Contains(clean(stripTags(m[2])), q) {
			continue
		}
		pos = end
		href := html.UnescapeString(m[1])
		if u, err := url.Parse(href); err == nil && baseU != nil {
			href = baseU.ResolveReference(u).String()
		}
		if !strings.HasPrefix(href, "http") || seen[href] {
			continue
		}
		seen[href] = true
		out = append(out, href)
	}
}

// indexTag finds tag in s at or after from, ignoring case.
func indexTag(s string, from int, tag string) int {
	for {
		i := strings.IndexByte(s[from:], '<')
		if i < 0 || from+i+len(tag) > len(s) {
			return -1
		}
		from += i
		if strings.EqualFold(s[from:from+len(tag)], tag) {
			return from
		}
		from++
	}
}

// textOf is a fast stripTags for spotting links worth a closer look.
func textOf(s string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i:], '>')
		if j < 0 {
			break
		}
		b.WriteString(s[:i])
		s = s[i+j+1:]
	}
	b.WriteString(s)
	return html.UnescapeString(b.String())
}