package core

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"steamlookup/internal/local"
	"steamlookup/internal/saves"
)

func (c *Core) initSaves(dir string) {
	var mu sync.Mutex
	pending := false
	c.Saves = saves.New(dir, saves.Host{
		Installed: func() map[int]string {
			m := map[int]string{}
			for _, g := range c.installed(false) {
				m[g.AppID] = g.Dir
			}
			return m
		},
		SteamDir: func() string { return local.SteamDir(c.Settings().SteamDir) },
		Playtime: func(id int) int { return local.Playtime(local.SteamDir(c.Settings().SteamDir), id) },
		Wiki:     c.eng.SaveLocations,
		Notify:   func(a, b string) { c.Notify(a, b) },
		Changed: func() { // many changes can come at once; tell the window once
			mu.Lock()
			defer mu.Unlock()
			if pending {
				return
			}
			pending = true
			time.AfterFunc(60*time.Millisecond, func() {
				mu.Lock()
				pending = false
				mu.Unlock()
				c.Emit("saves", c.Saves.View())
			})
		},
	})
}

func (c *Core) startSaves(ctx context.Context) {
	go func() {
		if l := os.Getenv("LOCALAPPDATA"); l != "" {
			c.Saves.Import(filepath.Join(l, "SteamLookup"))
		}
		go c.Saves.Watch(ctx)
		c.Saves.Refresh(ctx)
	}()
}

func long() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Minute)
}

func run(f func(context.Context)) {
	go func() {
		ctx, cancel := long()
		defer cancel()
		f(ctx)
	}()
}

// SaveAdd starts backing up an installed game.
func (c *Core) SaveAdd(id int) {
	name := ""
	if g := c.game(id); g != nil {
		name = g.Name
	}
	run(func(ctx context.Context) { _ = c.Saves.Add(ctx, id, name) })
}

// SaveRemove stops backing up a game.
func (c *Core) SaveRemove(id int) { run(func(ctx context.Context) { c.Saves.Remove(ctx, id) }) }

// SaveCheck compares a game with its backup; 0 checks all.
func (c *Core) SaveCheck(id int) { run(func(ctx context.Context) { c.Saves.Check(ctx, id) }) }

// SaveSync backs up ("upload") or restores ("download").
func (c *Core) SaveSync(id int, dir string) {
	run(func(ctx context.Context) { c.Saves.Sync(ctx, id, dir) })
}

// SaveRestore brings back a version from the history.
func (c *Core) SaveRestore(id int, file string) {
	run(func(ctx context.Context) { c.Saves.Restore(ctx, id, file) })
}

// SaveHistory lists earlier backups.
func (c *Core) SaveHistory(id int) ([]saves.Version, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return c.Saves.History(ctx, id)
}

// SaveFolder sets the save folder; "" looks it up again.
func (c *Core) SaveFolder(id int, dir string) error {
	ctx, cancel := long()
	defer cancel()
	return c.Saves.SetFolder(ctx, id, dir)
}

// SaveSignIn connects Google Drive.
func (c *Core) SaveSignIn(open func(string)) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := c.Saves.SignIn(ctx, open); err != nil {
		return err
	}
	run(c.Saves.Refresh)
	return nil
}

// SaveCleanup removes the original program's leftovers.
func (c *Core) SaveCleanup() map[string]any {
	n, f := c.Saves.Cleanup()
	return map[string]any{"removed": n, "failed": f}
}
