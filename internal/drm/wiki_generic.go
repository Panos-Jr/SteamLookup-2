package drm

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"steamlookup/internal/netx"
)

// LookupWiki answers a DRM question for a game that is not on Steam, using
// PCGamingWiki as the only source. appid is 0 in the report and WikiPage is
// set so the interface knows this is a wiki-only lookup.
func (e *Engine) LookupWiki(ctx context.Context, page string, emit func(Report)) Report {
	start := time.Now()
	rep := Report{
		WikiPage: page,
		Name:     page,
		Info:     [][2]string{},
		Playtime: -1,
		Sources:  []SourceResult{{ID: SrcWiki, Name: "PCGamingWiki", Status: "pending", Evidence: []Evidence{}}},
	}
	publish := func() {
		rep.Seq++
		rep.Millis = time.Since(start).Milliseconds()
		rep.Verdict = resolveWikiOnly(rep)
		if emit != nil && ctx.Err() == nil {
			c := rep
			c.Sources = append([]SourceResult{}, rep.Sources...)
			emit(c)
		}
	}
	publish()

	cctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	s := SourceResult{ID: SrcWiki, Name: "PCGamingWiki", Status: "ok", Evidence: []Evidence{}}
	err := guard(func() error { return e.wikiPage(cctx, page, false, &s) })
	if err != nil {
		var se *netx.StatusError
		switch {
		case errors.As(err, &se) && se.Code == 404:
			s.Summary = "No page for this game."
		case errors.Is(err, context.DeadlineExceeded):
			s.Status, s.Summary = "error", "Timed out."
		default:
			s.Status, s.Summary = "error", sentence(err.Error())
		}
	}
	rep.Sources = []SourceResult{s}
	publish()
	return rep
}

// resolveWikiOnly builds the verdict when PCGamingWiki is the only source.
// Resolve handles the DRM-present case well on its own; the cases it reports
// as "incomplete" because no Steam source answered are overridden here so a
// wiki-only page is not reported as "not enough data" when the wiki was read
// fine.
func resolveWikiOnly(rep Report) Verdict {
	v := Resolve(rep.Sources)
	if len(rep.Sources) == 0 {
		return v
	}
	s := rep.Sources[0]
	if s.Status == "pending" {
		return v
	}
	if s.Status == "error" {
		if v.Kind == "incomplete" {
			v.Title, v.Explain = "Could not check", "PCGamingWiki could not be reached."
		}
		return v
	}
	if v.Kind != "incomplete" {
		return v
	}
	// The wiki was reached but Resolve found nothing to say because the
	// Steam store sources are absent. Say something useful.
	switch {
	case s.drmFree != "":
		v.Kind, v.Title, v.Explain, v.Confidence = "drmfree", "DRM-free", s.drmFree, "medium"
	case len(s.Evidence) == 0:
		v.Kind, v.Title = "none", "No DRM reported"
		v.Explain = "PCGamingWiki does not list any DRM for this game. That does not prove it is DRM-free."
		v.Confidence = "low"
	default:
		// Evidence exists but Resolve filtered it all out (for example a
		// "removed" only). Fall back to a plain reading.
		v.Kind, v.Title = "none", "No third-party DRM reported"
		v.Explain = "PCGamingWiki lists no active DRM. Check the page for details."
		v.Confidence = "medium"
	}
	v.Final = true
	return v
}

// wikiPage fetches the wikitext and rendered page for a PCGamingWiki title and
// fills the source result with the DRM it finds. It differs from wiki() in
// that there is no appid lookup: the title is used directly, and the page is
// parsed in generic mode so DRM notes about any store count.
func (e *Engine) wikiPage(ctx context.Context, page string, force bool, s *SourceResult) error {
	s.URL = "https://www.pcgamingwiki.com/wiki/" + url.PathEscape(strings.ReplaceAll(page, " ", "_"))

	var raw struct {
		Query struct {
			Pages map[string]struct {
				Missing   bool `json:"missing"`
				Revisions []struct {
					Time  string `json:"timestamp"`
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
	m, err := e.Net.GetJSON(ctx, netx.Request{
		URL: api + "&action=query&prop=revisions&rvprop=ids%7Ctimestamp%7Ccontent&rvslots=main&redirects=1&titles=" + url.QueryEscape(page),
		TTL: 20 * time.Minute, Force: force, UA: netx.AppUA}, &raw)
	if err != nil {
		return err
	}
	stamp(s, m)
	var text, edited string
	for _, p := range raw.Query.Pages {
		if p.Missing {
			s.Summary = "No page for this game."
			return nil
		}
		if len(p.Revisions) > 0 {
			text = p.Revisions[0].Slots.Main.Text
			if len(p.Revisions[0].Time) >= 10 {
				edited = p.Revisions[0].Time[:10]
			}
		}
	}
	if text == "" {
		s.Summary = "The page has no readable text."
		return nil
	}

	// Fetch the rendered page so pageNotices can pick up anything the wikitext
	// parser does not recognise.
	var htmlStr string
	if b, _, err := e.Net.Get(ctx, netx.Request{URL: s.URL, TTL: 20 * time.Minute, Force: force, UA: netx.AppUA}); err == nil {
		htmlStr = string(b)
	}

	w := parseWikiGeneric(text, htmlStr, s.URL)
	s.Notices = w.notices
	s.Evidence = append(s.Evidence, w.ev...)

	switch {
	case w.free:
		s.drmFree = "PCGamingWiki lists this game as DRM-free."
		s.Summary = "Listed as DRM-free."
	case len(w.ev) > 0:
		s.Summary = evidenceList(w.ev)
	default:
		s.Summary = "No DRM information."
	}
	if edited != "" {
		s.Summary += " Page last edited " + niceDate(edited) + "."
	}
	return nil
}