// Package drm decides which DRM a Steam game uses by asking several
// independent sources at once and weighing what they say.
package drm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"steamlookup/internal/local"
	"steamlookup/internal/netx"
	"steamlookup/internal/steam"
)

// Report is the complete, incrementally updated answer for one game.
// Report is the complete, incrementally updated answer for one game.
type Report struct {
	AppID     int            `json:"appid"`
	Seq       int            `json:"seq"`
	Name      string         `json:"name"`
	Type      string         `json:"type"`
	Header    string         `json:"header"`
	Short     string         `json:"short"`
	Developer string         `json:"developer"`
	Publisher string         `json:"publisher"`
	Released  string         `json:"released"`
	Soon      bool           `json:"soon"`
	Info      [][2]string    `json:"info"`     // further store details, label and value
	Playtime  int            `json:"playtime"` // minutes, -1 when unknown
	Updated   string         `json:"updated"`  // last public build
	Installed bool           `json:"installed"`
	WikiPage  string         `json:"wikiPage,omitempty"` // set for a PCGamingWiki-only lookup
	Sources   []SourceResult `json:"sources"`
	Verdict   Verdict        `json:"verdict"`
	Millis    int64          `json:"ms"`
}

// Engine runs lookups.
type Engine struct {
	Net     *netx.Client
	Tracker *Tracker

	acMu sync.Mutex
	acAt time.Time
	ac   map[string][]string
}

// NewEngine wires an engine.
func NewEngine(n *netx.Client) *Engine { return &Engine{Net: n, Tracker: NewTracker(n)} }

var sourceNames = []struct{ id, name string }{
	{SrcLocal, "Installed files"},
	{SrcAPI, "Steam store API"},
	{SrcPage, "Steam store page"},
	{SrcCurator, "Denuvo tracker"},
	{SrcWiki, "PCGamingWiki"},
	{SrcEULA, "Licence agreement"},
	{SrcNews, "Developer announcements"},
	{SrcBuild, "Steam build data"},
	{SrcAC, "Anti-cheat database"},
}

type job func(ctx context.Context, s *SourceResult) error

