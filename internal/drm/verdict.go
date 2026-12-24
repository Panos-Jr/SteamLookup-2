package drm

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// State is what one source says about one technology.
type State string

const (
	Present  State = "present"
	Removed  State = "removed"
	Possible State = "possible" // boilerplate or heuristics; never decides alone
)

// Source identifiers.
const (
	SrcAPI     = "api"
	SrcPage    = "page"
	SrcEULA    = "eula"
	SrcBuild   = "build"
	SrcCurator = "curator"
	SrcWiki    = "wiki"
	SrcNews    = "news"
	SrcAC      = "anticheat"
	SrcLocal   = "local"
	SrcManual  = "manual"
)

// Evidence is one claim by one source.
type Evidence struct {
	Tech   Tech   `json:"tech"`
	State  State  `json:"state"`
	Detail string `json:"detail"`
	Date   string `json:"date,omitempty"` // YYYY-MM-DD, when the source dated the claim
	URL    string `json:"url,omitempty"`

	again bool // the source says it was added back after a removal
}

// SourceResult is one line of the evidence ledger.
type SourceResult struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Status   string     `json:"status"` // pending | ok | error | skipped
	Summary  string     `json:"summary"`
	Evidence []Evidence `json:"evidence"`
	Notices  []Notice   `json:"notices"`
	URL      string     `json:"url,omitempty"`
	Millis   int64      `json:"ms"`
	Fetched  string     `json:"fetched,omitempty"`
	Cached   bool       `json:"cached"`
	Stale    bool       `json:"stale"`

	noPage   bool   // Steam answered, but has no public listing
	drmFree  string // non-empty: source positively says the Steam build runs without Steam
	steamDRM string // non-empty: source positively says Steam is required
}

// Finding is a resolved technology.
type Finding struct {
	Tech       Tech     `json:"tech"`
	State      State    `json:"state"`
	Confidence string   `json:"confidence"` // high | medium | low
	Why        string   `json:"why"`
	Sources    []string `json:"sources"`
	Conflict   bool     `json:"conflict"`
}

// Verdict is the answer shown to the user.
type Verdict struct {
	Kind       string    `json:"kind"` // a Category, or drmfree | none | incomplete
	Title      string    `json:"title"`
	Explain    string    `json:"explain"`
	Confidence string    `json:"confidence"`
	Active     []Finding `json:"active"`
	Removed    []Finding `json:"removed"`
	Possible   []Finding `json:"possible"`
	AntiCheat  []Finding `json:"anticheat"`
	Kernel     bool      `json:"kernel"`
	Notes      []string  `json:"notes"`
	Final      bool      `json:"final"`
}

type claim struct {
	src string
	Evidence
}

