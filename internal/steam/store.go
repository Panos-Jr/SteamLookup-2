// Package steam talks to Steam's public storefront endpoints.
package steam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"steamlookup/internal/netx"
)

// Item is one row in a result list.
type Item struct {
	AppID    int    `json:"appid"`
	Name     string `json:"name"`
	Image    string `json:"image"`
	Released string `json:"released"`
	Review   string `json:"review"`
}

// Query selects a page of the store catalogue.
type Query struct {
	Term  string `json:"term"`
	Feed  string `json:"feed"` // topsellers | popularnew | comingsoon | ""
	Tags  []int  `json:"tags"`
	Sort  string `json:"sort"`
	Start int    `json:"start"`
	Count int    `json:"count"`
}

// Page is a page of results.
type Page struct {
	Items []Item `json:"items"`
	Total int    `json:"total"`
	Start int    `json:"start"`
	Stale bool   `json:"stale"`
}

var (
	reAppURL  = regexp.MustCompile(`(?i)(?:steam(?:powered|community|db)?\.(?:com|info)/app/|steam://\w+/)(\d{1,9})`)
	reDigits  = regexp.MustCompile(`^\d{1,9}$`)
	reRowID   = regexp.MustCompile(`data-ds-appid="(\d+)"`)
	reTitle   = regexp.MustCompile(`(?s)<span class="title">(.*?)</span>`)
	reImg     = regexp.MustCompile(`<img src="([^"]+)"`)
	reRel     = regexp.MustCompile(`(?s)search_released[^>]*>(.*?)</div>`)
	reRev     = regexp.MustCompile(`search_review_summary[^>]*data-tooltip-html="([^"&]+)(?:&lt;br&gt;(\d+%))?`)
	reTags    = regexp.MustCompile(`<[^>]*>`)
	reSpace   = regexp.MustCompile(`\s+`)
	sortOrder = map[string]string{"released": "Released_DESC", "name": "Name_ASC", "reviews": "Reviews_DESC"}
)

// ParseAppID recognises a bare app ID or a Steam/SteamDB link.
func ParseAppID(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if m := reAppURL.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	if !reDigits.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0
}

// Strip turns an HTML fragment into one line of text.
func Strip(s string) string {
	s = reTags.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(html.UnescapeString(s), "\u00a0", " ")
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// Search returns a catalogue page.
func Search(ctx context.Context, c *netx.Client, q Query, force bool) (Page, error) {
	if q.Count <= 0 || q.Count > 100 {
		q.Count = 50
	}
	v := url.Values{}
	v.Set("query", "")
	v.Set("start", strconv.Itoa(max(q.Start, 0)))
	v.Set("count", strconv.Itoa(q.Count))
	v.Set("infinite", "1")
	v.Set("category1", "998")
	v.Set("ignore_preferences", "1")
	v.Set("cc", "us")
	v.Set("l", "english")
	if t := strings.TrimSpace(q.Term); t != "" {
		v.Set("term", t)
	} else if q.Feed != "" {
		v.Set("filter", q.Feed)
	}
	if s := sortOrder[q.Sort]; s != "" {
		v.Set("sort_by", s)
	}
	if len(q.Tags) > 0 {
		t := make([]string, len(q.Tags))
		for i, n := range q.Tags {
			t[i] = strconv.Itoa(n)
		}
		v.Set("tags", strings.Join(t, ","))
	}
	var raw struct {
		HTML  string `json:"results_html"`
		Total int    `json:"total_count"`
		Start int    `json:"start"`
	}
	m, err := c.GetJSON(ctx, netx.Request{
		URL: "https://store.steampowered.com/search/results/?" + v.Encode(), TTL: 10 * time.Minute, Force: force}, &raw)
	if err != nil {
		return Page{}, err
	}
	return Page{Items: parseRows(raw.HTML), Total: raw.Total, Start: raw.Start, Stale: m.Stale}, nil
}

func parseRows(h string) []Item {
	out := []Item{}
	seen := map[int]bool{}
	for _, row := range strings.Split(h, "<a href=")[1:] {
		id, t := reRowID.FindStringSubmatch(row), reTitle.FindStringSubmatch(row)
		if id == nil || t == nil {
			continue
		}
		n, _ := strconv.Atoi(id[1])
		if n == 0 || seen[n] {
			continue
		}
		seen[n] = true
		it := Item{AppID: n, Name: Strip(t[1])}
		if m := reImg.FindStringSubmatch(row); m != nil {
			it.Image = html.UnescapeString(m[1])
		}
		if m := reRel.FindStringSubmatch(row); m != nil {
			it.Released = Strip(m[1])
		}
		if m := reRev.FindStringSubmatch(row); m != nil {
			it.Review = strings.TrimSpace(m[1] + " " + m[2])
		}
		out = append(out, it)
	}
	return out
}

// Details is the part of appdetails we use.
type Details struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Short      string   `json:"short_description"`
	Header     string   `json:"header_image"`
	DRM        string   `json:"drm_notice"`
	Account    string   `json:"ext_user_account_notice"`
	Developers []string `json:"developers"`
	Publishers []string `json:"publishers"`
	Free       bool     `json:"is_free"`
	Price      struct {
		Text     string `json:"final_formatted"`
		Discount int    `json:"discount_percent"`
	} `json:"price_overview"`
	Genres []struct {
		Name string `json:"description"`
	} `json:"genres"`
	Platforms  map[string]bool `json:"platforms"`
	Metacritic struct {
		Score int `json:"score"`
	} `json:"metacritic"`
	Categories []struct {
		ID int `json:"id"`
	} `json:"categories"`
	Release struct {
		Soon bool   `json:"coming_soon"`
		Date string `json:"date"`
	} `json:"release_date"`
	AntiCheat []string `json:"-"` // store page only
	Kernel    bool     `json:"-"`
	EULAs     []string `json:"-"`
}

