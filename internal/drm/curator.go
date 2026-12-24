package drm

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"steamlookup/internal/netx"
	"steamlookup/internal/steam"
)

const curatorID = 26095454 // "Denuvo Games" Steam curator

//go:embed curator_seed.json
var seedJSON []byte

// Tracked is one game followed by the Denuvo curator.
type Tracked struct {
	AppID int    `json:"appid"`
	Name  string `json:"name"`
	State State  `json:"state"`
	Text  string `json:"text"`
	Date  string `json:"date"`
	URL   string `json:"url"`
	Image string `json:"image"`
}

// Tracker keeps the curator's whole list in memory, so a check is instant.
type Tracker struct {
	net  *netx.Client
	mu   sync.RWMutex
	list []Tracked
	idx  map[int]int
	at   time.Time
	live bool
}

// NewTracker starts from the snapshot built into the program.
func NewTracker(n *netx.Client) *Tracker {
	t := &Tracker{net: n}
	var s struct {
		At    string `json:"at"`
		Items []struct {
			A int
			N string
			T string
			D string
			U string
			I string
		} `json:"items"`
	}
	_ = json.Unmarshal(seedJSON, &s)
	at, _ := time.Parse("2006-01-02", s.At)
	var l []Tracked
	for _, i := range s.Items {
		if st, ok := curatorState(i.T); ok {
			l = append(l, Tracked{i.A, i.N, st, i.T, parseCuratorDate(i.D, at), i.U, i.I})
		}
	}
	t.set(l, at, false)
	return t
}

func (t *Tracker) set(l []Tracked, at time.Time, live bool) {
	idx := make(map[int]int, len(l))
	for i, x := range l {
		idx[x.AppID] = i
	}
	t.mu.Lock()
	t.list, t.idx, t.at, t.live = l, idx, at, live
	t.mu.Unlock()
}

// Get returns the entry for an app.
func (t *Tracker) Get(appid int) (Tracked, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	i, ok := t.idx[appid]
	if !ok {
		return Tracked{}, false
	}
	return t.list[i], true
}

// All returns the list, newest first, and when it was fetched.
func (t *Tracker) All() ([]Tracked, time.Time, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return append([]Tracked{}, t.list...), t.at, t.live
}

// Refresh loads the current list. On failure the previous list stays in use.
func (t *Tracker) Refresh(ctx context.Context, force bool) (netx.Meta, error) {
	var out []Tracked
	var meta netx.Meta
	for start := 0; start < 5000; {
		var raw struct {
			HTML  string `json:"results_html"`
			Total int    `json:"total_count"`
		}
		m, err := t.net.GetJSON(ctx, netx.Request{
			URL: fmt.Sprintf("https://store.steampowered.com/curator/%d/ajaxgetfilteredrecommendations/?start=%d&count=500&sort=recent", curatorID, start),
			TTL: 3 * time.Hour, Force: force}, &raw)
		if err != nil {
			return m, err
		}
		if meta.FetchedAt.IsZero() {
			meta = m
		}
		rows, seen := parseCurator(raw.HTML, m.FetchedAt)
		out = append(out, rows...)
		start += seen
		if seen == 0 || start >= raw.Total {
			break
		}
	}
	// A layout change would parse to little or nothing; keep the good list.
	if len(out) < 50 {
		return meta, errors.New("the list came back incomplete")
	}
	t.set(out, meta.FetchedAt, !meta.Stale)
	return meta, nil
}

var (
	reCurID   = regexp.MustCompile(`data-ds-appid="(\d+)"`)
	reCurName = regexp.MustCompile(`<img src="([^"]*)" alt="([^"]*)"`)
	reCurDate = regexp.MustCompile(`curator_review_date">([^<]+)<`)
	reCurText = regexp.MustCompile(`(?s)recommendation_desc">(.*?)</div>`)
	reCurURL  = regexp.MustCompile(`recommendation_readmore"><a href="([^"]+)"`)
	reUses    = regexp.MustCompile(`(?i)^\W*uses denuvo`)
	reNotUses = regexp.MustCompile(`(?i)no longer us|not using denuvo|denuvo (was|has been) removed`)
)

func curatorState(text string) (State, bool) {
	switch {
	case reUses.MatchString(text):
		return Present, true
	case reNotUses.MatchString(text):
		return Removed, true
	}
	return "", false
}

func parseCurator(h string, now time.Time) (out []Tracked, seen int) {
	for _, b := range strings.Split(h, `class="recommendation" >`)[1:] {
		seen++
		id, tx := reCurID.FindStringSubmatch(b), reCurText.FindStringSubmatch(b)
		if id == nil || tx == nil {
			continue
		}
		n, _ := strconv.Atoi(id[1])
		t := Tracked{AppID: n, Text: steam.Strip(tx[1])}
		var ok bool
		if t.State, ok = curatorState(t.Text); !ok {
			continue
		}
		if m := reCurName.FindStringSubmatch(b); m != nil {
			t.Name = html.UnescapeString(html.UnescapeString(m[2]))
			t.Image = html.UnescapeString(m[1])
		}
		if m := reCurDate.FindStringSubmatch(b); m != nil {
			t.Date = parseCuratorDate(m[1], now)
		}
		if m := reCurURL.FindStringSubmatch(b); m != nil {
			t.URL = html.UnescapeString(m[1])
		}
		out = append(out, t)
	}
	return out, seen
}

// parseCuratorDate handles "October 30" (this year) and "August 25, 2016".
func parseCuratorDate(s string, now time.Time) string {
	s = strings.TrimSpace(s)
	if t, err := time.Parse("January 2, 2006", s); err == nil {
		return t.Format("2006-01-02")
	}
	// Parse with a leap year so that February 29 is accepted.
	if t, err := time.Parse("January 2 2006", s+" 2024"); err == nil {
		d := time.Date(now.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		if d.After(now.Add(48 * time.Hour)) {
			d = d.AddDate(-1, 0, 0)
		}
		return d.Format("2006-01-02")
	}
	return ""
}

// TrackedSource presents a list entry as a source, for offline checks.
func (e *Engine) TrackedSource(t Tracked) SourceResult {
	return SourceResult{ID: SrcCurator, Name: "Denuvo tracker", Status: "ok", Summary: t.Text,
		Evidence: []Evidence{{Tech: techByID("denuvo"), State: t.State, Detail: t.Text, Date: t.Date}}}
}
