package drm

import (
	"regexp"
	"strings"

	"steamlookup/internal/steam"
)

// PCGamingWiki is read as wikitext instead of through its Cargo tables: table
// and column names there are renamed from time to time (Infobox_game became
// Game in 2026) and a query on an old name fails silently.

var (
	reComment = regexp.MustCompile(`(?s)<!--.*?-->|<ref[^>]*/>|<ref.*?</ref>|<nowiki>.*?</nowiki>`)
	reLink    = regexp.MustCompile(`\[\[(?:[^\]|]*\|)?([^\]]*)\]\]`)
	reHeading = regexp.MustCompile(`(?m)^={2,4}[^=]`)
	reWikiRev = regexp.MustCompile(`"wgRevisionId":(\d+)`)
	reWikiPg  = regexp.MustCompile(`"wgPageName":"((?:[^"\\]|\\.)*)"`)
)

type template struct {
	name  string
	pos   []string          // positional parameters, 0-based
	named map[string]string // named parameters, lower case keys
	raw   string
}

// templates returns all top-level {{...}} blocks in s.
func templates(s string) []template {
	var out []template
	for i := 0; i+1 < len(s); {
		if s[i:i+2] != "{{" {
			i++
			continue
		}
		depth, j := 0, i
		for j+1 < len(s) {
			switch s[j : j+2] {
			case "{{":
				depth++
				j += 2
			case "}}":
				depth--
				j += 2
			default:
				j++
			}
			if depth == 0 {
				break
			}
		}
		if depth != 0 {
			i += 2 // unbalanced; skip the opener and carry on
			continue
		}
		out = append(out, parseTemplate(s[i:j]))
		i = j
	}
	return out
}

func parseTemplate(raw string) template {
	in := raw[2 : len(raw)-2]
	var parts []string
	depth, last := 0, 0
	for i := 0; i < len(in); i++ {
		if i+1 < len(in) {
			switch in[i : i+2] {
			case "{{", "[[":
				depth++
				i++
				continue
			case "}}", "]]":
				depth--
				i++
				continue
			}
		}
		if in[i] == '|' && depth == 0 {
			parts = append(parts, in[last:i])
			last = i + 1
		}
	}
	parts = append(parts, in[last:])
	t := template{name: norm(parts[0]), named: map[string]string{}, raw: raw}
	for _, p := range parts[1:] {
		k, v, ok := strings.Cut(p, "=")
		key := norm(k)
		if ok && key != "" && !strings.ContainsAny(k, "{[<") {
			t.named[key] = strings.TrimSpace(v)
		} else {
			t.pos = append(t.pos, strings.TrimSpace(p))
		}
	}
	return t
}

func norm(s string) string {
	return strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s, "_", " ")))
}

func (t template) arg(n int) string {
	if v, ok := t.named[string(rune('0'+n))]; ok {
		return v
	}
	if n-1 < len(t.pos) {
		return t.pos[n-1]
	}
	return ""
}

// walk visits t's templates at every depth.
func walk(s string, fn func(template)) {
	for _, t := range templates(s) {
		fn(t)
		if len(t.raw) > 4 {
			walk(t.raw[2:len(t.raw)-2], fn)
		}
	}
}

type wikiFacts struct {
	ev       []Evidence
	notices  []Notice
	free     bool
	steam    bool
	hasSteam bool
	generic  bool // true: parse for a game that has no Steam release
}

// read takes one line of notes and files what it says.
func (w *wikiFacts) read(line, url string) {
	for _, s := range sentences(line) {
		ev, n := readNotice(s, url, w.generic)
		for _, e := range ev {
			w.add(e)
		}
		if n == nil || len(w.notices) >= 8 {
			continue
		}
		dup := false
		for _, o := range w.notices {
			dup = dup || o.Text == n.Text
		}
		if !dup {
			w.notices = append(w.notices, *n)
		}
	}
}

func (w *wikiFacts) add(e Evidence) {
	for i, o := range w.ev {
		if o.Tech.ID == e.Tech.ID && o.State == e.State {
			if e.Date > o.Date { // keep the most recent dated statement
				w.ev[i] = e
			}
			return
		}
	}
	w.ev = append(w.ev, e)
}

func (w *wikiFacts) has(id string, s State) bool {
	for _, e := range w.ev {
		if e.Tech.ID == id && e.State == s {
			return true
		}
	}
	return false
}

var (
	reQuotes  = regexp.MustCompile(`'{2,}`)
	reExtLink = regexp.MustCompile(`\[https?://\S+\s+([^\]]*)\]`)
	reTicks   = regexp.MustCompile(`(?i)<br\s*/?>`)
)

// expand turns wikitext into the sentence a reader would see.
func expand(s string) string {
	for _, t := range templates(s) {
		var r string
		switch t.name {
		case "drm", "removed drm":
			mark := tplActive
			if t.name == "removed drm" {
				mark = tplRemoved
			}
			var names []string
			date := ""
			for n := 1; n <= 6; n++ {
				a := strings.TrimSpace(t.arg(n))
				if d := findDate(a); d != "" {
					date = d
				} else if a != "" && (n%2 == 1 || t.name == "removed drm" && len(Identify(a)) > 0) {
					names = append(names, a+mark)
				}
			}
			r = strings.Join(names, " and ") + " DRM"
			if date != "" {
				r += " (" + date + ")"
			}
		}
		s = strings.Replace(s, t.raw, r, 1)
	}
	s = reLink.ReplaceAllString(s, "$1")
	s = reExtLink.ReplaceAllString(s, "$1")
	return steam.Strip(reQuotes.ReplaceAllString(s, ""))
}