// ErrNoStorePage means Steam has no public listing for the app.
var ErrNoStorePage = errors.New("no public store page (delisted, region-locked or not a game)")

// AppDetails asks the JSON API, trying other regions when a title is hidden in one.
func AppDetails(ctx context.Context, c *netx.Client, appid int, force bool) (Details, netx.Meta, error) {
	for _, cc := range []string{"us", "gb", "jp"} {
		var raw map[string]struct {
			Success bool            `json:"success"`
			Data    json.RawMessage `json:"data"`
		}
		m, err := c.GetJSON(ctx, netx.Request{
			URL: fmt.Sprintf("https://store.steampowered.com/api/appdetails?appids=%d&cc=%s&l=english", appid, cc),
			TTL: time.Hour, Force: force}, &raw)
		if err != nil {
			return Details{}, m, err // rate limited or down: other regions would be too
		}
		var d Details
		if e, ok := raw[strconv.Itoa(appid)]; ok && e.Success && json.Unmarshal(e.Data, &d) == nil && d.Name != "" {
			d.Name, d.Short = html.UnescapeString(d.Name), html.UnescapeString(d.Short)
			return d, m, nil
		}
	}
	return Details{}, netx.Meta{}, ErrNoStorePage
}

// StorePage reads the notices shown on the public store page. It is cached
// separately by Steam from appdetails, so the two can disagree for a while,
// and only the page carries the official anti-cheat disclosure.
func StorePage(ctx context.Context, c *netx.Client, appid int, force bool) (Details, netx.Meta, error) {
	b, m, err := c.Get(ctx, netx.Request{
		URL: fmt.Sprintf("https://store.steampowered.com/app/%d/?l=english&cc=us", appid), TTL: time.Hour, Force: force})
	if err != nil {
		return Details{}, m, err
	}
	d, ok := parseStorePage(string(b))
	if !ok {
		return Details{}, m, ErrNoStorePage
	}
	return d, m, nil
}

var (
	rePageName = regexp.MustCompile(`(?s)id="appHubAppName"[^>]*>(.*?)</div>`)
	rePageImg  = regexp.MustCompile(`<meta property="og:image" content="([^"]+)"`)
	rePageBox  = regexp.MustCompile(`(?s)class="DRM_notice"[^>]*>(.*?)</div>`)
	rePageAC   = regexp.MustCompile(`(?s)class="anticheat_name"[^>]*>(.*?)(?:<span|</div>)`)
	rePageEULA = regexp.MustCompile(`href="(https://store\.steampowered\.com//?eula/\d+_eula_\d+)"`)
	rePageDate = regexp.MustCompile(`(?s)<div class="date">(.*?)</div>`)
)

func parseStorePage(h string) (Details, bool) {
	m := rePageName.FindStringSubmatch(h)
	if m == nil {
		return Details{}, false
	}
	d := Details{Name: Strip(m[1])}
	if i := rePageImg.FindStringSubmatch(h); i != nil {
		d.Header = html.UnescapeString(i[1])
	}
	if i := rePageDate.FindStringSubmatch(h); i != nil {
		d.Release.Date = Strip(i[1])
	}
	d.Kernel = strings.Contains(h, "Uses Kernel Level Anti-Cheat")
	for _, a := range rePageAC.FindAllStringSubmatch(h, -1) {
		if n := Strip(a[1]); n != "" {
			d.AntiCheat = append(d.AntiCheat, n)
		}
	}
	for _, e := range rePageEULA.FindAllStringSubmatch(h, -1) {
		d.EULAs = append(d.EULAs, e[1])
	}
	for _, b := range rePageBox.FindAllStringSubmatch(h, -1) {
		t := Strip(b[1])
		if _, v, ok := strings.Cut(t, "3rd-party DRM:"); ok {
			d.DRM = strings.TrimSpace(v)
		} else if _, v, ok := strings.Cut(t, "3rd-Party Account:"); ok {
			d.Account = strings.TrimSpace(v)
		}
	}
	return d, true
}