// Resolve weighs all evidence. It is a pure function so every rule is testable.
//
// Principles:
//   - An explicit removal by a maintained source beats a standing store notice,
//     because publishers routinely leave the notice up for months.
//   - Absence of evidence is reported as "nothing reported", never as DRM-free.
//   - A source that failed lowers certainty; it never counts as a clean result.
func Resolve(rs []SourceResult) Verdict {
	v := Verdict{Active: []Finding{}, Removed: []Finding{}, Possible: []Finding{}, AntiCheat: []Finding{}, Notes: []string{}, Final: true}
	by := map[string][]claim{}
	ok := map[string]bool{}
	var failed []string
	noPage, wikiDown := false, false
	var free, steamReq string
	var freeSrc, steamSrc string
	for _, s := range rs {
		switch s.Status {
		case "pending":
			v.Final = false
		case "error":
			noPage = noPage || s.noPage
			wikiDown = wikiDown || s.ID == SrcWiki
			failed = append(failed, s.Name)
		case "ok":
			ok[s.ID] = true
			for _, e := range s.Evidence {
				by[e.Tech.ID] = append(by[e.Tech.ID], claim{s.ID, e})
			}
			// The installed files outrank the wiki on this question.
			if s.drmFree != "" && (free == "" || s.ID == SrcLocal) {
				free, freeSrc = s.drmFree, s.ID
			}
			if s.steamDRM != "" && (steamReq == "" || s.ID == SrcLocal) {
				steamReq, steamSrc = s.steamDRM, s.ID
			}
		}
	}

	for _, cs := range by {
		f := resolveOne(cs)
		switch {
		case f.Tech.Cat == AntiCheat && f.State != Removed:
			v.AntiCheat = append(v.AntiCheat, f)
		case f.State == Removed:
			v.Removed = append(v.Removed, f)
		case f.State == Possible:
			v.Possible = append(v.Possible, f)
		default:
			v.Active = append(v.Active, f)
		}
	}
	// The wiki usually has a removal first, so without it a recent one can be missed.
	for i := range v.Active {
		if f := &v.Active[i]; wikiDown && f.Tech.ID == "denuvo" && f.Confidence == "high" {
			f.Confidence = "medium"
			f.Why += " A very recent removal could be missed while PCGamingWiki is unreachable."
		}
	}
	v.Active, v.Possible = leftoverLimit(v)
	for _, l := range [][]Finding{v.Active, v.Removed, v.Possible, v.AntiCheat} {
		sort.Slice(l, func(i, j int) bool {
			if a, b := rank[l[i].Tech.Cat], rank[l[j].Tech.Cat]; a != b {
				return a < b
			}
			return l[i].Tech.Name < l[j].Tech.Name
		})
	}

	switch {
	case len(v.Active) > 0:
		f := v.Active[0]
		v.Kind, v.Title, v.Explain, v.Confidence = string(f.Tech.Cat), f.Tech.Name, explain(f.Tech), f.Confidence
		if f.Tech.Cat == Account {
			v.Title = f.Tech.Name + " required"
		}
	case free != "" && !(steamSrc == SrcLocal && freeSrc != SrcLocal):
		v.Kind, v.Title, v.Explain = "drmfree", "DRM-free once installed", free
		v.Confidence = "medium"
		if freeSrc == SrcLocal {
			v.Notes = append(v.Notes, "This comes from the files on your PC. The surest test is to exit Steam and start the game's .exe directly.")
		}
	case steamReq != "":
		v.Kind, v.Title, v.Explain, v.Confidence = "steam", "Steam DRM only", steamReq, "medium"
		if steamSrc == SrcLocal {
			v.Confidence = "high"
		}
	case ok[SrcAPI] || ok[SrcPage]:
		v.Kind, v.Title = "none", "No third-party DRM reported"
		v.Explain = "Nothing beyond Steam itself is disclosed. Whether the game also runs without Steam is not documented."
		v.Confidence = "medium"
		if ok[SrcCurator] && ok[SrcWiki] {
			v.Confidence = "high"
		}
		if len(v.Removed) > 0 {
			v.Title = "No third-party DRM left"
			v.Explain = "What it used before has been removed and nothing else is reported. Whether the game also runs without Steam is not documented."
		}
	default:
		v.Kind, v.Title, v.Confidence = "incomplete", "Not enough data", "low"
		v.Explain = "The main sources could not be reached, so no conclusion is drawn. Try again in a moment."
		if noPage {
			v.Title, v.Explain = "No store page", "Steam has no public page for this app ID. It may be delisted, region-locked or not a game."
		}
	}

	if len(v.Active) == 0 && v.Kind != "incomplete" {
		for _, f := range v.Removed {
			if f.Conflict && len(v.Notes) == 0 {
				v.Notes = append(v.Notes, "Sources disagree about "+f.Tech.Name+". See below for which one is out of date.")
			}
		}
		// Do not present a clean bill of health while key sources are missing.
		if len(failed) > 0 && v.Confidence == "high" {
			v.Confidence = "medium"
		}
	}
	if v.Final && len(failed) > 0 {
		v.Notes = append(v.Notes, "Could not check: "+strings.Join(failed, ", ")+".")
	}
	if !v.Final && v.Kind == "incomplete" {
		v.Title, v.Explain = "Checking", "Waiting for the first source to answer."
	}
	return v
}

// leftoverLimit demotes an activation limit once the DRM that enforced it is
// gone. The limit is part of the same notice, so it goes stale with it.
func leftoverLimit(v Verdict) (active, possible []Finding) {
	active, possible = []Finding{}, v.Possible
	gone := ""
	for _, f := range v.Removed {
		if f.Tech.ID == "denuvo" || f.Tech.ID == "securom" {
			gone = f.Tech.Name
		}
	}
	for _, f := range v.Active {
		if f.Tech.ID == "securom" || f.Tech.ID == "denuvo" { // still enforced by the other one
			gone = ""
		}
	}
	for _, f := range v.Active {
		if gone != "" && f.Tech.ID == "activationlimit" {
			f.State, f.Confidence = Possible, "low"
			f.Why = "Still listed, but probably left over from " + gone + ", which has been removed."
			possible = append(possible, f)
			continue
		}
		active = append(active, f)
	}
	return active, possible
}

