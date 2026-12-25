package drm

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"steamlookup/internal/local"
	"steamlookup/internal/netx"
)

func ids(t []Tech) (s string) {
	for _, x := range t {
		s += x.ID + " "
	}
	return
}

func TestIdentify(t *testing.T) {
	for in, want := range map[string]string{
		"Denuvo Anti-tamper<br>5 a day machine activation limit": "denuvo activationlimit ",
		"Denuvo Anti-Cheat": "",
		"EA online activation and EA app software installation and background use required.": "ea ",
		"The original game":              "",
		"Advantages across stages":       "",
		"Colours are faded":              "",
		"Origin":                         "ea ",
		"Ubisoft Connect":                "ubisoft ",
		"VMProtect":                      "vmprotect ",
		"Always-online":                  "online ",
		"Rockstar Games":                 "rockstar ",
		"Games for Windows - LIVE":       "gfwl ",
		"SecuROM™ 5 machine activations": "securom activationlimit ",
	} {
		if got := ids(Identify(in)); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func src(id, status string, ev ...Evidence) SourceResult {
	return SourceResult{ID: id, Name: id, Status: status, Evidence: ev}
}
func den(s State, date string) Evidence {
	return Evidence{Tech: techByID("denuvo"), State: s, Date: date, Detail: "x"}
}

func TestResolve(t *testing.T) {
	free := src(SrcWiki, "ok")
	free.drmFree = "yes"
	for _, c := range []struct {
		name, kind, conf string
		removed          int
		in               []SourceResult
	}{
		{"store and tracker agree", "antitamper", "high", 0, []SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Present, "2025-01-01"))}},
		{"store late, tracker knows", "antitamper", "high", 0, []SourceResult{src(SrcAPI, "ok"), src(SrcCurator, "ok", den(Present, "2025-01-01"))}},
		{"stale store notice after removal", "none", "high", 1, []SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Removed, "2025-01-01")), src(SrcWiki, "ok")}},
		{"announcement newer than tracker", "none", "high", 1, []SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Present, "2025-01-01")), src(SrcNews, "ok", den(Removed, "2026-01-01")), src(SrcWiki, "ok")}},
		{"added back after announcement", "antitamper", "medium", 0, []SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Present, "2026-05-01")), src(SrcNews, "ok", den(Removed, "2025-01-01"))}},
		{"wiki lags behind tracker", "none", "high", 1, []SourceResult{src(SrcAPI, "ok"), src(SrcCurator, "ok", den(Removed, "2025-01-01")), src(SrcWiki, "ok", den(Present, ""))}},
		{"wiki down, removal could be missed", "antitamper", "medium", 0, []SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Present, "2025-01-01")), src(SrcWiki, "error")}},
		{"licence only", "antitamper", "medium", 0, []SourceResult{src(SrcAPI, "ok"), src(SrcEULA, "ok", den(Present, ""))}},
		{"licence says may", "none", "medium", 0, []SourceResult{src(SrcAPI, "ok"), src(SrcEULA, "ok", den(Possible, ""))}},
		{"files look like denuvo", "none", "medium", 0, []SourceResult{src(SrcAPI, "ok"), src(SrcLocal, "ok", den(Possible, ""))}},
		{"everything down is not DRM-free", "incomplete", "low", 0, []SourceResult{src(SrcAPI, "error"), src(SrcPage, "error"), src(SrcWiki, "error")}},
		{"wiki down lowers certainty", "none", "medium", 0, []SourceResult{src(SrcAPI, "ok"), src(SrcCurator, "ok"), src(SrcWiki, "error")}},
		{"wiki silence is not DRM-free", "none", "high", 0, []SourceResult{src(SrcAPI, "ok"), src(SrcCurator, "ok"), src(SrcWiki, "ok")}},
		{"wiki says drm-free", "drmfree", "medium", 0, []SourceResult{src(SrcAPI, "ok"), free}},
	} {
		v := Resolve(c.in)
		if v.Kind != c.kind || v.Confidence != c.conf || len(v.Removed) != c.removed {
			t.Errorf("%s: got %s/%s removed=%d", c.name, v.Kind, v.Confidence, len(v.Removed))
		}
	}
	stub := src(SrcLocal, "ok")
	stub.steamDRM = "wrapped"
	if v := Resolve([]SourceResult{src(SrcAPI, "ok"), free, stub}); v.Kind != "steam" || v.Confidence != "high" {
		t.Errorf("installed files must outrank the wiki: %s", v.Kind)
	}
}

