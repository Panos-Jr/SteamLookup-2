package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"steamlookup/internal/drm"
)

// A full check can know more than the Denuvo list, for example when a removal
// is hours old. What it found is kept so that the lists show the same answer.
type learned struct {
	State string `json:"state"`
	Date  string `json:"date"` // day of the check
}

func (c *Core) learnedFile() string { return filepath.Join(filepath.Dir(c.cfg), "learned.json") }

func (c *Core) loadLearned() {
	c.known = map[int]learned{}
	if b, err := os.ReadFile(c.learnedFile()); err == nil {
		_ = json.Unmarshal(b, &c.known)
	}
}

func (c *Core) learn(r drm.Report) {
	if !r.Verdict.Final || r.Verdict.Kind == "incomplete" {
		return
	}
	st := ""
	for _, f := range r.Verdict.Removed {
		if f.Tech.ID == "denuvo" {
			st = "removed"
		}
	}
	for _, f := range r.Verdict.Active {
		if f.Tech.ID == "denuvo" {
			st = "present"
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	old, had := c.known[r.AppID]
	switch {
	case st == "" || st == c.eng.Badge(r.AppID): // nothing to add to the list
		if !had {
			return
		}
		// A failed wiki request must not undo what an earlier check found.
		for _, s := range r.Sources {
			if s.Status == "error" {
				return
			}
		}
		delete(c.known, r.AppID)
	case old.State == st:
		return
	default:
		c.known[r.AppID] = learned{st, time.Now().UTC().Format("2006-01-02")}
	}
	if b, err := json.Marshal(c.known); err == nil {
		_ = os.WriteFile(c.learnedFile(), b, 0o644)
	}
}

// badge is the list label for a game. The list wins again once it has an entry
// newer than the check.
func (c *Core) badge(appid int) string {
	c.mu.Lock()
	k, ok := c.known[appid]
	c.mu.Unlock()
	if ok {
		if t, tracked := c.eng.Tracker.Get(appid); !tracked || t.Date <= k.Date {
			return k.State
		}
	}
	return c.eng.Badge(appid)
}