// Lookup queries every source in parallel. emit is called, never concurrently,
// each time another source has answered, so a UI can show results as they land.
// game may be nil when the title is not installed.
func (e *Engine) Lookup(ctx context.Context, appid int, force bool, game *local.Game, emit func(Report)) Report {
	start := time.Now()
	rep := Report{AppID: appid, Installed: game != nil, Info: [][2]string{}, Playtime: -1}
	if game != nil {
		rep.Playtime = game.Playtime
	}
	for _, s := range sourceNames {
		rep.Sources = append(rep.Sources, SourceResult{ID: s.id, Name: s.name, Status: "pending", Evidence: []Evidence{}})
	}
	// Hand-made entries only take up a line where there is one.
	if m, ok := manual[appid]; ok {
		rep.Sources = append([]SourceResult{m.source()}, rep.Sources...)
	}
	if t, ok := e.Tracker.Get(appid); ok {
		rep.Name = t.Name
	}
	if game != nil {
		rep.Name = game.Name
	}

	var mu sync.Mutex
	publish := func(change func()) {
		mu.Lock()
		defer mu.Unlock()
		change()
		rep.Seq++
		rep.Millis = time.Since(start).Milliseconds()
		rep.Verdict = Resolve(rep.Sources)
		for _, s := range rep.Sources {
			if s.ID == SrcPage && s.Status == "ok" {
				rep.Verdict.Kernel = strings.Contains(s.Summary, "kernel-level")
			}
		}
		if emit != nil && ctx.Err() == nil {
			c := rep
			c.Sources = append([]SourceResult{}, rep.Sources...)
			emit(c)
		}
	}
	publish(func() {})

	// The licence check needs to know which agreements exist. Either the build
	// data or the store page can tell it; whichever answers first wins.
	eulas := make(chan []string, 2)

	jobs := map[string]job{
		SrcLocal: func(_ context.Context, s *SourceResult) error { return e.local(game, s) },
		SrcAPI: func(c context.Context, s *SourceResult) error {
			d, m, err := steam.AppDetails(c, e.Net, appid, force)
			if err != nil {
				return err
			}
			stamp(s, m)
			s.URL = storeURL(appid)
			publish(func() {
				rep.Name, rep.Type, rep.Header, rep.Short = d.Name, d.Type, d.Header, d.Short
				rep.Developer, rep.Publisher = strings.Join(d.Developers, ", "), strings.Join(d.Publishers, ", ")
				rep.Info = infoRows(d)
				rep.Released, rep.Soon = d.Release.Date, d.Release.Soon
			})
			s.Evidence = notices(d.DRM, d.Account, s.URL)
			for _, k := range d.Categories {
				if k.ID == 8 {
					s.Evidence = append(s.Evidence, Evidence{Tech: IdentifyAC("VAC"), State: Present, Detail: "Store category: Valve Anti-Cheat enabled.", URL: s.URL})
				}
			}
			s.Summary = noticeSummary(d.DRM, d.Account)
			return nil
		},
		SrcPage: func(c context.Context, s *SourceResult) error {
			d, m, err := steam.StorePage(c, e.Net, appid, force)
			if err != nil {
				eulas <- nil
				return err
			}
			eulas <- d.EULAs
			stamp(s, m)
			s.URL = storeURL(appid)
			publish(func() {
				if rep.Name == "" {
					rep.Name = d.Name
				}
				if rep.Header == "" {
					rep.Header = d.Header
				}
				if rep.Released == "" {
					rep.Released = d.Release.Date
				}
			})
			s.Evidence = notices(d.DRM, d.Account, s.URL)
			s.Summary = noticeSummary(d.DRM, d.Account)
			for _, a := range d.AntiCheat {
				s.Evidence = append(s.Evidence, Evidence{Tech: IdentifyAC(a), State: Present, Detail: "Disclosed on the store page.", URL: s.URL})
			}
			if len(d.AntiCheat) > 0 {
				k := "Anti-cheat: "
				if d.Kernel {
					k = "Anti-cheat (kernel-level): "
				}
				s.Summary += " " + k + strings.Join(d.AntiCheat, ", ") + "."
			}
			return nil
		},
		SrcCurator: func(c context.Context, s *SourceResult) error { return e.curator(c, appid, force, s) },
		SrcWiki:    func(c context.Context, s *SourceResult) error { return e.wiki(c, appid, force, s) },
		SrcNews:    func(c context.Context, s *SourceResult) error { return e.news(c, appid, force, s) },
		SrcAC:      func(c context.Context, s *SourceResult) error { return e.antiCheat(c, appid, force, s) },
		SrcBuild: func(c context.Context, s *SourceResult) error {
			urls, updated, err := e.build(c, appid, force, s)
			eulas <- urls
			if updated != "" {
				publish(func() { rep.Updated = updated })
			}
			return err
		},
		SrcEULA: func(c context.Context, s *SourceResult) error { return e.eula(c, eulas, force, s) },
	}

	var wg sync.WaitGroup
	for i := range rep.Sources {
		id := rep.Sources[i].ID
		if jobs[id] == nil {
			continue // answered already
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			t0 := time.Now()
			res := SourceResult{ID: id, Name: rep.Sources[i].Name, Status: "ok", Evidence: []Evidence{}}
			c, cancel := context.WithTimeout(ctx, 14*time.Second)
			defer cancel()
			err := guard(func() error { return jobs[id](c, &res) })
			switch {
			case errors.Is(err, errSkipped):
				res.Status = "skipped"
			case errors.Is(err, context.DeadlineExceeded):
				res.Status, res.Summary = "error", "Timed out."
			case err != nil:
				res.Status, res.Summary = "error", sentence(err.Error())
				res.noPage = errors.Is(err, steam.ErrNoStorePage)
			}
			res.Millis = time.Since(t0).Milliseconds()
			publish(func() { rep.Sources[i] = res })
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	return rep
}

var errSkipped = errors.New("skipped")

// guard turns a panic in one source into an error for that source only.
func guard(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	return fn()
}

func sentence(s string) string {
	if s == "" {
		return s
	}
	if w, _, _ := strings.Cut(s, " "); !strings.Contains(w, ".") { // leave host names alone
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	return strings.TrimRight(s, ".") + "."
}

func stamp(s *SourceResult, m netx.Meta) {
	s.Cached, s.Stale = m.FromCache, m.Stale
	if !m.FetchedAt.IsZero() {
		s.Fetched = m.FetchedAt.UTC().Format(time.RFC3339)
	}
}

func storeURL(id int) string { return fmt.Sprintf("https://store.steampowered.com/app/%d/", id) }

func infoRows(d steam.Details) [][2]string {
	out := [][2]string{}
	add := func(k, v string) {
		if v != "" {
			out = append(out, [2]string{k, v})
		}
	}
	add("Publisher", strings.Join(d.Publishers, ", "))
	price := d.Price.Text
	if d.Free {
		price = "Free"
	} else if d.Price.Discount > 0 {
		price += fmt.Sprintf(" (%d%% off)", d.Price.Discount)
	}
	add("Price (US)", price)
	var g, p []string
	for _, x := range d.Genres {
		g = append(g, x.Name)
	}
	add("Genres", strings.Join(g, ", "))
	for _, x := range [][2]string{{"windows", "Windows"}, {"mac", "macOS"}, {"linux", "Linux"}} {
		if d.Platforms[x[0]] {
			p = append(p, x[1])
		}
	}
	add("Platforms", strings.Join(p, ", "))
	if d.Metacritic.Score > 0 {
		add("Metacritic", fmt.Sprint(d.Metacritic.Score))
	}
	return out
}

// ---- Steam store ----------------------------------------------------------

var reLinking = regexp.MustCompile(`(?i)\(\s*supports linking[^)]*\)`)
var reParen = regexp.MustCompile(`\(([^)]*)\)`)

// notices reads the publisher's DRM and account disclosures.
func notices(drm, account, u string) []Evidence {
	out := []Evidence{}
	drm, account = steam.Strip(drm), steam.Strip(account)
	if drm != "" {
		found := Identify(drm)
		for _, t := range found {
			out = append(out, Evidence{Tech: t, State: Present, Detail: "Store notice: “" + drm + "”", URL: u})
		}
		ac := 0
		for _, r := range acRules { // some publishers list anti-cheat here
			if r.re.MatchString(drm) {
				ac++
				out = append(out, Evidence{Tech: r.Tech, State: Present, Detail: "Store notice: “" + drm + "”", URL: u})
			}
		}
		if len(found)+ac == 0 {
			out = append(out, Evidence{Tech: Tech{"notice", clip(drm, 60), OtherDRM}, State: Present, Detail: "Store notice: “" + drm + "”", URL: u})
		}
	}
	if account != "" {
		text := strings.TrimSpace(reLinking.ReplaceAllString(account, ""))
		name := strings.TrimSpace(reParen.ReplaceAllString(text, ""))
		e := Evidence{State: Present, Detail: "Account notice: “" + text + "”", URL: u}
		// "(Online Multiplayer, ...)" limits the account to those features.
		if m := reParen.FindStringSubmatch(text); m != nil {
			e.State, e.Detail = Possible, "Account only needed for: "+m[1]+"."
		}
		found := Identify(name)
		if len(found) == 0 && name != "" {
			found = []Tech{{"acct:" + strings.ToLower(name), clip(name, 60), Account}}
		}
		for _, t := range found {
			e.Tech = t
			out = append(out, e)
		}
	}
	return out
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

func noticeSummary(drm, account string) string {
	drm, account = steam.Strip(drm), steam.Strip(account)
	var p []string
	if drm != "" {
		p = append(p, "DRM notice: "+strings.TrimRight(drm, ".")+".")
	}
	if account != "" {
		p = append(p, "Account notice: "+strings.TrimRight(account, ".")+".")
	}
	if len(p) == 0 {
		return "No DRM or account notice."
	}
	return strings.Join(p, " ")
}

// ---- Denuvo tracker --------------------------------------------------------

var reRoutine = regexp.MustCompile(`(?i)^(uses denuvo|no longer using denuvo)\W*(proof (on the store page|below|in the eula below)\W*)?$`)

func (e *Engine) curator(ctx context.Context, appid int, force bool, s *SourceResult) error {
	s.URL = fmt.Sprintf("https://store.steampowered.com/curator/%d-Denuvo-Games/", curatorID)
	m, err := e.Tracker.Refresh(ctx, force)
	if err != nil { // fall back to the last good list
		_, at, _ := e.Tracker.All()
		m = netx.Meta{FetchedAt: at, FromCache: true, Stale: true}
	}
	stamp(s, m)
	t, ok := e.Tracker.Get(appid)
	if !ok {
		s.Summary = "Not on the list of games that use or used Denuvo."
		return nil
	}
	s.Summary = t.Text
	if !reRoutine.MatchString(t.Text) {
		k := "active"
		if t.State == Removed {
			k = "removed"
		}
		s.Notices = append(s.Notices, Notice{Text: clip(t.Text, 260), Kind: k, Date: t.Date, URL: s.URL})
	}
	s.Evidence = append(s.Evidence, Evidence{Tech: techByID("denuvo"), State: t.State, Detail: t.Text, Date: t.Date, URL: s.URL})
	return nil
}

// ---- PCGamingWiki ------------------------------------------------------------

func (e *Engine) wiki(ctx context.Context, appid int, force bool, s *SourceResult) error {
	b, pageMeta, err := e.Net.Get(ctx, netx.Request{
		URL: fmt.Sprintf("https://www.pcgamingwiki.com/api/appid.php?appid=%d", appid), TTL: 20 * time.Minute, Force: force, UA: netx.AppUA})
	var se *netx.StatusError
	if errors.As(err, &se) && se.Code == 404 {
		s.Summary = "No page for this game."
		return nil
	}
	if err != nil {
		return err
	}
	m := reWikiPg.FindSubmatch(b)
	if m == nil {
		s.Summary = "No page for this game."
		return nil
	}
	var page string
	if json.Unmarshal([]byte(`"`+string(m[1])+`"`), &page) != nil || strings.HasPrefix(page, "Special:") {
		s.Summary = "No page for this game."
		return nil
	}
	s.URL = "https://www.pcgamingwiki.com/wiki/" + strings.ReplaceAll(url.PathEscape(page), "%2F", "/")
	html, text, edited, meta, err := e.revision(ctx, page, string(b), pageMeta, force)
	if err != nil {
		return err
	}
	stamp(s, meta)
	w := parseWiki(text, html, s.URL)
	s.Notices = w.notices
	s.Evidence = append(s.Evidence, w.ev...)
	switch {
	case w.free:
		s.drmFree = "PCGamingWiki reports that the Steam version runs from its .exe without Steam open."
		s.Summary = "Steam version listed as DRM-free after installation."
	case w.steam:
		s.steamDRM = "PCGamingWiki lists Steam's own DRM and nothing else. Steam has to be running, in online or offline mode."
		s.Summary = "Steam version listed with Steam DRM."
	case !w.hasSteam:
		s.Summary = "Page found, but it has no Steam entry."
	case text == "":
		s.Summary = "Only the notes could be read."
	default:
		s.Summary = "Steam entry does not state a DRM type."
	}
	if len(w.ev) > 0 {
		s.Summary = evidenceList(w.ev)
		if w.steam {
			s.Summary = strings.Replace(s.Summary, "Lists ", "Lists Steam DRM, ", 1)
		}
	}
	if edited != "" {
		s.Summary += " Page last edited " + niceDate(edited) + "."
	}
	return nil
}

// SaveLocations returns the save folders PCGamingWiki lists for the Windows and
// Steam versions, as portable templates.
func (e *Engine) SaveLocations(ctx context.Context, appid int) ([]string, error) {
	b, m, err := e.Net.Get(ctx, netx.Request{
		URL: fmt.Sprintf("https://www.pcgamingwiki.com/api/appid.php?appid=%d", appid), TTL: 20 * time.Minute, UA: netx.AppUA})
	if err != nil {
		return nil, err
	}
	x := reWikiPg.FindSubmatch(b)
	var page string
	if x == nil || json.Unmarshal([]byte(`"`+string(x[1])+`"`), &page) != nil {
		return nil, nil
	}
	_, text, _, _, err := e.revision(ctx, page, string(b), m, false)
	if err != nil {
		return nil, err
	}
	return saveTemplates(text), nil
}

func saveTemplates(text string) []string {
	by := map[string][]string{}
	walk(reComment.ReplaceAllString(text, ""), func(t template) {
		if t.name != "game data/saves" || len(t.pos) < 2 {
			return
		}
		k := strings.ToLower(t.pos[0])
		by[k] = append(by[k], t.pos[1:]...)
	})
	var out []string
	for _, p := range append(by["windows"], by["steam"]...) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// revision returns the rendered page and its source from one and the same
// revision. Either can come out of an old cache, here or at the wiki, and
// mixing two revisions brings back DRM that has since been taken off the page.
// The newer one always wins; an older counterpart is dropped, never merged.
func (e *Engine) revision(ctx context.Context, page, html string, pageMeta netx.Meta, force bool) (h, text, edited string, m netx.Meta, err error) {
	var raw struct {
		Query struct {
			Pages map[string]struct {
				Revisions []struct {
					ID    int64  `json:"revid"`
					Time  string `json:"timestamp"`
					Flat  string `json:"*"` // where older MediaWiki versions put the text
					Slots struct {
						Main struct {
							Text string `json:"*"`
						} `json:"main"`
					} `json:"slots"`
				} `json:"revisions"`
			} `json:"pages"`
		} `json:"query"`
	}
	const api = "https://www.pcgamingwiki.com/w/api.php?format=json&maxage=0&smaxage=0"
	m, err = e.Net.GetJSON(ctx, netx.Request{
		URL: api + "&action=query&prop=revisions&rvprop=ids%7Ctimestamp%7Ccontent&rvslots=main&redirects=1&titles=" + url.QueryEscape(page),
		TTL: 20 * time.Minute, Force: force, UA: netx.AppUA}, &raw)
	var rev int64
	if err == nil {
		for _, p := range raw.Query.Pages {
			if len(p.Revisions) > 0 {
				r := p.Revisions[0]
				rev, text = r.ID, r.Slots.Main.Text
				if text == "" {
					text = r.Flat
				}
				if len(r.Time) >= 10 {
					edited = r.Time[:10]
				}
			}
		}
	}
	var shown int64
	if x := reWikiRev.FindStringSubmatch(html); x != nil {
		_, _ = fmt.Sscan(x[1], &shown)
	}
	switch {
	case text == "": // only the visible page is available
		if len(pageNotices(html)) == 0 {
			if err == nil {
				err = errors.New("the wiki returned an empty page")
			}
			return "", "", "", m, err
		}
		return html, "", "", pageMeta, nil
	case shown == 0 || shown == rev:
		return html, text, edited, m, nil
	case rev > shown:
		return "", text, edited, m, nil
	}
	// The source is the outdated one: ask for exactly the revision on screen.
	var old struct {
		Parse struct {
			Text struct {
				S string `json:"*"`
			} `json:"wikitext"`
		} `json:"parse"`
	}
	if _, err := e.Net.GetJSON(ctx, netx.Request{URL: fmt.Sprintf("%s&action=parse&prop=wikitext&oldid=%d", api, shown),
		TTL: 30 * 24 * time.Hour, UA: netx.AppUA}, &old); err != nil {
		return html, "", "", pageMeta, nil
	}
	return html, old.Parse.Text.S, "", pageMeta, nil
}

func evidenceList(ev []Evidence) string {
	var p []string
	for _, x := range ev {
		switch x.State {
		case Removed:
			if x.Date != "" {
				p = append(p, x.Tech.Name+" (removed "+niceDate(x.Date)+")")
			} else {
				p = append(p, x.Tech.Name+" (removed)")
			}
		case Possible:
			p = append(p, x.Tech.Name+" (partly)")
		default:
			p = append(p, x.Tech.Name)
		}
	}
	return "Lists " + strings.Join(p, ", ") + "."
}

// ---- Licence agreements --------------------------------------------------------

// reDenied matches the lead-up to a product name in sentences such as "No
// external third-party DRM (such as Denuvo) is used".
var reDenied = regexp.MustCompile(`(?i)(\bno\b|\bwithout\b|\bfree (of|from)\b|\b(does|do|is|are|will) not (use|uses|using|utili[sz]e|contain|include|incorporate|employ|protected)\b)[^.;:]{0,70}$`)
var reMayBe = regexp.MustCompile(`(?i)\b(may|might|can|could)\b`)

func (e *Engine) eula(ctx context.Context, in <-chan []string, force bool, s *SourceResult) error {
	seen := map[string]bool{}
	var urls []string
	for i := 0; i < 2 && len(urls) == 0; i++ {
		select {
		case l := <-in:
			for _, u := range l {
				u = strings.Replace(u, ".com//eula", ".com/eula", 1)
				if !seen[u] && strings.HasPrefix(u, "https://store.steampowered.com/eula/") && len(urls) < 4 {
					seen[u] = true
					urls = append(urls, u)
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if len(urls) == 0 {
		s.Summary = "No separate licence agreement on Steam."
		return nil
	}
	s.URL = urls[0]
	var wg sync.WaitGroup
	texts, errs := make([]string, len(urls)), make([]error, len(urls))
	metas := make([]netx.Meta, len(urls))
	for i, u := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, m, err := e.Net.Get(ctx, netx.Request{URL: u, TTL: 3 * 24 * time.Hour, Force: force})
			texts[i], metas[i], errs[i] = steam.Strip(string(b)), m, err
		}()
	}
	wg.Wait()
	good := 0
	for i := range urls {
		if errs[i] != nil {
			continue
		}
		good++
		stamp(s, metas[i])
		for _, x := range eulaEvidence(texts[i], urls[i]) {
			dup := false
			for _, y := range s.Evidence {
				dup = dup || y.Tech.ID == x.Tech.ID && y.State == x.State
			}
			if !dup {
				s.Evidence = append(s.Evidence, x)
			}
		}
	}
	if good == 0 {
		return errs[0]
	}
	if len(s.Evidence) == 0 {
		s.Summary = "No DRM product named."
	} else {
		s.URL = s.Evidence[0].URL
		s.Summary = s.Evidence[0].Detail
	}
	return nil
}

// eulaEvidence only looks for product names that cannot mean anything else.
func eulaEvidence(text, u string) []Evidence {
	var out []Evidence
	for _, r := range drmRules {
		switch r.ID {
		case "denuvo", "vmprotect", "arxan", "securom": // not StarForce: Mega Man has a "Star Force" series
		default:
			continue
		}
		best := State("")
		for _, m := range r.re.FindAllStringIndex(text, -1) { // the first mention defines the term
			from, to := max(0, m[0]-140), min(len(text), m[1]+30)
			ctx := text[from:to]
			if reDenuvoAC.MatchString(text[m[0]:to]) {
				continue
			}
			if reDenied.MatchString(text[from:m[0]]) {
				break
			}
			best = Present
			if reMayBe.MatchString(ctx) {
				best = Possible
			}
			break
		}
		switch best {
		case Present:
			out = append(out, Evidence{Tech: r.Tech, State: Present, Detail: "The licence agreement names " + r.Name + ".", URL: u})
		case Possible:
			out = append(out, Evidence{Tech: r.Tech, State: Possible, Detail: "The licence agreement says " + r.Name + " “may” be used. This is often standard wording.", URL: u})
		}
	}
	return out
}

// ---- Announcements ----------------------------------------------------------

var (
	reSentence = regexp.MustCompile(`[.!?]\s+|[\r\n]+|\[/?(?:\*|list|h\d|p|b)\]`)
	reRemoval  = regexp.MustCompile(`(?i)\b(removed|removes|removal|removing|no longer (uses?|using|includes?|contains?)|dropped|disabled|uninstalled|taken out)\b`)
	reNegated  = regexp.MustCompile(`(?i)\b(not|never|won't|don't|didn't|isn't|will|would|should|plan(s|ning|ned)?|going to|if|why|ask(ed|ing)?|request(s|ed)?|petition|consider(ing)?)\b`)
)

// Names that are ordinary words in game news are left out.
var newsworthy = map[string]bool{"denuvo": true, "vmprotect": true, "arxan": true, "themida": true, "securom": true,
	"safedisc": true, "solidshield": true, "tages": true, "gfwl": true, "symbiote": true, "enigma": true, "aderow": true}

func announcesRemoval(body string) (out []Tech) {
	for _, s := range reSentence.Split(body, -1) {
		s = steam.Strip(s)
		if len(s) > 400 || reDenuvoAC.MatchString(s) {
			continue
		}
		if !reRemoval.MatchString(s) || reNegated.MatchString(s) {
			continue
		}
		for _, t := range Identify(s) {
			if newsworthy[t.ID] {
				out = append(out, t)
			}
		}
	}
	return out
}

func (e *Engine) news(ctx context.Context, appid int, force bool, s *SourceResult) error {
	s.URL = fmt.Sprintf("https://store.steampowered.com/news/app/%d", appid)
	var raw struct {
		News struct {
			Items []struct {
				Title    string `json:"title"`
				URL      string `json:"url"`
				Contents string `json:"contents"`
				Date     int64  `json:"date"`
				Feed     string `json:"feedname"`
			} `json:"newsitems"`
		} `json:"appnews"`
	}
	m, err := e.Net.GetJSON(ctx, netx.Request{
		URL: fmt.Sprintf("https://api.steampowered.com/ISteamNews/GetNewsForApp/v2/?appid=%d&count=100&maxlength=0&feeds=steam_community_announcements", appid),
		TTL: 2 * time.Hour, Force: force}, &raw)
	var se *netx.StatusError
	if errors.As(err, &se) && (se.Code == 403 || se.Code == 404) {
		s.Summary = "No announcements published." // the API's answer for apps without a hub
		return nil
	}
	if err != nil {
		return err
	}
	stamp(s, m)
	items := raw.News.Items
	sort.SliceStable(items, func(i, j int) bool { return items[i].Date > items[j].Date })
	for _, n := range items {
		if n.Feed != "steam_community_announcements" {
			continue
		}
		for _, t := range announcesRemoval(n.Title + "\n" + n.Contents) {
			dup := false
			for _, x := range s.Evidence {
				dup = dup || x.Tech.ID == t.ID // items are newest first
			}
			if dup {
				continue
			}
			d := time.Unix(n.Date, 0).UTC().Format("2006-01-02")
			s.Evidence = append(s.Evidence, Evidence{Tech: t, State: Removed, Detail: "Announced in “" + clip(n.Title, 70) + "”.", Date: d, URL: n.URL})
			s.Notices = append(s.Notices, Notice{Text: "The developer announced the removal of " + t.Name + " in “" + clip(n.Title, 90) + "”.", Kind: "removed", Date: d, URL: n.URL})
			if len(s.Evidence) == 1 {
				s.Summary = t.Name + " removal announced on " + niceDate(d) + "."
				if strings.HasPrefix(n.URL, "https://") {
					s.URL = n.URL
				}
			}
		}
	}
	if len(s.Evidence) > 0 {
		return nil
	}
	s.Summary = fmt.Sprintf("No DRM removal mentioned in the last %d posts.", len(items))
	if len(items) == 0 {
		s.Summary = "No announcements published."
	}
	return nil
}

// ---- Build data --------------------------------------------------------------

func (e *Engine) build(ctx context.Context, appid int, force bool, s *SourceResult) (eulas []string, updated string, err error) {
	var raw struct {
		Data map[string]struct {
			Common struct {
				EULAs    map[string]struct{ URL string } `json:"eulas"`
				Category map[string]string               `json:"category"`
				Deck     struct {
					Config map[string]string `json:"configuration"`
					At     string            `json:"test_timestamp"`
				} `json:"steam_deck_compatibility"`
			} `json:"common"`
			Config struct {
				Launch map[string]struct {
					Exe  string `json:"executable"`
					Args string `json:"arguments"`
				} `json:"launch"`
			} `json:"config"`
			Depots map[string]json.RawMessage `json:"depots"`
		} `json:"data"`
	}
	s.URL = fmt.Sprintf("https://steamdb.info/app/%d/config/", appid)
	m, err := e.Net.GetJSON(ctx, netx.Request{
		URL: fmt.Sprintf("https://api.steamcmd.net/v1/info/%d", appid), TTL: 30 * time.Minute, Force: force, UA: netx.AppUA}, &raw)
	if err != nil {
		return nil, "", err
	}
	stamp(s, m)
	a, ok := raw.Data[fmt.Sprint(appid)]
	if !ok {
		return nil, "", errors.New("no build data for this app")
	}
	for _, x := range a.Common.EULAs {
		eulas = append(eulas, x.URL)
	}
	sort.Strings(eulas)

	var br map[string]struct {
		Updated string `json:"timeupdated"`
	}
	if json.Unmarshal(a.Depots["branches"], &br) == nil {
		var n int64
		if _, e := fmt.Sscan(br["public"].Updated, &n); e == nil && n > 0 {
			updated = time.Unix(n, 0).UTC().Format("2006-01-02")
		}
	}

	add := func(t Tech, st State, d string) {
		for _, y := range s.Evidence {
			if y.Tech.ID == t.ID {
				return
			}
		}
		s.Evidence = append(s.Evidence, Evidence{Tech: t, State: st, Detail: d, URL: s.URL})
	}
	for _, l := range a.Config.Launch {
		for _, x := range launchEvidence(l.Exe, l.Args) {
			add(x, Present, "Steam's launch command: "+clip(l.Exe+" "+l.Args, 80))
		}
	}
	if a.Common.Category["category_8"] == "1" {
		add(IdentifyAC("VAC"), Present, "Flagged as Valve Anti-Cheat enabled.")
	}
	if a.Common.Deck.Config["requires_internet_for_singleplayer"] == "1" {
		// Possible, not Present: launchers that merely sign in first trip this too.
		add(techByID("online"), Possible, "Valve's Steam Deck test found that single-player needed an internet connection.")
	}
	sort.Slice(s.Evidence, func(i, j int) bool { return s.Evidence[i].Tech.ID < s.Evidence[j].Tech.ID })
	switch {
	case len(s.Evidence) > 0:
		s.Summary = strings.Replace(evidenceList(s.Evidence), "Lists", "Points to", 1)
	case a.Common.Deck.Config["requires_internet_for_setup"] == "1":
		s.Summary = "Valve's test found that the first start needs an internet connection."
	default:
		s.Summary = "Nothing in the launch settings points to DRM."
	}
	return eulas, updated, nil
}

// launchEvidence reads the command Steam runs. It changes the moment a new
// build goes live, so it is never out of date.
func launchEvidence(exe, args string) []Tech {
	e, a := strings.ToLower(strings.ReplaceAll(exe, "\\", "/")), strings.ToLower(args)
	base := e[strings.LastIndex(e, "/")+1:]
	var out []Tech
	add := func(id string) { out = append(out, techByID(id)) }
	if strings.HasPrefix(e, "steam2ea:") || strings.HasPrefix(e, "link2ea:") || strings.HasPrefix(e, "origin2:") {
		add("ea")
	}
	if strings.Contains(a, "uplay_steam_mode") || strings.Contains(a, "-upc_") || strings.HasPrefix(e, "uplay:") {
		add("ubisoft")
	}
	if strings.HasPrefix(base, "playgtav") || strings.HasPrefix(base, "playrdr") {
		add("rockstar")
	}
	if base == "start_protected_game.exe" || strings.Contains(base, "easyanticheat") || strings.HasSuffix(base, "_eac.exe") {
		add("eac")
	}
	if strings.HasPrefix(base, "eaanticheat") {
		add("ea-ac")
	}
	if strings.HasSuffix(base, "_be.exe") {
		add("battleye")
	}
	return out
}

// ---- Anti-cheat list -----------------------------------------------------------

func (e *Engine) antiCheat(ctx context.Context, appid int, force bool, s *SourceResult) error {
	s.URL = "https://areweanticheatyet.com/"
	b, m, err := e.Net.Get(ctx, netx.Request{
		URL: "https://raw.githubusercontent.com/AreWeAntiCheatYet/AreWeAntiCheatYet/master/games.json", TTL: 24 * time.Hour, Force: force, UA: netx.AppUA})
	if err != nil {
		return err
	}
	stamp(s, m)
	e.acMu.Lock()
	if e.ac == nil || !e.acAt.Equal(m.FetchedAt) {
		var gs []struct {
			AC    []string        `json:"anticheats"`
			Store json.RawMessage `json:"storeIds"`
		}
		if err := json.Unmarshal(b, &gs); err != nil {
			e.acMu.Unlock()
			return errors.New("the list could not be read")
		}
		idx := map[string][]string{}
		for _, g := range gs {
			var ids struct {
				Steam string `json:"steam"`
			}
			if json.Unmarshal(g.Store, &ids) == nil && ids.Steam != "" {
				idx[ids.Steam] = g.AC
			}
		}
		e.ac, e.acAt = idx, m.FetchedAt
	}
	names := e.ac[fmt.Sprint(appid)]
	e.acMu.Unlock()
	if len(names) == 0 {
		s.Summary = "Not listed."
		return nil
	}
	for _, n := range names {
		s.Evidence = append(s.Evidence, Evidence{Tech: IdentifyAC(n), State: Present, Detail: "Listed on Are We Anti-Cheat Yet.", URL: s.URL})
	}
	s.Summary = "Lists " + strings.Join(names, ", ") + "."
	return nil
}

// ---- Installed files ---------------------------------------------------------

func (e *Engine) local(g *local.Game, s *SourceResult) error {
	if g == nil {
		s.Summary = "Not installed on this PC."
		return errSkipped
	}
	res, err := local.Scan(g.Dir)
	if err != nil {
		return err
	}
	FromScan(res, s)
	return nil
}

// FromScan translates a file scan into evidence.
func FromScan(res local.Result, s *SourceResult) {
	for _, m := range res.Marks {
		t := techByID(m.ID)
		if m.ID == "steamstub" {
			s.steamDRM = "The installed .exe is wrapped with Steam's own DRM, so Steam has to be running, in online or offline mode."
			continue
		}
		st := Present
		if m.Weak {
			st = Possible
		}
		s.Evidence = append(s.Evidence, Evidence{Tech: t, State: st, Detail: m.Detail})
	}
	s.Summary = res.Summary
	clean := true
	for _, x := range s.Evidence {
		if x.Tech.Cat != AntiCheat {
			clean = false
		}
	}
	if s.steamDRM == "" && clean && res.Exe != "" && !res.SteamAPI {
		s.drmFree = "The installed files contain no DRM wrapper and do not use the Steam API."
	}
}
