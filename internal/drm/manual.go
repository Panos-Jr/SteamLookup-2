package drm

// Entry is DRM set by hand for games whose protection no source discloses.
type Entry struct {
	Tech  string
	Badge string
	Note  string
}

// manual is keyed by app ID. Add a line here to correct a game.
var manual = map[int]Entry{
	1314140: {"aderow", "aderow", "TramSim Vienna uses Aderow Anti-Tamper. The Steam store page does not disclose it."},
	1736400: {"aderow", "aderow", "TramSim Munich uses Aderow Anti-Tamper. The Steam store page does not disclose it."},
}

func (m Entry) source() SourceResult {
	return SourceResult{ID: SrcManual, Name: "SteamLookup's own list", Status: "ok", Summary: m.Note,
		Evidence: []Evidence{{Tech: techByID(m.Tech), State: Present, Detail: m.Note}}}
}

// Badge is the list label of a game: a tracker state, a manual label or "".
func (e *Engine) Badge(appid int) string {
	if m, ok := manual[appid]; ok {
		return m.Badge
	}
	if t, ok := e.Tracker.Get(appid); ok {
		return string(t.State)
	}
	return ""
}

// Known returns what is known about a game without going online.
func (e *Engine) Known(appid int) []SourceResult {
	var out []SourceResult
	if m, ok := manual[appid]; ok {
		out = append(out, m.source())
	}
	if t, ok := e.Tracker.Get(appid); ok {
		out = append(out, e.TrackedSource(t))
	}
	return out
}