// parseWiki reads a PCGamingWiki page for a Steam release: it only looks at
// the Steam availability row and treats DRM notes about other stores as
// informational.
func parseWiki(text, page, url string) wikiFacts {
	return parseWikiInternal(text, page, url, false)
}

// parseWikiGeneric reads a page for a game that is not on Steam. Every
// availability row counts, DRM notes about any store are evidence, and the
// "Steam DRM" detection is skipped because there is no Steam release.
func parseWikiGeneric(text, page, url string) wikiFacts {
	return parseWikiInternal(text, page, url, true)
}

func parseWikiInternal(text, page, url string, generic bool) wikiFacts {
	w := wikiFacts{generic: generic}
	text = reComment.ReplaceAllString(text, "")
	limit := false

	if i := strings.Index(strings.ToLower(text), "{{availability"); i >= 0 {
		sec := text[i:]
		if top := templates(sec); len(top) > 0 {
			table := top[0].raw
			below := sec[strings.Index(sec, table)+len(table):]
			if h := reHeading.FindStringIndex(below); h != nil {
				below = below[:h[0]]
			}
			walk(table, func(t template) {
				if t.name != "availability/row" {
					return
				}
				isSteam := strings.EqualFold(t.arg(1), "steam")
				if !generic && !isSteam {
					return // other rows describe the Epic, retail, etc. releases
				}
				if isSteam {
					w.hasSteam = true
				}
				for _, d := range strings.FieldsFunc(strings.ToLower(t.arg(3)), func(r rune) bool { return r == ',' || r == '/' || r == ';' }) {
					switch d = strings.TrimSpace(d); {
					case strings.HasPrefix(d, "drm-free"), strings.HasPrefix(d, "drm free"):
						w.free = true
					case d == "steam":
						if !generic {
							w.steam = true
						}
					case strings.Contains(d, "limit"):
						limit = true
					case d == "always online" || d == "always-online":
						w.add(Evidence{Tech: techByID("online"), State: Present, Detail: "PCGamingWiki marks the game as always online.", URL: url})
					}
				}
				notes := t.arg(4)
				for _, l := range strings.Split(reTicks.ReplaceAllString(notes, "\n"), "\n") {
					x := expand(l)
					if isSteam && strings.Contains(strings.ToLower(x), "steam stub") {
						w.steam = true
					}
					w.read(x, url)
				}
				walk(notes, w.offline(url))
			})
			for _, l := range strings.Split(reTicks.ReplaceAllString(below, "\n"), "\n") {
				x := expand(l)
				w.read(x, url)
				if generic || !reOtherVer.MatchString(plain(x)) || reAllVers.MatchString(plain(x)) {
					walk(l, w.offline(url))
				}
			}
		}
	}
	// The rendered page says the same in finished sentences. It covers any
	// template this parser does not know.
	for _, l := range pageNotices(page) {
		w.read(l, url)
	}
	// Editors often add "X was removed" and forget the older "requires X" line.
	// The removal is the more specific and the later statement, so it wins.
	kept := w.ev[:0:0]
	for _, x := range w.ev {
		if x.State != Removed && !x.again && x.Tech.Cat != AntiCheat && w.has(x.Tech.ID, Removed) {
			continue
		}
		kept = append(kept, x)
	}
	w.ev = kept
	if limit {
		e := Evidence{Tech: techByID("activationlimit"), State: Present, Detail: "PCGamingWiki shows an activation limit for the Steam version.", URL: url}
		for _, x := range w.ev {
			if x.State == Removed && x.Tech.Cat == AntiTamper && !w.has(x.Tech.ID, Present) {
				e.State = Possible
				e.Detail = "PCGamingWiki still shows an activation limit. It is probably left over from " + x.Tech.Name + ", which has been removed."
			}
		}
		w.add(e)
	}
	if w.free {
		w.steam = false
	}

	walk(text, func(t template) {
		if t.name != "middleware" {
			return
		}
		names := reLink.ReplaceAllString(t.named["anticheat"], "$1")
		for _, n := range strings.FieldsFunc(names, func(r rune) bool { return r == ',' || r == ';' || r == '/' }) {
			if n = strings.TrimSpace(n); n != "" && len(n) < 48 && !strings.ContainsAny(n, "{}<>") {
				w.add(Evidence{Tech: IdentifyAC(n), State: Present, Detail: "Listed under middleware.", URL: url})
			}
		}
	})
	return w
}

func (w *wikiFacts) offline(url string) func(template) {
	return func(t template) {
		if t.name != "drm" {
			return
		}
		switch strings.ToLower(t.named["offline"]) {
		case "no", "false":
			w.add(Evidence{Tech: techByID("online"), State: Present, Detail: "Listed as needing a constant connection.", URL: url})
		case "postlaunch":
			w.add(Evidence{Tech: techByID("online"), State: Possible, Detail: "Listed as needing a connection each time it starts.", URL: url})
		}
	}
}