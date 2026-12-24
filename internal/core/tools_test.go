package core

import (
	"testing"

	"steamlookup/internal/drm"
)

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"2.0.0 test build 5", "v1.9.1", false}, {"2.0.0", "v2.0.1", true}, {"v1.9.1", "1.10.0", true}, {"2.0.0", "garbage", false}} {
		if versionLess(c.a, c.b) != c.want {
			t.Error(c)
		}
	}
}

func TestLearned(t *testing.T) {
	d := t.TempDir()
	const re9 = 3764200
	c := New(d, "")
	if c.badge(re9) != "present" {
		t.Fatal("test expects the built-in list to still have Denuvo here")
	}
	rep := func(removed bool, wiki string) drm.Report {
		f := []drm.Finding{{Tech: drm.Tech{ID: "denuvo"}}}
		v := drm.Verdict{Final: true, Kind: "antitamper", Active: f}
		if removed {
			v.Active, v.Removed = nil, f
		}
		return drm.Report{AppID: re9, Verdict: v, Sources: []drm.SourceResult{{ID: drm.SrcWiki, Status: wiki}}}
	}
	c.learn(rep(true, "ok"))
	c.learn(rep(false, "error")) // wiki down on the next check
	if c = New(d, ""); c.badge(re9) != "removed" {
		t.Error("a found removal was forgotten")
	}
	c.learn(rep(false, "ok"))
	if c.badge(re9) != "present" {
		t.Error("a full check must be able to correct it")
	}
}

func TestWatch(t *testing.T) {
	d := t.TempDir()
	c := New(d, "")
	var notes []string
	c.Notify = func(a, b string) { notes = append(notes, b) }
	const id = 999001
	rep := func(state, wiki string) {
		v := drm.Verdict{Final: true, Kind: "none"}
		f := []drm.Finding{{Tech: drm.Tech{ID: "denuvo"}}}
		switch state {
		case "present":
			v.Active = f
		case "removed":
			v.Removed = f
		}
		c.watchReport(drm.Report{AppID: id, Name: "G", Verdict: v, Sources: []drm.SourceResult{{ID: drm.SrcWiki, Status: wiki}}})
	}
	rep("present", "ok") // not watched
	c.WatchSet(id, "G", "none", true)
	for i, s := range []struct {
		state, wiki string
		total       int
	}{
		{"none", "ok", 0}, {"present", "error", 0}, {"present", "ok", 1}, {"present", "ok", 1},
		{"none", "ok", 1}, // silence is not a removal
		{"removed", "error", 2}, {"present", "error", 2}, {"removed", "ok", 2}, {"present", "ok", 3},
	} {
		if rep(s.state, s.wiki); len(notes) != s.total {
			t.Fatalf("step %d: %v", i, notes)
		}
	}
	if notes[0] != "This game now uses Denuvo." || notes[1] != "Denuvo has been removed from this game." || notes[2] != "Denuvo has been added back to this game." {
		t.Error(notes)
	}
	c = New(d, "")
	if v := c.WatchView(); len(v.Items) != 1 || len(v.Changes) != 3 {
		t.Errorf("not kept: %+v", v)
	}
	// Watching a game that already has Denuvo says nothing until it changes.
	c.Notify = func(a, b string) { t.Error("told about a known state:", b) }
	c.WatchSet(3764200, "RE", "", true)
	c.sweep()
	c.sweep()
}
