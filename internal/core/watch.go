package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"steamlookup/internal/drm"
)

// Change is a game that gained or lost Denuvo.
type Change struct {
	AppID int    `json:"appid"`
	Name  string `json:"name"`
	State string `json:"state"` // present | removed
	Back  bool   `json:"back"`  // it had been removed before
	At    string `json:"at"`
}

type watchData struct {
	Items   map[int]string `json:"items"`   // watched app IDs and names
	Library bool           `json:"library"` // also watch installed games
	Seen    map[int]string `json:"seen"`    // last known state: none | present | removed
	Changes []Change       `json:"changes"` // newest first
}

type watcher struct {
	mu   sync.Mutex
	file string
	d    watchData
}

func loadWatcher(file string) *watcher {
	w := &watcher{file: file, d: watchData{Library: true}}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &w.d)
	}
	if w.d.Items == nil {
		w.d.Items = map[int]string{}
	}
	if w.d.Seen == nil {
		w.d.Seen = map[int]string{}
	}
	return w
}

// store must be called with mu held.
func (w *watcher) store() {
	if b, err := json.Marshal(w.d); err == nil {
		if t := w.file + ".tmp"; os.WriteFile(t, b, 0o644) == nil {
			_ = os.Rename(t, w.file)
		}
	}
}

// observe records a state and returns a change worth telling. The first look at
// a game is only remembered. Silence ("none") never counts as a removal.
func (w *watcher) observe(id int, name, state string) *Change {
	w.mu.Lock()
	defer w.mu.Unlock()
	old, known := w.d.Seen[id]
	if known && (old == state || state == "none") {
		return nil
	}
	w.d.Seen[id] = state
	defer w.store()
	if !known || state == "removed" && old != "present" {
		return nil
	}
	c := Change{id, name, state, old == "removed", time.Now().UTC().Format(time.RFC3339)}
	w.d.Changes = append([]Change{c}, w.d.Changes...)
	if len(w.d.Changes) > 50 {
		w.d.Changes = w.d.Changes[:50]
	}
	return &c
}

// interest lists the games to follow, with their names.
func (c *Core) interest() map[int]string {
	out := map[int]string{}
	c.watch.mu.Lock()
	for id, n := range c.watch.d.Items {
		out[id] = n
	}
	lib := c.watch.d.Library
	c.watch.mu.Unlock()
	if lib {
		for _, g := range c.installed(false) {
			out[g.AppID] = g.Name
		}
	}
	return out
}

func (c *Core) tell(ch *Change) {
	if ch == nil {
		return
	}
	t := "Denuvo has been removed from this game."
	if ch.State == "present" {
		if t = "This game now uses Denuvo."; ch.Back {
			t = "Denuvo has been added back to this game."
		}
	}
	c.Notify(ch.Name, t)
	c.Emit("watch", c.WatchView())
}

// watchReport feeds a finished check into the alerts.
func (c *Core) watchReport(r drm.Report) {
	name, ok := c.interest()[r.AppID]
	if !ok || !r.Verdict.Final || r.Verdict.Kind == "incomplete" {
		return
	}
	state := "none"
	for _, f := range r.Verdict.Removed {
		if f.Tech.ID == "denuvo" {
			state = "removed"
		}
	}
	for _, f := range r.Verdict.Active {
		if f.Tech.ID == "denuvo" {
			state = "present"
		}
	}
	// With a source missing, an old notice can look like Denuvo coming back.
	for _, s := range r.Sources {
		if state != "removed" && s.Status == "error" {
			return
		}
	}
	if r.Name != "" {
		name = r.Name
	}
	c.tell(c.watch.observe(r.AppID, name, state))
}

// sweep compares all followed games with the Denuvo list. It needs no requests.
func (c *Core) sweep() {
	for id, name := range c.interest() {
		st := c.badge(id)
		if st != "present" && st != "removed" {
			st = "none"
		}
		c.tell(c.watch.observe(id, name, st))
	}
}

// deepWatch runs full checks, which notice changes before the list does: on
// watched games, and on installed ones that have Denuvo.
func (c *Core) deepWatch(ctx context.Context) {
	c.watch.mu.Lock()
	var ids []int
	for id := range c.watch.d.Items {
		ids = append(ids, id)
	}
	c.watch.mu.Unlock()
	for id := range c.interest() {
		c.watch.mu.Lock()
		_, own := c.watch.d.Items[id]
		if !own && c.watch.d.Seen[id] == "present" {
			ids = append(ids, id)
		}
		c.watch.mu.Unlock()
	}
	sort.Ints(ids)
	for _, id := range ids {
		select {
		case <-time.After(4 * time.Second): // easy on the community sites
		case <-ctx.Done():
			return
		}
		r := c.eng.Lookup(ctx, id, false, nil, nil)
		if ctx.Err() == nil {
			c.learn(r)
			c.watchReport(r)
		}
	}
}

func (c *Core) startWatch(ctx context.Context) {
	go func() {
		wait := 20 * time.Second
		for {
			select {
			case <-time.After(wait):
				c.deepWatch(ctx)
				wait = 6 * time.Hour
			case <-ctx.Done():
				return
			}
		}
	}()
}

// WatchItem is a watched game.
type WatchItem struct {
	AppID int    `json:"appid"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// WatchView is what the interface shows about alerts.
type WatchView struct {
	Items   []WatchItem `json:"items"`
	Changes []Change    `json:"changes"`
	Library bool        `json:"library"`
}

// WatchView returns the watchlist and recent changes.
func (c *Core) WatchView() WatchView {
	c.watch.mu.Lock()
	v := WatchView{Items: []WatchItem{}, Changes: append([]Change{}, c.watch.d.Changes...), Library: c.watch.d.Library}
	for id, n := range c.watch.d.Items {
		v.Items = append(v.Items, WatchItem{AppID: id, Name: n})
	}
	c.watch.mu.Unlock()
	for i := range v.Items {
		v.Items[i].State = c.badge(v.Items[i].AppID)
	}
	sort.Slice(v.Items, func(i, j int) bool { return strings.ToLower(v.Items[i].Name) < strings.ToLower(v.Items[j].Name) })
	return v
}

// WatchSet adds a game to the watchlist or takes it off. state is what is known
// now, so that only later changes are reported.
func (c *Core) WatchSet(id int, name, state string, on bool) WatchView {
	c.watch.mu.Lock()
	if on {
		c.watch.d.Items[id] = name
		if state == "present" || state == "removed" || state == "none" {
			c.watch.d.Seen[id] = state
		}
	} else {
		delete(c.watch.d.Items, id)
	}
	c.watch.store()
	c.watch.mu.Unlock()
	return c.WatchView()
}

// WatchLibrary turns alerts for installed games on or off.
func (c *Core) WatchLibrary(on bool) WatchView {
	c.watch.mu.Lock()
	c.watch.d.Library = on
	if on { // forget old states of games that were not followed meanwhile
		for id := range c.watch.d.Seen {
			if _, ok := c.watch.d.Items[id]; !ok {
				delete(c.watch.d.Seen, id)
			}
		}
	}
	c.watch.store()
	c.watch.mu.Unlock()
	if on {
		c.sweep()
	}
	return c.WatchView()
}

func watchFile(cfg string) string { return filepath.Join(filepath.Dir(cfg), "watch.json") }
