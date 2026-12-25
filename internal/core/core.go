// Package core is the application behind the window. It has no UI dependency,
// so the desktop shell and the development server run exactly the same code.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"steamlookup/internal/drm"
	"steamlookup/internal/hubcap"
	"steamlookup/internal/local"
	"steamlookup/internal/netx"
	"steamlookup/internal/ost"
	"steamlookup/internal/saves"
	"steamlookup/internal/steam"
)

// Settings are stored in the user's config folder.
type Settings struct {
	SteamDir string `json:"steamDir"`
	// HubcapKey is also written to ~/.steam_lookup_hubcap.json, the file the
	// original SteamLookup and OpenSteamTray read.
	HubcapKey string `json:"hubcapKey,omitempty"`
	// ApplyTool is "SteamTools" or "OpenSteamTool".
	ApplyTool string `json:"applyTool,omitempty"`
	// Keep running without a window so that saves are backed up after playing.
	Background bool `json:"background"`
	// Show a Windows notification when the window is hidden in background mode.
	BackgroundNotification bool `json:"backgroundNotification"`
	// Start that way together with Windows.
	Startup bool `json:"startup"`

	// Show notifications when the OST bypass handles an installed game.
	OSTBypassNotifications bool `json:"ostBypassNotifications"`
}

// Core is the application state.
type Core struct {
	Emit   func(event string, data any)
	Notify func(title, text string)
	Saves  *saves.Manager

	eng *drm.Engine
	net *netx.Client
	cfg string

	mu     sync.Mutex
	set    Settings
	known  map[int]learned
	watch  *watcher
	games  []local.Game
	gAt    time.Time
	cancel context.CancelFunc
	scan   context.CancelFunc
}

// New prepares the application below the given config and cache folders.
func New(cfgDir, cacheDir string) *Core {
	_ = os.MkdirAll(cfgDir, 0o755)
	n := netx.New(cacheDir)
	c := &Core{Emit: func(string, any) {}, net: n, eng: drm.NewEngine(n), cfg: filepath.Join(cfgDir, "settings.json")}
	c.set.OSTBypassNotifications = true
	c.set.Background = true
	c.set.BackgroundNotification = true
	if b, err := os.ReadFile(c.cfg); err == nil {
		_ = json.Unmarshal(b, &c.set)
		// Preserve the default-on behaviour for existing installations that
		// predate this setting. An explicit false remains respected.
		var saved map[string]json.RawMessage
		if json.Unmarshal(b, &saved) == nil {
			if _, exists := saved["backgroundNotification"]; !exists {
				c.set.BackgroundNotification = true
			}

			if _, exists := saved["ostBypassNotifications"]; !exists {
    			c.set.OSTBypassNotifications = true
			}
		}
	} else {
		c.set.BackgroundNotification = true
	}
	if c.set.HubcapKey == "" {
		c.set.HubcapKey = hubcap.LoadKey()
	}
	if c.set.ApplyTool == "" {
		c.set.ApplyTool = "SteamTools"
	}
	c.loadLearned()
	c.watch = loadWatcher(watchFile(c.cfg))
	c.Notify = func(string, string) {}
	c.initSaves(filepath.Join(cfgDir, "saves"))
	return c
}

// Start does the background work of a fresh launch.
func (c *Core) Start(ctx context.Context) {
	go c.net.Prune()
	c.startSaves(ctx)
	c.startWatch(ctx)

	// Connect OST watcher notifications to the application's notification
	// handler, then start watching registered game executables.
	ost.WatcherNotify = func(title, text string) {
		if !c.Settings().OSTBypassNotifications {
			return
		}

		if c.Notify != nil {
			c.Notify(title, text)
		}
	}	
	steamRoot := local.SteamDir(c.Settings().SteamDir)
	ost.StartWatcher(ctx, steamRoot)

	go func() {
		t := time.NewTicker(3 * time.Hour)
		defer t.Stop()
		for {
			rc, cancel := context.WithTimeout(ctx, 40*time.Second)
			if _, err := c.eng.Tracker.Refresh(rc, false); err == nil {
				c.Emit("tracker", nil)
				c.sweep()
			}
			cancel()
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
		}
	}()
}

