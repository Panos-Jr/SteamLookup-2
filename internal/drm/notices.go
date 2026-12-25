package drm

import (
	"regexp"
	"strings"
	"time"

	"steamlookup/internal/steam"
)

// Notice is a statement worth showing word for word.
type Notice struct {
	Text string `json:"text"`
	Kind string `json:"kind"` // removed | active | info
	Date string `json:"date,omitempty"`
	URL  string `json:"url,omitempty"`
}

// Marks left in expanded wikitext, so that "{{DRM|X}}" stays distinguishable
// from the plain word X.
const (
	tplActive  = "\x01"
	tplRemoved = "\x02"
)

var (
	reFuture     = regexp.MustCompile(`(?i)\b(will|to|should|would|may|might) be\b|\b(not|never|n't|yet to)\b[^.]{0,30}\b(remov|dropp|disabl)`)
	reDenies     = regexp.MustCompile(`(?i)\bwithout\b|\b(does|do|did|is|are|was) ?(not|n't) (require|use|need|have|include|contain)`)
	reActiveVerb = regexp.MustCompile(`(?i)\b(requires?|required|uses?|using|has|have|includes?|contains?|added|adds|protected|introduced|implements?)\b`)
	reReplaced   = regexp.MustCompile(`(?i)\b(?:was |were |been )?replaced (?:with|by)\b`)
	reAllVers    = regexp.MustCompile(`(?i)\ball (\w+ )?(versions|releases|editions|copies)\b|\bevery version\b|\bthe game\b`)
	reOtherVer   = regexp.MustCompile(`(?i)\b(microsoft store|xbox app|epic( games)?( store)?|egs|gog(\.com)?|retail|disc|dvd|ubisoft (store|connect)|uplay|ea app|origin|battle\.net|mac app store|humble( store)?|amazon|discord|macos|os x|linux|demo)\b[^.]{0,40}\b(versions?|releases?|copies|editions?|builds?)\b`)
	reNamedDRM   = regexp.MustCompile(`\b([A-Z][\w.'-]*(?: [A-Z0-9][\w.'-]*){0,3})[\x01\x02]? DRM\b`)
	reRelevant   = regexp.MustCompile(`(?i)\bDRM\b|\bactivat(ion|e)|\balways[- ]online\b|\b(delisted|no longer (sold|available)|shut ?down)\b|\boffline\b|\b(internet|online) connection\b|\baccount (is )?required\b|\brequires? an? [\w. ]{0,30}account\b|\banti-?\s?cheat\b|\bdenuvo\b`)
	reCite       = regexp.MustCompile(`\s*\[\s*(\d+|note \d+|[a-z]|citation needed)\s*\]`)
	reLongDate   = regexp.MustCompile(`\b(January|February|March|April|May|June|July|August|September|October|November|December) (\d{1,2}),? (\d{4})\b`)
	reDayFirst   = regexp.MustCompile(`\b(\d{1,2}) (January|February|March|April|May|June|July|August|September|October|November|December),? (\d{4})\b`)
	reISODate    = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	reTplName    = regexp.MustCompile(`([^\x01\x02,]+?)[\x01\x02]`)
	reAddedBack  = regexp.MustCompile(`(?i)\b(re-?added|re-?introduced|added back|added again|returned)\b`)
	reSplit      = regexp.MustCompile(`([.!?])\s+([A-Z{])`)
)

func findDate(s string) string {
	if m := reLongDate.FindStringSubmatch(s); m != nil {
		s = m[1] + " " + m[2] + " " + m[3]
	} else if m := reDayFirst.FindStringSubmatch(s); m != nil {
		s = m[2] + " " + m[1] + " " + m[3]
	} else {
		return reISODate.FindString(s)
	}
	if t, err := time.Parse("January 2 2006", s); err == nil {
		return t.Format("2006-01-02")
	}
	return ""
}

func sentences(line string) []string {
	return strings.Split(reSplit.ReplaceAllString(line, "$1\n$2"), "\n")
}

func plain(s string) string {
	return strings.NewReplacer(tplActive, "", tplRemoved, "").Replace(s)
}

