package saves

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Import takes over games, sync records and the Google sign-in from the original
// Save Sync, once. Its files are only read.
func (m *Manager) Import(old string) {
	m.mu.Lock()
	done := m.cfg.Imported
	m.mu.Unlock()
	if done || old == "" {
		return
	}
	var man struct {
		Games map[string]struct {
			Name     string   `json:"name"`
			Paths    []Path   `json:"save_paths"`
			Path     string   `json:"save_path"`
			Template string   `json:"save_path_template"`
			Source   string   `json:"save_path_source"`
			Auto     bool     `json:"auto_download"`
			Last     *float64 `json:"last_sync"`
			Dirs     []string `json:"deployed_dirs"`
			Proxy    []string `json:"proxy_dirs"`
		} `json:"games"`
	}
	b, err := os.ReadFile(filepath.Join(old, "save_gd_manifest.json"))
	if err != nil {
		return
	}
	if json.Unmarshal(b, &man) != nil {
		return
	}
	state := map[string]Base{}
	if b, err := os.ReadFile(filepath.Join(old, "save_gd_sync_state.json")); err == nil {
		_ = json.Unmarshal(b, &state)
	}
	if !m.Auth.SignedIn() {
		m.Auth.Import(filepath.Join(old, "token.json"))
	}
	m.mu.Lock()
	for k, e := range man.Games {
		id, _ := strconv.Atoi(k)
		if id == 0 || m.cfg.Games[id] != nil {
			continue
		}
		g := &Game{AppID: id, Name: e.Name, Auto: true, Download: e.Auto, Manual: e.Source == "manual"}
		seen := map[string]bool{}
		for _, d := range append(e.Dirs, e.Proxy...) {
			if d != "" && !seen[d] {
				seen[d] = true
				g.OldDirs = append(g.OldDirs, d)
			}
		}
		if len(e.Paths) == 0 && (e.Path != "" || e.Template != "") {
			e.Paths = []Path{{"dir", e.Template, e.Path}}
		}
		r := m.roots(id)
		for _, p := range e.Paths {
			d := p.Path
			if portable(p.Template) {
				if x := r.Resolve(p.Template); x != "" {
					d = x
				}
			} else {
				p.Template = r.Template(d)
			}
			if d == "" || r.TooBroad(d) {
				continue
			}
			if st, err := os.Stat(d); err == nil && !st.IsDir() {
				p.Kind = "file"
			}
			p.Path = d
			g.Paths = append(g.Paths, p)
		}
		if s, ok := state[k]; ok && s.Local != "" && s.Remote != "" {
			g.Base = &Base{s.Local, s.Remote}
		}
		if e.Last != nil {
			g.LastSync = time.Unix(int64(*e.Last), 0)
		}
		m.cfg.Games[id] = g
	}
	m.cfg.Imported = true
	m.save()
	m.mu.Unlock()
	m.host.Changed()
}

const oldMarker = ".steam_lookup_save_gd.json"

// oldHooks finds version.dll files that the original program placed. A file is
// only recognised by the text it contains, so a game's own version.dll or a mod
// is never mistaken for it.
func oldHooks(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		p := filepath.Join(d, "version.dll")
		st, err := os.Stat(p)
		if err != nil || st.Size() > 4<<20 {
			continue
		}
		if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(`\SteamLookup\save_gd.exe`)) {
			out = append(out, p)
		}
	}
	return out
}

// Cleanup removes what the original program left in game folders and autostart.
func (m *Manager) Cleanup() (removed int, failed []string) {
	m.mu.Lock()
	var dirs []string
	for _, g := range m.cfg.Games {
		dirs = append(dirs, g.OldDirs...)
	}
	m.mu.Unlock()
	for _, p := range oldHooks(dirs) {
		if err := os.Remove(p); err != nil {
			failed = append(failed, p)
			continue
		}
		removed++
		_ = os.Remove(filepath.Join(filepath.Dir(p), oldMarker))
	}
	if s := startupShortcut(); s != "" {
		_ = os.Remove(s)
	}
	m.host.Changed()
	return removed, failed
}