const page = `{{Infobox game|cover=x.jpg}}
'''Game''' is a game.<!-- {{DRM|Denuvo}} -->
==Availability==
{{Availability|
{{Availability/row| Epic Games Store | game | Epic Games Launcher | {{DRM|Arxan}}. | | Windows }}
{{Availability/row| Steam | 123 | %STEAM% | %NOTES% | | Windows, OS X }}
{{Availability/row| 1= Retail |2= |3= disc |4= {{DRM|SecuROM|7}} |5= |6= Windows }}
}}
%BELOW%

==Essential improvements==
===Patches===
Version 1.1 {{DRM|StarForce}}
==Other information==
{{Middleware
|physics = Havok
|anticheat = [[Easy Anti-Cheat]], BattlEye
}}`

func TestWiki(t *testing.T) {
	mk := func(steam, notes, below string) wikiFacts {
		s := page
		for k, v := range map[string]string{"%STEAM%": steam, "%NOTES%": notes, "%BELOW%": below} {
			s = replace(s, k, v)
		}
		return parseWiki(s, "", "u")
	}
	show := func(w wikiFacts) (s string) {
		for _, e := range w.ev {
			s += e.Tech.ID + ":" + string(e.State) + " "
		}
		return
	}
	const ac = "eac:present battleye:present "
	w := mk("Steam", "{{DRM|Denuvo Anti-Tamper|x64|EA app|offline=no}}", "")
	if g := show(w); g != "denuvo:present online:present ea:present "+ac && g != "denuvo:present ea:present online:present "+ac || !w.steam || w.free {
		t.Error(g, w.steam, w.free)
	}
	w = mk("DRM-free", "Launch directly from the exe.", "{{ii}} {{Removed DRM|Denuvo Anti-Tamper}} in patch 1.2.")
	if g := show(w); g != "denuvo:removed "+ac || !w.free {
		t.Error(g, w.free)
	}
	w = mk("", "", "{{ii}} All versions use {{DRM|VMProtect}}.")
	if g := show(w); g != "vmprotect:present "+ac || w.free || w.steam || !w.hasSteam {
		t.Error(g, w)
	}
	parseWiki("{{Availability|{{Availability/row|Steam|1|{{DRM|", "", "u") // unbalanced: must not hang or panic
}

func replace(s, a, b string) string {
	for i := 0; i+len(a) <= len(s); i++ {
		if s[i:i+len(a)] == a {
			return s[:i] + b + s[i+len(a):]
		}
	}
	return s
}