// readNotice interprets one sentence. Evidence is only produced for statements
// about the Steam version or about the game as a whole. generic is true when
// the page is for a game that has no Steam release, in which case notes about
// any store count.
func readNotice(s, url string, generic bool) (ev []Evidence, n *Notice) {
	text := reCite.ReplaceAllString(strings.TrimSpace(s), "")
	shown := plain(text)
	marked := strings.ContainsAny(text, tplActive+tplRemoved)
	if shown == "" || !marked && !reRelevant.MatchString(shown) && len(Identify(shown)) == 0 {
		return nil, nil
	}
	date := findDate(shown)
	n = &Notice{Text: clip(shown, 260), Kind: "info", Date: date, URL: url}
	elsewhere := !generic && reOtherVer.MatchString(shown) && !regexp.MustCompile(`(?i)\bsteam\b`).MatchString(shown) && !reAllVers.MatchString(shown)

	parts := []string{text}
	if m := reReplaced.FindStringIndex(text); m != nil {
		parts = []string{text[:m[0]] + " was removed", text[m[1]:] + " (added)"}
	}
	for _, p := range parts {
		pp := plain(p)
		gone := strings.Contains(p, tplRemoved) || reRemoval.MatchString(pp) && !reFuture.MatchString(pp)
		active := !gone && !reDenies.MatchString(pp) && (strings.Contains(p, tplActive) || reActiveVerb.MatchString(pp))
		if !gone && !active {
			continue
		}
		found := Identify(pp)
		if len(found) == 0 && !reDenuvoAC.MatchString(pp) {
			// A product this program has no rule for yet, such as "Foo DRM".
			for _, m := range reNamedDRM.FindAllStringSubmatch(p, -1) {
				name := strings.TrimSpace(m[1])
				switch strings.ToLower(name) {
				case "steam", "the", "this", "all", "no", "game", "windows", "a", "its", "custom", "other", "additional":
					continue
				}
				found = append(found, Tech{"drm:" + strings.ToLower(name), name, OtherDRM})
			}
		}
		// A template can name several products; keep the ones without a rule too.
		for _, m := range reTplName.FindAllStringSubmatch(p, -1) {
			name := m[1]
			if i := strings.LastIndex(name, " and "); i >= 0 {
				name = name[i+5:]
			}
			name = strings.TrimSpace(name)
			if marked && strings.Contains(name, "Anti-") && len(name) < 40 && len(Identify(name)) == 0 && !reDenuvoAC.MatchString(name) {
				if i := strings.LastIndex(name, " require "); i >= 0 {
					name = name[i+9:]
				}
				found = append(found, Tech{"drm:" + strings.ToLower(name), name, OtherDRM})
			}
		}
		if len(found) == 0 {
			continue
		}
		st, kind := Present, "active"
		if gone {
			st, kind = Removed, "removed"
		}
		if n.Kind != "active" { // for "X replaced by Y" the active part is what matters now
			n.Kind = kind
		}
		if elsewhere {
			n.Kind = "info"
			continue
		}
		for _, t := range found {
			e := Evidence{Tech: t, State: st, Detail: "PCGamingWiki: “" + n.Text + "”", URL: url}
			if gone {
				e.Date = date
			} else {
				e.Detail = "PCGamingWiki lists it as in use."
				e.again = reAddedBack.MatchString(pp)
			}
			ev = append(ev, e)
		}
	}
	return ev, n
}

var (
	reSecStart  = regexp.MustCompile(`(?i)\bid="Availability"`)
	reSecEnd    = regexp.MustCompile(`(?i)<h[1-4][\s>]`)
	reNoText    = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)>|<!--.*?-->`)
	reTableTag  = regexp.MustCompile(`(?i)<(/?)table\b[^>]*>`)
	reLineBreak = regexp.MustCompile(`(?i)</(p|div|li|dd|dt|ul|dl)>|<br\s*/?>`)
)

// pageNotices returns the notes printed below the availability table, exactly
// as a visitor of the wiki page sees them.
func pageNotices(h string) []string {
	at := reSecStart.FindStringIndex(h)
	if at == nil {
		return nil
	}
	h = h[at[1]:]
	if i := strings.Index(h, "</h"); i >= 0 && i < 2000 { // finish the heading itself
		h = h[i:]
		if j := strings.IndexByte(h, '>'); j >= 0 {
			h = h[j+1:]
		}
	}
	if e := reSecEnd.FindStringIndex(h); e != nil {
		h = h[:e[0]]
	}
	h = reNoText.ReplaceAllString(h, " ")
	// Drop tables, including nested ones.
	var b strings.Builder
	depth, last := 0, 0
	for _, m := range reTableTag.FindAllStringSubmatchIndex(h, -1) {
		if depth == 0 {
			b.WriteString(h[last:m[0]] + "\n")
		}
		if m[2] == m[3] {
			depth++
		} else if depth > 0 {
			depth--
		}
		last = m[1]
	}
	if depth == 0 {
		b.WriteString(h[last:])
	}
	var out []string
	for _, l := range strings.Split(reLineBreak.ReplaceAllString(b.String(), "\n"), "\n") {
		if l = steam.Strip(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}