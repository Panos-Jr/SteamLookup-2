// Package sources checks the download sites the original SteamLookup knew about.
package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

type Site struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	QueryURL string `json:"queryUrl"`
	Selenium bool   `json:"selenium,omitempty"`
}

type Result struct {
	Name   string   `json:"name"`
	URL    string   `json:"url"`
	Status string   `json:"status"` // found | notfound | unknown | error
	Links  []string `json:"links,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// Ported from the original steam_lookup/config.py.
var Sites = []Site{
	{"GOG Games ⭐", "https://gog-games.to", "https://gog-games.to/?search=", false},
	{"Online-Fix ⭐", "https://online-fix.me", "https://online-fix.me/index.php?do=search&subaction=search&story=", true},
	{"SteamRIP ⭐", "https://steamrip.com", "https://steamrip.com/?s=", true},
	{"FitGirl Repacks ⭐", "https://fitgirl-repacks.site", "https://fitgirl-repacks.site/?s=", false},
	{"Dodi Repacks ⭐", "https://dodi-repacks.site", "https://dodi-repacks.site/?s=", true},
	{"Vimm's Lair ⭐", "https://vimm.net", "https://vimm.net/vault/?p=list&q=", false},
	{"Ova Games", "https://ovagames.com", "https://ovagames.com/?s=", false},
	{"ElEnemigos", "https://elenemigos.com", "https://elenemigos.com/?g_name=", false},
	{"GameDrive", "https://gamedrive.org", "https://gamedrive.org/?s=", false},
	{"GAMESPACK", "https://gamespack.net", "https://gamespack.net/?s=", false},
	{"GLOAD", "https://gload.to", "https://gload.to/?s=", false},
	{"Games 4 U", "https://g4u.to", "https://g4u.to/en/search/", false},
	{"Games4U", "https://games4u.org", "https://games4u.org/?s=", false},
	{"Gamdie", "https://gamdie.com", "https://gamdie.com/?s=", false},
	{"AnkerGames", "https://ankergames.net", "https://ankergames.net/search/", false},
	{"Rom Hustler", "https://romhustler.org", "https://romhustler.org/roms/search?query=", false},
	{"Romulation", "https://www.romulation.org", "https://www.romulation.org/roms/search?query=", false},
	{"Blueroms", "https://www.blueroms.ws", "https://www.blueroms.ws/search?g=0&p=0&q=", false},
	{"Romspure", "https://romspure.cc", "https://romspure.cc/?s=", false},
	{"Nxbrew", "https://nxbrew.net", "https://nxbrew.net/?s=", false},
	{"EpicRoms", "https://epicroms.net", "https://epicroms.net/?s=", false},
	{"Abandonware Games", "https://abandonwaregames.net", "https://abandonwaregames.net/search.php?q=", false},
	{"My Abandonware", "https://www.myabandonware.com", "https://www.myabandonware.com/search/q/", false},
	{"Old Games Download", "https://oldgamesdownload.com", "https://oldgamesdownload.com/search/?s=", false},
	{"Old-Games.RU", "https://www.old-games.ru", "https://www.old-games.ru/catalog/?gamename=", false},
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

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

func CheckAll(ctx context.Context, game string) []Result {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out := make([]Result, len(Sites))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, site := range Sites {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, site Site) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i] = Check(ctx, site, game)
		}(i, site)
	}
	wg.Wait()
	return out
}

func Check(ctx context.Context, site Site, game string) Result {
	res := Result{Name: site.Name, URL: site.URL, Status: "notfound"}
	if strings.HasPrefix(site.URL, "https://gog-games.to") {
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
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode == http.StatusNotFound {
		return res
	}
	if resp.StatusCode >= 400 {
		res.Status, res.Error = "error", fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}
	low := strings.ToLower(string(body))
	challenge := strings.Contains(low, "just a moment") ||
		strings.Contains(low, "checking your browser") ||
		strings.Contains(low, "verifying you are human") ||
		strings.Contains(low, "enable javascript") || len(body) < 150
	if challenge {
		res.Status, res.Error = "unknown", "Cloudflare/JS challenge; open the site manually"
		return res
	}
	if links := extractLinks(string(body), q, site.URL); len(links) > 0 {
		res.Status, res.Links = "found", links
	}
	return res
}

func checkGOG(ctx context.Context, site Site, game string) Result {
	res := Result{Name: site.Name, URL: site.URL, Status: "notfound"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://gog-games.to/api/web/all-games", nil)
	if err != nil {
		res.Status, res.Error = "error", "could not build the request"
		return res
	}
	req.Header.Set("User-Agent", browserUA)
	resp, err := httpClient.Do(req)
	if err != nil {
		res.Status, res.Error = "error", "request failed"
		return res
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		res.Status, res.Error = "error", fmt.Sprintf("HTTP %d", resp.StatusCode)
		return res
	}
	var items []struct {
		Slug  string `json:"slug"`
		Title string `json:"title"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&items); err != nil {
		res.Status, res.Error = "error", "unreadable site response"
		return res
	}
	q := clean(game)
	for _, it := range items {
		if q != "" && strings.Contains(clean(it.Title), q) {
			res.Status = "found"
			res.Links = []string{"https://gog-games.to/game/" + it.Slug}
			return res
		}
	}
	return res
}

func extractLinks(body, query, base string) []string {
	q := clean(query)
	baseU, _ := url.Parse(base)
	seen := map[string]bool{}
	var out []string
	for _, m := range reLink.FindAllStringSubmatch(body, -1) {
		text := clean(stripTags(m[2]))
		if q == "" || !strings.Contains(text, q) {
			continue
		}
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
	return out
}