func TestAnnouncements(t *testing.T) {
	for s, want := range map[string]bool{
		"Patch notes[*]Removed Denuvo Anti-Tamper.[*]Fixed a crash":  true,
		"With this update the game no longer uses Denuvo.":           true,
		"We will not remove Denuvo. Removed a duplicate sound file.": false,
		"Many of you asked why Denuvo was not removed.":              false,
		"Denuvo Anti-Cheat has been removed from the game.":          false,
		"SecuROM has been removed from all versions.":                true,
		"Venom's symbiote was removed from the final fight.":         false,
		"Denuvo is used. We removed two maps.":                       false,
	} {
		if got := len(announcesRemoval(s)) > 0; got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}

func TestEULA(t *testing.T) {
	e := eulaEvidence("PROTECTED BY DIGITAL RIGHTS MANAGEMENT SOFTWARE AND DENUVO ANTI-TAMPER PROTECTION", "u")
	if len(e) != 1 || e[0].State != Present {
		t.Error(e)
	}
	e = eulaEvidence("The Product may be protected by Denuvo Anti-Tamper (“Denuvo”). Denuvo tech is owned by X.", "u")
	if len(e) != 1 || e[0].State != Possible {
		t.Error(e)
	}
	if e = eulaEvidence("Mega Man Star Force Legacy Collection", "u"); len(e) != 0 {
		t.Error("a game title was read as StarForce DRM")
	}
	for _, s := range []string{"No external third-party DRM (such as Denuvo) is used.", "The Game does not use Denuvo."} {
		if e = eulaEvidence(s, "u"); len(e) != 0 {
			t.Errorf("a denial was read as DRM: %s", s)
		}
	}
	if e = eulaEvidence("We use Denuvo Anti-Cheat.", "u"); len(e) != 0 {
		t.Error(e)
	}
}

func TestSeedAndDates(t *testing.T) {
	l, _, _ := NewTracker(nil).All()
	if len(l) < 380 {
		t.Fatalf("only %d entries", len(l))
	}
	now := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{"December 30": "2025-12-30", "January 2": "2026-01-02", "August 25, 2016": "2016-08-25", "?": ""} {
		if g := parseCuratorDate(in, now); g != want {
			t.Errorf("%s: %s", in, g)
		}
	}
}

func TestScanToEvidence(t *testing.T) {
	d := t.TempDir()
	put := func(n string, b []byte) { _ = os.WriteFile(filepath.Join(d, n), b, 0o644) }
	put("game.exe", local.FakePE(".text", ".rdata"))
	check := func(kind string) {
		t.Helper()
		r, err := local.Scan(d)
		if err != nil {
			t.Fatal(err)
		}
		s := src(SrcLocal, "ok")
		FromScan(r, &s)
		if v := Resolve([]SourceResult{src(SrcAPI, "ok"), s}); v.Kind != kind {
			t.Errorf("want %s got %s (%s)", kind, v.Kind, s.Summary)
		}
	}
	check("drmfree")
	put("steam_api64.dll", []byte("x"))
	check("none")
	put("game.exe", local.FakePE(".text", ".bind"))
	check("steam")
	put("game.exe", local.FakePE(".text", ".vmp0"))
	check("antitamper")
}

func TestNotices(t *testing.T) {
	for in, want := range map[string]string{
		"Denuvo Anti-Piracy DRM was removed on December 23, 2026.[12]":                    "removed|denuvo:removed:2026-12-23 ",
		"Denuvo Anti-Piracy DRM was removed from the game with Update #5.":                "removed|denuvo:removed: ",
		"Denuvo Anti-Piracy DRM was removed from the Steam version on 18 December 2019.":  "removed|denuvo:removed:2019-12-18 ",
		"All versions require Symbiote DRM. [citation needed]":                            "active|symbiote:present: ",
		"All versions require Denuvo Anti-Piracy, VMProtect, and Capcom Anti-Tamper DRM.": "active|denuvo:present: vmprotect:present: capcom:present: ",
		"Microsoft Store version requires Enigma Protector DRM.":                          "info|",
		"Denuvo Anti-Piracy DRM was removed from the Epic Games Store version.":           "info|",
		"SecuROM and VMProtect DRM were removed in patch 1.3.":                            "removed|vmprotect:removed: securom:removed: ",
		"Denuvo Anti-Piracy DRM was replaced with Enigma Protector DRM.":                  "active|denuvo:removed: enigma:present: ",
		"Denuvo Anti-Piracy DRM will be removed in January.":                              "info|",
		"FooGuard DRM was removed on January 5, 2026.":                                    "removed|drm:fooguard:removed:2026-01-05 ",
		"All versions require BarLock DRM.":                                               "active|drm:barlock:present: ",
		"Always online requirement was removed in patch 2.":                               "removed|online:removed: ",
		"Denuvo Anti-Cheat was removed.":                                                  "info|",
		"Can be run without Uplay.":                                                       "info|",
		"DRM-free when launched directly from executable.":                                "info|",
		"Anniversary Edition also available.":                                             "",
	} {
		ev, n := readNotice(in, "u", false)
		got := ""
		if n != nil {
			got = n.Kind + "|"
		}
		for _, e := range ev {
			got += e.Tech.ID + ":" + string(e.State) + ":" + e.Date + " "
		}
		if got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
}

// The page from the bug report: Steam and an activation limit in the DRM
// column, and the removal only in a note under the table.
func TestRemovalNote(t *testing.T) {
	const head = "==Availability==\n{{Availability|\n{{Availability/row| Retail | | Steam | Code in a box.<ref>x</ref> | | Windows }}\n{{Availability/row| Steam | 1 | Steam, actlimit | [https://x.y Anniversary Edition] also available. | | Windows }}\n}}\n"
	const html = `<li><a href="#Availability">Availability</a></li><h2><span class="mw-headline" id="Availability">Availability</span><a>Link</a></h2>
<table><tr><td>Retail<table><tr><td>x</td></tr></table></td><td>{{x}} All versions require SecuROM DRM.</td></tr></table>
<p><span></span> <a href="/wiki/Denuvo">Denuvo Anti-Piracy</a> <abbr>DRM</abbr> was removed on December 23, 2026.<sup id="r"><a>&#91;12&#93;</a></sup></p>
<h2>Essential improvements</h2><p>Denuvo Anti-Piracy DRM is required.</p>`
	for name, c := range map[string][2]string{
		"active template in the note":  {head + "{{ii}} {{DRM|Denuvo Anti-Piracy}} was removed on December 23, 2026.<ref>y</ref>\n==Next==", ""},
		"removed template in the note": {head + "{{ii}} {{Removed DRM|Denuvo Anti-Piracy}} was removed on December 23, 2026.\n", ""},
		"date inside the template":     {head + "{{ii}} {{Removed DRM|Denuvo Anti-Piracy|December 23, 2026}}\n", ""},
		"plain link":                   {head + "{{ii}} [[Denuvo|Denuvo Anti-Piracy]] [[DRM]] was removed on December 23, 2026.\n", ""},
		"unknown template, page only":  {head + "{{mystery|Denuvo}}\n", html},
		"no wikitext at all":           {"", html},
	} {
		w := parseWiki(c[0], c[1], "u")
		if !w.has("denuvo", Removed) || w.has("denuvo", Present) || w.has("securom", Present) || len(w.notices) == 0 {
			t.Errorf("%s: %+v", name, w)
			continue
		}
		wiki := src(SrcWiki, "ok", w.ev...)
		// Steam and the tracker have not been updated yet.
		v := Resolve([]SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Present, "2025-01-01")), wiki})
		if v.Kind != "none" || len(v.Removed) != 1 {
			t.Errorf("%s: verdict %s %+v", name, v.Kind, v.Removed)
		}
	}
}

