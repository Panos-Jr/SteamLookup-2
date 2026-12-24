package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"steamlookup/internal/hubcap"
	"steamlookup/internal/local"
	"steamlookup/internal/ost"
	"steamlookup/internal/steam"
)

type appliedGame struct {
	AppID int    `json:"appid"`
	Name  string `json:"name"`
	Tool  string `json:"tool"`
	At    string `json:"at"`
}

// AppliedItem is one applied game with its folder, files and bypass state.
type AppliedItem struct {
	AppID     int      `json:"appid"`
	Name      string   `json:"name"`
	Tool      string   `json:"tool"`
	At        string   `json:"at"`
	Dir       string   `json:"dir"`
	HasBypass bool     `json:"hasBypass"`
	Files     []string `json:"files,omitempty"`
}

// AppliedView is the list shown in Tools.
type AppliedView struct {
	Items []AppliedItem `json:"items"`
}

func (c *Core) appliedFile() string {
	return filepath.Join(filepath.Dir(c.cfg), "applied.json")
}

func (c *Core) loadApplied() []appliedGame {
	var l []appliedGame
	if b, err := os.ReadFile(c.appliedFile()); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	return l
}

func (c *Core) saveApplied(l []appliedGame) {
	b, _ := json.MarshalIndent(l, "", "  ")
	if t := c.appliedFile() + ".tmp"; os.WriteFile(t, b, 0o644) == nil {
		_ = os.Rename(t, c.appliedFile())
	}
}

func (c *Core) rememberApplied(appID int, name, tool string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.loadApplied()
	now := time.Now().UTC().Format(time.RFC3339)
	for i := range l {
		if l[i].AppID == appID {
			l[i].Name, l[i].Tool, l[i].At = name, tool, now
			c.saveApplied(l)
			return
		}
	}
	c.saveApplied(append(l, appliedGame{appID, name, tool, now}))
}

func (c *Core) forgetApplied(appID int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.loadApplied()
	out := l[:0]
	for _, g := range l {
		if g.AppID != appID {
			out = append(out, g)
		}
	}
	c.saveApplied(out)
}

func (c *Core) appliedName(appID int) string {
	for _, g := range c.loadApplied() {
		if g.AppID == appID {
			return g.Name
		}
	}
	return ""
}

func (c *Core) trackerName(appID int) string {
	if t, ok := c.eng.Tracker.Get(appID); ok {
		return t.Name
	}
	return ""
}

// gameDir finds a game folder even when Steam has no manifest for it yet:
// installed list first, then the app manifest, then the folder name.
func (c *Core) gameDir(appID int, name string) string {
	if g := c.game(appID); g != nil {
		return g.Dir
	}
	root := local.SteamDir(c.Settings().SteamDir)
	if d := local.DirForApp(root, appID); d != "" {
		return d
	}
	if name == "" {
		name = c.appliedName(appID)
	}
	if name == "" {
		name = c.trackerName(appID)
	}
	if name != "" {
		return local.FindDirByName(root, name)
	}
	return ""
}

// AppliedView lists the games whose Lua files sit in config/stplug-in or
// config/lua — the manifests that are actually applied. App IDs are turned
// into names from the Denuvo tracker, the local library, or Steam's catalogue,
// and learned names are kept for the next start.
func (c *Core) AppliedView() AppliedView {
	root := local.SteamDir(c.Settings().SteamDir)
	discovered := hubcap.DiscoverApplied(root)
	c.mu.Lock()
	saved := c.loadApplied()
	c.mu.Unlock()
	by := map[int]appliedGame{}
	for _, g := range saved {
		by[g.AppID] = g
	}
	var missing []int
	for id := range discovered {
		g := by[id]
		g.AppID = id
		if g.Name == "" {
			if n := c.trackerName(id); n != "" {
				g.Name = n
			} else if x := c.game(id); x != nil && x.Name != "" {
				g.Name = x.Name
			}
		}
		if g.Name == "" {
			missing = append(missing, id)
		}
		by[id] = g
	}
	if len(missing) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		names := steam.Names(ctx, c.net, missing)
		cancel()
		for id, n := range names {
			g := by[id]
			g.AppID, g.Name = id, n
			by[id] = g
		}
	}
	// Keep newly learned names.
	c.mu.Lock()
	cur := c.loadApplied()
	idx := map[int]int{}
	for i := range cur {
		idx[cur[i].AppID] = i
	}
	changed := false
	for id, g := range by {
		if g.Name == "" {
			continue
		}
		if i, ok := idx[id]; ok {
			if cur[i].Name != g.Name {
				cur[i].Name = g.Name
				changed = true
			}
		} else {
			cur = append(cur, appliedGame{AppID: id, Name: g.Name})
			changed = true
		}
	}
	if changed {
		c.saveApplied(cur)
	}
	c.mu.Unlock()

	v := AppliedView{Items: []AppliedItem{}}
	for id, files := range discovered {
		g := by[id]
		it := AppliedItem{AppID: id, Name: g.Name, At: g.At}
		tools := map[string]bool{}
		for _, f := range files {
			it.Files = append(it.Files, f.Name)
			tools[f.Tool] = true
		}
		var tl []string
		for t := range tools {
			tl = append(tl, t)
		}
		sort.Strings(tl)
		it.Tool = strings.Join(tl, ", ")
		it.Dir = c.gameDir(id, g.Name)
		if it.Dir != "" {
			it.HasBypass = ost.HasBypass(it.Dir)
		}
		v.Items = append(v.Items, it)
	}
	sort.Slice(v.Items, func(i, j int) bool {
		a, b := strings.ToLower(v.Items[i].Name), strings.ToLower(v.Items[j].Name)
		if a != b {
			return a < b
		}
		return v.Items[i].AppID < v.Items[j].AppID
	})
	return v
}