// SearchResult is a page of results. DirectID is set for an app ID or link.
type SearchResult struct {
	steam.Page
	DirectID int            `json:"directId"`
	Badges   map[int]string `json:"badges"`
}

// Search looks up the catalogue.
func (c *Core) Search(q steam.Query) (SearchResult, error) {
	if id, ok := steam.ParseAppID(q.Term); ok && (strings.ContainsAny(q.Term, "/:") || q.Start == 0 && len(strings.TrimSpace(q.Term)) >= 2) {
		// "2077" can be a title as well as an ID, so numbers still search too.
		r, err := c.search(q)
		if err != nil {
			r, err = SearchResult{Page: steam.Page{Items: []steam.Item{}}, Badges: map[int]string{}}, nil
		}
		r.DirectID = id
		return r, err
	}
	return c.search(q)
}

func (c *Core) search(q steam.Query) (SearchResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	p, err := steam.Search(ctx, c.net, q, false)
	if err != nil {
		return SearchResult{}, err
	}
	r := SearchResult{Page: p, Badges: map[int]string{}}
	for _, i := range p.Items {
		if b := c.badge(i.AppID); b != "" {
			r.Badges[i.AppID] = b
		}
	}
	return r, nil
}

// Lookup starts a DRM check. Progress arrives as "report" events and a newer
// call cancels the one before it.
func (c *Core) Lookup(appid int, force bool) {
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	c.cancel = cancel
	c.mu.Unlock()
	go func() {
		defer cancel()
		c.eng.Lookup(ctx, appid, force, c.game(appid), func(r drm.Report) {
			c.learn(r)
			c.watchReport(r)
			c.Emit("report", r)
		})
	}()
}

func (c *Core) game(appid int) *local.Game {
	for _, g := range c.installed(false) {
		if g.AppID == appid {
			g.Playtime = local.Playtime(local.SteamDir(c.Settings().SteamDir), appid)
			return &g
		}
	}
	return nil
}

func (c *Core) installed(force bool) []local.Game {
	c.mu.Lock()
	defer c.mu.Unlock()
	if force || c.games == nil || time.Since(c.gAt) > time.Minute {
		c.games, c.gAt = local.Games(local.SteamDir(c.set.SteamDir)), time.Now()
	}
	return c.games
}

// TrackerView is the Denuvo list.
type TrackerView struct {
	Items []drm.Tracked `json:"items"`
	At    string        `json:"at"`
	Live  bool          `json:"live"`
}

// DenuvoList returns the tracked games.
func (c *Core) DenuvoList() TrackerView {
	l, at, live := c.eng.Tracker.All()
	for i := range l {
		if b := c.badge(l[i].AppID); b == string(drm.Present) || b == string(drm.Removed) {
			l[i].State = drm.State(b)
		}
	}
	return TrackerView{l, at.UTC().Format(time.RFC3339), live}
}

// Library describes the local Steam installation.
type Library struct {
	SteamDir string       `json:"steamDir"`
	Games    []local.Game `json:"games"`
}

// Installed lists the installed games.
func (c *Core) Installed() Library {
	return Library{local.SteamDir(c.Settings().SteamDir), c.installed(true)}
}

// Images returns thumbnails for installed games.
func (c *Core) Images(ids []int) map[int]steam.Art {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return steam.Images(ctx, c.net, ids)
}

// ScanRow is the file check of one installed game.
type ScanRow struct {
	AppID   int      `json:"appid"`
	Verdict string   `json:"verdict"` // Verdict kind
	Title   string   `json:"title"`
	Detail  string   `json:"detail"`
	AC      []string `json:"ac"`
	Error   string   `json:"error"`
	Done    int      `json:"done"`
	Total   int      `json:"total"`
}