func TestManual(t *testing.T) {
	e := &Engine{Tracker: NewTracker(nil)}
	for _, id := range []int{1314140, 1736400} {
		v := Resolve(append(e.Known(id), src(SrcAPI, "ok"), src(SrcPage, "ok"), src(SrcWiki, "ok")))
		if v.Title != "Aderow Anti-Tamper" || v.Confidence != "high" || e.Badge(id) != "aderow" {
			t.Errorf("%d: %s %s", id, v.Title, v.Confidence)
		}
	}
}

// A page with both an old "requires" line and a newer removal note, while Steam
// and the tracker are out of date and two other protections remain.
func TestContradictingNotes(t *testing.T) {
	const notes = "All versions require Denuvo and VMProtect and Capcom Anti-Tamper DRM.|5 different PCs within a day machine activation limit.|Denuvo Anti-Piracy DRM was removed on December 23, 2026."
	html := `<h2 id="Availability">Availability</h2>`
	for _, n := range strings.Split(notes, "|") {
		html += "<p>" + n + "</p>"
	}
	wikitext := "{{Availability|\n{{Availability/row| Steam | 1 | Steam, actlimit | 5 different PCs within a day machine activation limit. | | Windows }}\n}}\n{{ii}} All versions require {{DRM|Denuvo||VMProtect||Capcom Anti-Tamper}}.\n{{ii}} {{Removed DRM|Denuvo Anti-Piracy}} was removed on December 23, 2026.\n"
	for name, c := range map[string][2]string{"both": {wikitext, html}, "wikitext": {wikitext, ""}, "page": {"", html}} {
		w := parseWiki(c[0], c[1], "u")
		store := notices("Denuvo Anti-tamper<br>5 different PC within a day machine activation limit", "", "u")
		v := Resolve([]SourceResult{src(SrcAPI, "ok", store...), src(SrcPage, "ok", store...), src(SrcCurator, "ok", den(Present, "2025-12-01")), src(SrcWiki, "ok", w.ev...)})
		list := func(l []Finding) (s string) {
			for _, f := range l {
				s += f.Tech.ID + " "
			}
			return
		}
		if list(v.Active) != "capcom vmprotect " || list(v.Removed) != "denuvo " || list(v.Possible) != "activationlimit " {
			t.Errorf("%s: active %q removed %q possible %q", name, list(v.Active), list(v.Removed), list(v.Possible))
		}
	}
	// Added back later: the newer tracker entry and the wording both count.
	w := parseWiki("", `<h2 id="Availability">A</h2><p>Denuvo Anti-Piracy DRM was removed on May 1, 2025.</p><p>Denuvo Anti-Piracy DRM was added back in patch 3.</p>`, "u")
	if v := Resolve([]SourceResult{src(SrcAPI, "ok", den(Present, "")), src(SrcCurator, "ok", den(Present, "2025-06-01")), src(SrcWiki, "ok", w.ev...)}); v.Kind != "antitamper" {
		t.Errorf("added back: %s", v.Kind)
	}
}