func resolveOne(cs []claim) Finding {
	f := Finding{Tech: cs[0].Tech, Sources: []string{}}
	have := map[State]map[string]*claim{Present: {}, Removed: {}, Possible: {}}
	for i := range cs {
		c := &cs[i]
		if have[c.State][c.src] == nil {
			have[c.State][c.src] = c
		}
	}
	pres, rem, poss := have[Present], have[Removed], have[Possible]
	store := pres[SrcAPI] != nil || pres[SrcPage] != nil
	curated := pres[SrcCurator] != nil || pres[SrcWiki] != nil
	local := pres[SrcLocal] != nil || pres[SrcManual] != nil

	use := func(m map[string]*claim) {
		for k := range m {
			f.Sources = append(f.Sources, k)
		}
		sort.Strings(f.Sources)
	}

	switch {
	case len(rem) > 0 && !curated && !local:
		f.State, f.Confidence = Removed, "medium"
		if len(rem) > 1 || rem[SrcCurator] != nil {
			f.Confidence = "high"
		}
		f.Why = removalText(rem)
		if store {
			f.Conflict = true
			f.Why += " The Steam store still shows the old notice."
		}
		use(rem)

	case len(rem) > 0:
		f.Conflict = true
		use(pres)
		// A dated removal newer than the tracker's entry wins.
		n := rem[SrcNews]
		if w := rem[SrcWiki]; w != nil && w.Date != "" && pres[SrcWiki] == nil && (n == nil || w.Date > n.Date) {
			n = w
		}
		if n != nil && !local && newer(n, pres[SrcCurator]) {
			f.State, f.Confidence = Removed, "medium"
			f.Sources = nil
			use(rem)
			f.Why = removalText(rem) + " Not every source has caught up yet."
			break
		}
		// The Denuvo tracker is updated within days; the wiki can lag.
		if rem[SrcCurator] != nil && !local {
			f.State, f.Confidence = Removed, "medium"
			f.Sources = nil
			use(rem)
			f.Why = removalText(rem) + " PCGamingWiki still lists it."
			break
		}
		f.State, f.Confidence = Present, "medium"
		f.Why = "Sources disagree: some report a removal, but current ones still list it. It may have been added back."

	case len(pres) > 0:
		f.State = Present
		n := len(pres)
		if pres[SrcAPI] != nil && pres[SrcPage] != nil {
			n-- // both are Steam's own disclosure, not independent confirmation
		}
		switch {
		case n >= 2 || store || local:
			f.Confidence = "high"
		case pres[SrcEULA] != nil && n == 1:
			f.Confidence = "medium"
			f.Why = "Named in the game's licence agreement, but not in the store notice. This is common before release or when the notice is late."
		case pres[SrcCurator] != nil:
			f.Confidence = "high"
			f.Why = "Reported by the Denuvo tracker, but missing from the Steam store page."
		default:
			f.Confidence = "medium"
		}
		if f.Why == "" {
			if n >= 2 {
				f.Why = fmt.Sprintf("Confirmed by %d independent sources.", n)
			} else {
				for _, c := range pres {
					f.Why = c.Detail
				}
			}
		}
		if cs[0].Tech.ID == "denuvo" && !store && (pres[SrcCurator] != nil || pres[SrcWiki] != nil) && n >= 2 {
			f.Why += " The Steam store page does not mention it."
		}
		use(pres)

	default:
		f.State, f.Confidence = Possible, "low"
		for _, c := range poss {
			f.Why = c.Detail
		}
		use(poss)
	}
	return f
}

func removalText(rem map[string]*claim) string {
	switch {
	case rem[SrcNews] != nil && rem[SrcNews].Date != "":
		return "The developer announced the removal on " + niceDate(rem[SrcNews].Date) + "."
	case rem[SrcWiki] != nil && rem[SrcWiki].Date != "":
		return "PCGamingWiki lists it as removed on " + niceDate(rem[SrcWiki].Date) + "."
	case rem[SrcCurator] != nil:
		return rem[SrcCurator].Detail
	case rem[SrcWiki] != nil:
		return "PCGamingWiki lists it as removed."
	}
	return "Reported as removed."
}

func newer(a, b *claim) bool {
	if a.Date == "" {
		return false
	}
	return b == nil || (b.Date != "" && a.Date > b.Date)
}

func niceDate(iso string) string {
	if t, err := time.Parse("2006-01-02", iso); err == nil {
		return t.Format("2 January 2006")
	}
	return iso
}

func explain(t Tech) string {
	switch t.ID {
	case "denuvo":
		return "Anti-tamper layer on top of Steam's own DRM. Needs an online activation, renewed from time to time and after hardware changes."
	case "online":
		return "Needs a working internet connection for as long as you play."
	case "ea", "ubisoft", "rockstar", "epic", "battlenet":
		return "Starts through, or needs an account with, a second service in addition to Steam."
	case "gfwl":
		return "Depends on Microsoft's discontinued Games for Windows LIVE client."
	case "activationlimit":
		return "Limits how many machines can activate the game in a given period."
	}
	switch t.Cat {
	case AntiTamper:
		return "Code protection built into the game's executable."
	case Legacy:
		return "Older copy protection that can cause trouble on current versions of Windows."
	case Account:
		return "The store page asks for a third-party account. This is a sign-in requirement rather than copy protection."
	}
	return "Third-party DRM on top of Steam."
}