// ScanInstalled checks the files of all installed games, combining them with
// the built-in Denuvo list. It works offline. Results arrive as "scan" events.
func (c *Core) ScanInstalled() {
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	if c.scan != nil {
		c.scan()
	}
	c.scan = cancel
	c.mu.Unlock()
	games := c.installed(true)
	go func() {
		defer cancel()
		var wg sync.WaitGroup
		var mu sync.Mutex
		done := 0
		sem := make(chan struct{}, 3) // gentle on spinning disks
		for _, g := range games {
			if ctx.Err() != nil {
				break
			}
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				row := c.scanOne(g)
				mu.Lock()
				defer mu.Unlock()
				done++
				row.Done, row.Total = done, len(games)
				if ctx.Err() == nil {
					c.Emit("scan", row)
				}
			}()
		}
		wg.Wait()
	}()
}

func (c *Core) scanOne(g local.Game) ScanRow {
	row := ScanRow{AppID: g.AppID, AC: []string{}}
	s := drm.SourceResult{ID: drm.SrcLocal, Name: "Installed files", Status: "ok"}
	res, err := local.Scan(g.Dir)
	if err != nil {
		row.Error = err.Error()
		s.Status = "error"
	} else {
		drm.FromScan(res, &s)
	}
	all := append([]drm.SourceResult{s}, c.eng.Known(g.AppID)...)
	v := drm.Resolve(all)
	row.Verdict, row.Title, row.Detail = v.Kind, v.Title, s.Summary
	if v.Kind == "incomplete" {
		row.Title = "No DRM wrapper found"
		row.Verdict = "none"
		if err != nil {
			row.Title, row.Verdict = "Could not be read", "incomplete"
		}
	}
	for _, a := range v.AntiCheat {
		row.AC = append(row.AC, a.Tech.Name)
	}
	return row
}

// Settings returns the current settings.
func (c *Core) Settings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.set
}

// SaveSettings validates and stores settings.
func (c *Core) SaveSettings(s Settings) error {
	s.SteamDir = strings.Trim(strings.TrimSpace(s.SteamDir), `"`)
	if s.SteamDir != "" {
		if st, err := os.Stat(filepath.Join(s.SteamDir, "steamapps")); err != nil || !st.IsDir() {
			return errors.New("that folder has no steamapps folder in it. Pick the folder that contains steam.exe")
		}
	}
	if !s.Background {
		s.Startup = false
	}
	s.HubcapKey = strings.TrimSpace(s.HubcapKey)
	if s.ApplyTool == "" {
		s.ApplyTool = "SteamTools"
	}
	old := c.Settings()
	if old.HubcapKey != s.HubcapKey {
		if err := hubcap.SaveKey(s.HubcapKey); err != nil {
			return errors.New("the Hubcap key could not be saved: " + err.Error())
		}
	}
	if old.Startup != s.Startup {
		if err := saves.SetStartup(s.Startup); err != nil {
			return errors.New("starting with Windows could not be changed: " + err.Error())
		}
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	if err := os.WriteFile(c.cfg, b, 0o644); err != nil {
		return errors.New("the settings could not be saved: " + err.Error())
	}
	c.mu.Lock()
	c.set, c.games = s, nil
	c.mu.Unlock()
	return nil
}

// ClearCache forgets all downloaded data.
func (c *Core) ClearCache() { c.net.Clear() }

// SearchWiki searches PCGamingWiki by game name.
func (c *Core) SearchWiki(term string) ([]steam.WikiHit, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return steam.SearchWiki(ctx, c.net, term)
}

// LookupWiki starts a DRM check for a PCGamingWiki page. It is used for games
// that are not on Steam. Progress arrives as "report" events, same as Lookup.
func (c *Core) LookupWiki(page string) {
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	c.cancel = cancel
	c.mu.Unlock()
	go func() {
		defer cancel()
		c.eng.LookupWiki(ctx, page, func(r drm.Report) {
			c.Emit("report", r)
		})
	}()
}