// Requiem as it really was on 23 December: revision 200 only has the removal
// note, revision 100 still required three products. Whichever of the two
// requests is answered from an old cache, only revision 200 may count.
func TestRevisionsAreNotMixed(t *testing.T) {
	const row = "{{Availability|\n{{Availability/row| Steam | 1 | Steam, actlimit | also available. | | Windows }}\n}}\n"
	oldText := row + "{{ii}} All versions require {{DRM|Denuvo||VMProtect||Capcom Anti-Tamper}}.\n==x=="
	newText := row + "{{ii}} {{Removed DRM|Denuvo Anti-Piracy}} was removed on December 23, 2026.\n===Version differences===\n{{ii}} The Anniversary Edition contains the base game."
	html := func(rev int, note string) string {
		return fmt.Sprintf(`<script>{"wgPageName":"RE","wgRevisionId":%d}</script><h2 id="Availability">A</h2><p>%s</p><h3>Version differences</h3>`, rev, note)
	}
	const oldNote, newNote = "All versions require Denuvo Anti-Piracy, VMProtect, and Capcom Anti-Tamper DRM.", "Denuvo Anti-Piracy DRM was removed on December 23, 2026.<sup>[12]</sup>"
	for name, c := range map[string]struct {
		page string
		rev  int
		text string
	}{
		"source outdated": {html(200, newNote), 100, oldText},
		"page outdated":   {html(100, oldNote), 200, newText},
		"both current":    {html(200, newNote), 200, newText},
	} {
		d := t.TempDir()
		put := func(u, body string) {
			_ = os.WriteFile(filepath.Join(d, fmt.Sprintf("%x.bin", sha1.Sum([]byte(u)))), []byte(body), 0o644)
		}
		q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
		const api = "https://www.pcgamingwiki.com/w/api.php?format=json&maxage=0&smaxage=0"
		put("https://www.pcgamingwiki.com/api/appid.php?appid=1", c.page)
		put(api+"&action=query&prop=revisions&rvprop=ids%7Ctimestamp%7Ccontent&rvslots=main&redirects=1&titles=RE",
			fmt.Sprintf(`{"query":{"pages":{"9":{"revisions":[{"revid":%d,"timestamp":"2026-12-23T19:00:00Z","slots":{"main":{"*":%s}}}]}}}}`, c.rev, q(c.text)))
		put(api+"&action=parse&prop=wikitext&oldid=200", `{"parse":{"wikitext":{"*":`+q(newText)+`}}}`)
		e := &Engine{Net: netx.New(d)}
		s := src(SrcWiki, "ok")
		if err := e.wiki(context.Background(), 1, false, &s); err != nil {
			t.Fatal(name, err)
		}
		store := notices("Denuvo Anti-tamper<br>5 different PC within a day machine activation limit", "", "u")
		v := Resolve([]SourceResult{src(SrcAPI, "ok", store...), src(SrcPage, "ok", store...), src(SrcCurator, "ok", den(Present, "2025-11-02")), s})
		if v.Title != "Steam DRM only" || len(v.Active) != 0 || len(v.Removed) != 1 || len(v.Possible) != 1 || len(s.Notices) != 1 {
			t.Errorf("%s: %s active=%v notices=%v", name, v.Title, v.Active, s.Notices)
		}
	}
}

func TestSaveTemplates(t *testing.T) {
	got := saveTemplates(`{{Game data|
{{Game data/saves|Windows|{{p|userprofile}}\Documents\My Games\X\*.sav|{{P|localappdata}}\X}}
{{Game data/saves|Steam|{{p|steam}}\userdata\{{p|uid}}\1\remote}}
{{Game data/saves|OS X|{{p|osxhome}}/Library}}<!-- {{Game data/saves|Windows|old}} -->
{{Game data/config|Windows|{{p|game}}\cfg}}
}}`)
	if strings.Join(got, ";") != `{{p|userprofile}}\Documents\My Games\X\*.sav;{{P|localappdata}}\X;{{p|steam}}\userdata\{{p|uid}}\1\remote` {
		t.Error(got)
	}
}