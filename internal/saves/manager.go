package saves

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	rootFolder  = "SteamLookup_Saves" // shared with the original program
	keepHistory = 20
	keepLocal   = 10
)

// Base is what both sides looked like when they last matched.
type Base struct {
	Local  string `json:"local"`
	Remote string `json:"remote"`
}

// Game is one backed-up game.
type Game struct {
	AppID    int       `json:"appid"`
	Name     string    `json:"name"`
	Paths    []Path    `json:"paths"`
	Manual   bool      `json:"manual"`       // the user chose the folder
	Auto     bool      `json:"auto"`         // back up after playing
	Download bool      `json:"autoDownload"` // fetch newer saves by itself
	Base     *Base     `json:"base,omitempty"`
	LastSync time.Time `json:"lastSync"`
	Last     string    `json:"last"`
	OldDirs  []string  `json:"oldDirs,omitempty"` // folders the original program put version.dll in
}

type config struct {
	Imported bool          `json:"imported"`
	Games    map[int]*Game `json:"games"`
	Removed  map[int]bool  `json:"removed"`
}

// States of a game.
const (
	Unknown   = "unknown"
	Checking  = "checking"
	Working   = "working"
	Synced    = "synced"
	LocalNew  = "local"
	CloudNew  = "cloud"
	Conflict  = "conflict"
	NoCloud   = "nocloud"
	NoSaves   = "nosaves"
	Playing   = "playing"
	Failed    = "error"
	SignedOut = "signedout"
)

// Status is the live state of a game.
type Status struct {
	State     string `json:"state"`
	Message   string `json:"message"`
	LocalTime string `json:"localTime"`
	LocalSize int64  `json:"localSize"`
	CloudTime string `json:"cloudTime"`
	CloudSize int64  `json:"cloudSize"`
	CloudFrom string `json:"cloudFrom"` // PC that made the backup
}

// GameView is a game with its status, for the interface.
type GameView struct {
	Game
	Status  Status `json:"status"`
	OldHook bool   `json:"oldHook"`
}

// View is everything the interface shows.
type View struct {
	SignedIn bool       `json:"signedIn"`
	Account  string     `json:"account"`
	Games    []GameView `json:"games"`
	OldHooks int        `json:"oldHooks"`
}

// Host is what the manager needs from the rest of the program.
type Host struct {
	Installed func() map[int]string // app ID to game folder
	SteamDir  func() string
	Playtime  func(appid int) int
	Wiki      func(ctx context.Context, appid int) ([]string, error)
	Changed   func()
	Notify    func(title, text string)
	Roots     func(steamDir, gameDir string) Roots
	Processes func() ([]string, error)
}

// Manager runs all save work, one transfer at a time.
type Manager struct {
	Auth  *Auth
	Drive *Drive
	host  Host
	dir   string

	op sync.Mutex // held during any transfer or check

	mu      sync.Mutex // guards the fields below
	cfg     config
	status  map[int]Status
	running map[int]bool
	account string
}

// New loads the stored state from dir.
func New(dir string, h Host) *Manager {
	_ = os.MkdirAll(dir, 0o755)
	if h.Roots == nil {
		h.Roots = SystemRoots
	}
	if h.Processes == nil {
		h.Processes = processes
	}
	m := &Manager{Auth: NewAuth(filepath.Join(dir, "google.dat")), host: h, dir: dir, status: map[int]Status{}, running: map[int]bool{}}
	m.Drive = &Drive{Base: "https://www.googleapis.com", Token: m.Auth.Token, HTTP: &http.Client{Timeout: 10 * time.Minute}, Wait: time.Second}
	if b, err := os.ReadFile(m.file()); err == nil && json.Unmarshal(b, &m.cfg) != nil {
		_ = os.WriteFile(m.file()+".damaged", b, 0o644)
		m.cfg = config{}
	}
	if l, _ := filepath.Glob(filepath.Join(dir, "tmp-*")); l != nil { // from a transfer that was cut off
		for _, f := range l {
			_ = os.Remove(f)
		}
	}
	if m.cfg.Games == nil {
		m.cfg.Games = map[int]*Game{}
	}
	if m.cfg.Removed == nil {
		m.cfg.Removed = map[int]bool{}
	}
	return m
}

func (m *Manager) file() string { return filepath.Join(m.dir, "saves.json") }

// save must be called with mu held.
func (m *Manager) save() {
	b, err := json.MarshalIndent(m.cfg, "", " ")
	if err != nil {
		return
	}
	if t := m.file() + ".tmp"; os.WriteFile(t, b, 0o644) == nil {
		_ = os.Rename(t, m.file())
	}
}

func (m *Manager) roots(appid int) Roots {
	return m.host.Roots(m.host.SteamDir(), m.host.Installed()[appid])
}

// View returns a copy of the current state.
func (m *Manager) View() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := View{SignedIn: m.Auth.SignedIn(), Account: m.account, Games: []GameView{}}
	for id, g := range m.cfg.Games {
		s, ok := m.status[id]
		if !ok {
			s.State = Unknown
		}
		if m.running[id] {
			s.State, s.Message = Playing, "Saves are backed up after you close the game."
		} else if !v.SignedIn {
			s.State, s.Message = SignedOut, ""
		}
		x := GameView{Game: *g, Status: s, OldHook: len(oldHooks(g.OldDirs)) > 0}
		if x.OldHook {
			v.OldHooks++
		}
		v.Games = append(v.Games, x)
	}
	sort.Slice(v.Games, func(i, j int) bool { return strings.ToLower(v.Games[i].Name) < strings.ToLower(v.Games[j].Name) })
	return v
}

func (m *Manager) get(id int) (Game, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.cfg.Games[id]
	if !ok {
		return Game{}, false
	}
	return *g, true
}

func (m *Manager) edit(id int, f func(*Game)) {
	m.mu.Lock()
	if g, ok := m.cfg.Games[id]; ok {
		f(g)
		m.save()
	}
	m.mu.Unlock()
	m.host.Changed()
}

func (m *Manager) set(id int, s Status) {
	m.mu.Lock()
	m.status[id] = s
	m.mu.Unlock()
	m.host.Changed()
}

// Add starts backing up a game and looks for its saves.
func (m *Manager) Add(ctx context.Context, id int, name string) error {
	m.mu.Lock()
	_, have := m.cfg.Games[id]
	if !have {
		m.cfg.Games[id] = &Game{AppID: id, Name: name, Auto: true}
		delete(m.cfg.Removed, id)
		m.save()
	}
	m.mu.Unlock()
	if have {
		return nil
	}
	m.host.Changed()
	m.op.Lock()
	defer m.op.Unlock()
	if m.Auth.SignedIn() { // another PC may know this game already
		_ = m.pull(ctx, true)
	}
	if g, _ := m.get(id); len(g.Paths) == 0 {
		if err := m.locate(ctx, id); err != nil {
			m.set(id, Status{State: NoSaves, Message: sentence(err)})
			return nil
		}
	}
	m.sync(ctx, id, "auto")
	m.push(ctx)
	return nil
}

func (m *Manager) locate(ctx context.Context, id int) error {
	r := m.roots(id)
	t, err := m.host.Wiki(ctx, id)
	p := r.FromWiki(t)
	if len(p) == 0 {
		// Games with Steam Cloud keep a copy here.
		c := `{{p|steam}}\userdata\{{p|uid}}\` + strconv.Itoa(id) + `\remote`
		if d := r.Resolve(c); d != "" {
			if _, e := os.Stat(d); e == nil {
				p = []Path{{Kind: "dir", Template: c, Path: d}}
			}
		}
	}
	if len(p) == 0 {
		if err != nil {
			return errors.New("the save folder could not be looked up. Choose it by hand")
		}
		return errors.New("no save folder is known for this game. Choose it by hand")
	}
	m.edit(id, func(g *Game) { g.Paths, g.Manual, g.Base = p, false, nil })
	return nil
}

// Remove stops backing up a game. Backups and saves stay where they are.
func (m *Manager) Remove(ctx context.Context, id int) {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	delete(m.cfg.Games, id)
	delete(m.status, id)
	m.cfg.Removed[id] = true
	m.save()
	m.mu.Unlock()
	m.host.Changed()
	m.push(ctx)
}

// SetFolder uses a folder chosen by the user; "" looks it up again.
func (m *Manager) SetFolder(ctx context.Context, id int, dir string) error {
	m.op.Lock()
	defer m.op.Unlock()
	if dir == "" {
		if err := m.locate(ctx, id); err != nil {
			return err
		}
	} else {
		r := m.roots(id)
		if r.TooBroad(dir) {
			return errors.New("that folder holds much more than this game's saves. Choose the folder inside it that belongs to the game")
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return errors.New("that folder does not exist")
		}
		m.edit(id, func(g *Game) {
			g.Paths, g.Manual, g.Base = []Path{{"dir", r.Template(dir), filepath.Clean(dir)}}, true, nil
		})
	}
	m.check(ctx, id)
	m.push(ctx)
	return nil
}

// SetAuto changes a game's switches.
func (m *Manager) SetAuto(id int, auto, download bool) {
	m.edit(id, func(g *Game) { g.Auto, g.Download = auto, download })
}

// paths returns where the saves are on this PC right now.
func (m *Manager) paths(g Game) []Path {
	r := m.roots(g.AppID)
	out := append([]Path{}, g.Paths...)
	for i, p := range out {
		if portable(p.Template) {
			if d := r.Resolve(p.Template); d != "" {
				out[i].Path = d
			}
		}
	}
	return out
}

// ---- Drive layout ------------------------------------------------------------

type meta struct {
	AppID    int     `json:"appid"`
	Hash     string  `json:"hash"` // SHA-256 of save.zip
	Content  string  `json:"content_hash"`
	Uploaded float64 `json:"uploaded_at"`
	Size     int64   `json:"size"`
	Playtime *int    `json:"playtime_minutes,omitempty"`
	Source   string  `json:"playtime_source,omitempty"`
	Device   string  `json:"device,omitempty"`
}

type remote struct {
	folder string
	zip    *File
	meta   meta
	hash   string
}

func (m *Manager) gameFolder(ctx context.Context, id int, create bool) (string, error) {
	root, err := m.Drive.Folder(ctx, rootFolder, "root", create)
	if err != nil || root == "" {
		return "", err
	}
	return m.Drive.Folder(ctx, strconv.Itoa(id), root, create)
}

func (m *Manager) temp(pattern string) (string, error) {
	f, err := os.CreateTemp(m.dir, "tmp-"+pattern)
	if err != nil {
		return "", errors.New("no temporary file could be created: " + err.Error())
	}
	return f.Name(), f.Close()
}

func (m *Manager) fetch(ctx context.Context, f *File) (string, error) {
	name, err := m.temp("down-*.zip")
	if err != nil {
		return "", err
	}
	w, err := os.Create(name)
	if err == nil {
		err = m.Drive.Download(ctx, f.ID, w)
		if e := w.Close(); err == nil {
			err = e
		}
	}
	if err == nil && f.SHA256 != "" {
		if h, e := hashFile(name); e != nil || h != f.SHA256 {
			err = errors.New("the download was damaged. Try again")
		}
	}
	if err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func (m *Manager) remote(ctx context.Context, id int) (r remote, err error) {
	if r.folder, err = m.gameFolder(ctx, id, false); err != nil || r.folder == "" {
		return r, err
	}
	if r.zip, err = m.Drive.Find(ctx, "save.zip", r.folder); err != nil || r.zip == nil {
		return r, err
	}
	mf, err := m.Drive.Find(ctx, "meta.json", r.folder)
	if err != nil {
		return r, err
	}
	if mf != nil {
		var b bytes.Buffer
		if err := m.Drive.Download(ctx, mf.ID, &b); err != nil {
			return r, err
		}
		_ = json.Unmarshal(b.Bytes(), &r.meta)
	}
	// The description only counts if it belongs to this very file. An upload
	// that was cut off in between leaves an old description behind.
	if r.meta.Content != "" && (r.zip.SHA256 == "" || r.meta.Hash == r.zip.SHA256) {
		r.hash = r.meta.Content
		return r, nil
	}
	name, err := m.fetch(ctx, r.zip)
	if err != nil {
		return r, err
	}
	defer os.Remove(name)
	r.hash, err = zipHash(name)
	r.meta = meta{Uploaded: float64(r.zip.Modified.Unix()), Size: r.zip.Size}
	return r, err
}

// decide compares both sides with what they were at the last sync. Without
// such a record it only picks a side when playtime is clear, and asks otherwise.
func decide(local Snapshot, r remote, base *Base, playtime int) string {
	switch {
	case r.zip == nil && local.Empty():
		return NoSaves
	case r.zip == nil:
		return NoCloud
	case local.Empty():
		return CloudNew // a new PC: never replace a backup with nothing
	case local.Hash == r.hash:
		return Synced
	}
	if base != nil {
		l, c := local.Hash != base.Local, r.hash != base.Remote
		switch {
		case l && c:
			return Conflict
		case c:
			return CloudNew
		case l:
			return LocalNew
		}
		return Synced
	}
	if playtime >= 0 && r.meta.Playtime != nil {
		if d := *r.meta.Playtime - playtime; d > 5 {
			return CloudNew
		} else if d < -5 {
			return LocalNew
		}
	}
	return Conflict
}

type look struct {
	g     Game
	local Snapshot
	cloud remote
	state string
}

func iso(t time.Time) string {
	if t.IsZero() || t.Unix() <= 0 {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (l look) status(msg string) Status {
	s := Status{State: l.state, Message: msg, LocalTime: iso(l.local.Newest), LocalSize: l.local.Size}
	if l.cloud.zip != nil {
		s.CloudTime, s.CloudSize, s.CloudFrom = iso(time.UnixMilli(int64(l.cloud.meta.Uploaded*1000))), l.cloud.zip.Size, l.cloud.meta.Device
	}
	return s
}

func sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	if w, _, _ := strings.Cut(s, " "); !strings.Contains(w, ".") && !strings.ContainsAny(w, `\/`) {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	return strings.TrimRight(s, ".") + "."
}

func (m *Manager) fail(id int, err error) string {
	st := Failed
	if errors.Is(err, ErrSignedOut) {
		st = SignedOut
	}
	m.mu.Lock()
	s := m.status[id]
	m.mu.Unlock()
	s.State, s.Message = st, sentence(err)
	m.set(id, s)
	return st
}

func (m *Manager) look(ctx context.Context, id int) (l look, err error) {
	g, ok := m.get(id)
	if !ok {
		return l, errors.New("this game is not being backed up")
	}
	l.g = g
	if len(g.Paths) == 0 {
		return l, errors.New("the save folder is not known. Choose it by hand")
	}
	if l.local, err = Take(m.paths(g)); err != nil {
		return l, err
	}
	if l.cloud, err = m.remote(ctx, id); err != nil {
		var de *driveError
		if errors.As(err, &de) && de.Code == 404 {
			m.Drive.Forget()
			l.cloud, err = m.remote(ctx, id)
		}
		if err != nil {
			return l, err
		}
	}
	l.state = decide(l.local, l.cloud, g.Base, m.host.Playtime(id))
	if l.state == Synced {
		m.edit(id, func(g *Game) { g.Base = &Base{l.local.Hash, l.cloud.hash} })
	}
	return l, nil
}

func (m *Manager) check(ctx context.Context, id int) string {
	m.mu.Lock()
	s := m.status[id]
	m.mu.Unlock()
	s.State, s.Message = Checking, ""
	m.set(id, s)
	l, err := m.look(ctx, id)
	if err != nil {
		return m.fail(id, err)
	}
	m.set(id, l.status(""))
	return l.state
}

// Check refreshes one game, or all with id 0.
func (m *Manager) Check(ctx context.Context, id int) {
	m.op.Lock()
	defer m.op.Unlock()
	if id != 0 {
		m.check(ctx, id)
		return
	}
	for _, g := range m.View().Games {
		if m.check(ctx, g.AppID) == SignedOut {
			return
		}
	}
}

// Sync backs up ("upload"), restores ("download") or does whichever is safe
// ("auto").
func (m *Manager) Sync(ctx context.Context, id int, dir string) {
	m.op.Lock()
	defer m.op.Unlock()
	if m.sync(ctx, id, dir) != "" {
		m.push(ctx)
	}
}

// sync returns "uploaded", "downloaded" or "".
func (m *Manager) sync(ctx context.Context, id int, dir string) string {
	m.mu.Lock()
	busy := m.running[id]
	s := m.status[id]
	m.mu.Unlock()
	if busy && dir != "upload" {
		m.host.Changed()
		return ""
	}
	s.State, s.Message = Working, ""
	m.set(id, s)
	l, err := m.look(ctx, id)
	if err != nil {
		m.fail(id, err)
		return ""
	}
	act := ""
	switch {
	case l.state == NoSaves:
	case dir == "upload" && l.state != Synced:
		act = "uploaded"
	case dir == "download" && l.state != Synced:
		act = "downloaded"
	case dir == "auto" && (l.state == LocalNew || l.state == NoCloud) && l.g.Auto:
		act = "uploaded"
	case dir == "auto" && l.state == CloudNew && l.g.Download:
		act = "downloaded"
	}
	switch {
	case act == "uploaded" && l.local.Empty():
		err, act = errors.New("there are no saves on this PC to back up"), ""
	case act == "downloaded" && l.cloud.zip == nil:
		err, act = errors.New("there is no backup on Google Drive yet"), ""
	case act == "uploaded":
		err = m.upload(ctx, &l)
	case act == "downloaded":
		err = m.download(ctx, &l, l.cloud.zip, l.cloud.hash)
	}
	if err != nil {
		m.fail(id, err)
		return ""
	}
	if act == "" {
		m.set(id, l.status(""))
		return ""
	}
	l.state = Synced
	m.edit(id, func(g *Game) { g.LastSync, g.Last = time.Now(), act })
	msg := "Backed up."
	if act == "downloaded" {
		msg = "Restored. The saves that were here before are kept in the history."
	}
	m.set(id, l.status(msg))
	return act
}

func stamp() string { return time.Now().Format("20060102_150405") }

func (m *Manager) put(ctx context.Context, name, parent, id, mime, file string) (*File, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return m.Drive.Upload(ctx, id, name, parent, mime, f, st.Size())
}

func (m *Manager) putJSON(ctx context.Context, name, parent string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	old, err := m.Drive.Find(ctx, name, parent)
	if err != nil {
		return err
	}
	id := ""
	if old != nil {
		id = old.ID
	}
	_, err = m.Drive.Upload(ctx, id, name, parent, "application/json", bytes.NewReader(b), int64(len(b)))
	return err
}

func (m *Manager) upload(ctx context.Context, l *look) error {
	tmp, err := m.temp("up-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	sum, err := l.local.WriteZip(tmp)
	if errors.Is(err, errChanged) { // the game was still writing; read again once
		time.Sleep(2 * time.Second)
		if l.local, err = Take(m.paths(l.g)); err == nil {
			sum, err = l.local.WriteZip(tmp)
		}
	}
	if err != nil {
		return err
	}
	folder, err := m.gameFolder(ctx, l.g.AppID, true)
	if err != nil {
		return err
	}
	id := ""
	if l.cloud.zip != nil {
		hist, err := m.Drive.Folder(ctx, "history", folder, true)
		if err != nil {
			return err
		}
		// Without a copy of the previous backup it must not be replaced.
		if err := m.Drive.Copy(ctx, l.cloud.zip.ID, stamp()+".zip", hist); err != nil {
			return err
		}
		id = l.cloud.zip.ID
	}
	f, err := m.put(ctx, "save.zip", folder, id, "application/zip", tmp)
	if err != nil {
		return err
	}
	if f.SHA256 != "" && f.SHA256 != sum {
		return errors.New("Google Drive stored the backup incorrectly. Try again")
	}
	dev, _ := os.Hostname()
	x := meta{AppID: l.g.AppID, Hash: sum, Content: l.local.Hash, Uploaded: float64(time.Now().UnixMilli()) / 1000, Size: f.Size, Device: dev}
	if p := m.host.Playtime(l.g.AppID); p >= 0 {
		x.Playtime, x.Source = &p, "local_vdf"
	}
	if err := m.putJSON(ctx, "meta.json", folder, x); err != nil {
		return err
	}
	l.cloud = remote{folder, f, x, l.local.Hash}
	m.edit(l.g.AppID, func(g *Game) { g.Base = &Base{l.local.Hash, l.local.Hash} })
	m.prune(ctx, folder)
	return nil
}

func (m *Manager) prune(ctx context.Context, folder string) {
	hist, err := m.Drive.Folder(ctx, "history", folder, false)
	if err != nil || hist == "" {
		return
	}
	l, err := m.Drive.List(ctx, hist)
	if err != nil {
		return
	}
	for i := keepHistory; i < len(l); i++ {
		_ = m.Drive.Delete(ctx, l[i].ID)
	}
}

// keep stores the present saves on this PC before they are replaced.
func (m *Manager) keep(l look) (string, error) {
	dir := filepath.Join(m.dir, "before restore", strconv.Itoa(l.g.AppID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", errors.New("the current saves could not be set aside: " + err.Error())
	}
	name := filepath.Join(dir, stamp()+".zip")
	for i := 2; ; i++ {
		if _, err := os.Stat(name); err != nil {
			break
		}
		name = filepath.Join(dir, fmt.Sprintf("%s-%d.zip", stamp(), i))
	}
	if _, err := l.local.WriteZip(name); err != nil {
		return "", err
	}
	if old, _ := filepath.Glob(filepath.Join(dir, "*.zip")); len(old) > keepLocal {
		sort.Strings(old)
		for _, f := range old[:len(old)-keepLocal] {
			_ = os.Remove(f)
		}
	}
	return name, nil
}

func (m *Manager) destination(g Game) func(entry) string {
	paths, r := m.paths(g), m.roots(g.AppID)
	return func(e entry) string {
		for _, p := range paths {
			if e.Template != "" && strings.EqualFold(p.Template, e.Template) || e.Path != "" && strings.EqualFold(p.Path, e.Path) {
				return p.Path
			}
		}
		if portable(e.Template) {
			if d := r.Resolve(e.Template); d != "" && !r.TooBroad(d) {
				return d
			}
		}
		// Hand-picked folders differ between PCs; with one each they match up.
		if len(paths) == 1 && e.Arc == "entry_0" {
			return paths[0].Path
		}
		return "" // an unknown absolute path from another PC is never written to
	}
}

func (m *Manager) download(ctx context.Context, l *look, f *File, remoteHash string) error {
	id := l.g.AppID
	tmp, err := m.fetch(ctx, f)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := zipHash(tmp); err != nil { // read it all once before touching anything
		return err
	}
	kept := ""
	if !l.local.Empty() {
		if kept, err = m.keep(*l); err != nil {
			return err
		}
		if hist, err := m.Drive.Folder(ctx, "history", l.cloud.folder, true); err == nil {
			_, _ = m.put(ctx, stamp()+"_local.zip", hist, "", "application/zip", kept)
		}
	}
	m.mu.Lock()
	busy := m.running[id]
	m.mu.Unlock()
	if busy {
		return errors.New("the game was started in the meantime. Close it and try again")
	}
	n, err := Unzip(tmp, m.destination(l.g))
	if err != nil {
		if n > 0 && kept != "" { // some files were already replaced: put them back
			if _, e := Unzip(kept, m.destination(l.g)); e != nil {
				return fmt.Errorf("%w. Your previous saves are in %s", err, kept)
			}
			return fmt.Errorf("%w. Your previous saves were put back", err)
		}
		return err
	}
	if l.local, err = Take(m.paths(l.g)); err != nil {
		return err
	}
	m.edit(id, func(g *Game) { g.Base = &Base{l.local.Hash, remoteHash} })
	m.prune(ctx, l.cloud.folder)
	return nil
}

// Version is one entry of the history.
type Version struct {
	ID    string `json:"id"`
	Time  string `json:"time"` // local time of the PC that made it
	Size  int64  `json:"size"`
	Local bool   `json:"local"` // saves that a restore replaced
}

// History lists earlier backups, newest first.
func (m *Manager) History(ctx context.Context, id int) ([]Version, error) {
	out := []Version{}
	folder, err := m.gameFolder(ctx, id, false)
	if err != nil || folder == "" {
		return out, err
	}
	hist, err := m.Drive.Folder(ctx, "history", folder, false)
	if err != nil || hist == "" {
		return out, err
	}
	l, err := m.Drive.List(ctx, hist)
	if err != nil {
		return out, err
	}
	for _, f := range l {
		v := Version{ID: f.ID, Size: f.Size, Time: f.Modified.Format(time.RFC3339), Local: strings.Contains(f.Name, "_local")}
		if len(f.Name) >= 15 {
			if t, err := time.Parse("20060102_150405", f.Name[:15]); err == nil {
				v.Time = t.Format("2006-01-02T15:04:05")
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// Restore brings back a version from the history and makes it the current
// backup, so other PCs get it too.
func (m *Manager) Restore(ctx context.Context, id int, file string) {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	busy, s := m.running[id], m.status[id]
	m.mu.Unlock()
	if busy {
		return
	}
	s.State, s.Message = Working, ""
	m.set(id, s)
	l, err := m.look(ctx, id)
	if err == nil {
		err = func() error {
			hist, err := m.Drive.Folder(ctx, "history", l.cloud.folder, false)
			if err != nil {
				return err
			}
			all, err := m.Drive.List(ctx, hist)
			if err != nil {
				return err
			}
			for i := range all {
				if all[i].ID == file {
					if err := m.download(ctx, &l, &all[i], l.cloud.hash); err != nil {
						return err
					}
					if l.local.Hash == l.cloud.hash {
						return nil
					}
					return m.upload(ctx, &l)
				}
			}
			return errors.New("that version is no longer in the history")
		}()
	}
	if err != nil {
		m.fail(id, err)
		return
	}
	l.state = Synced
	m.edit(id, func(g *Game) { g.LastSync, g.Last = time.Now(), "downloaded" })
	m.set(id, l.status("The earlier version is back. What was here before is kept in the history."))
	m.push(ctx)
}

// ---- The game list shared between PCs ------------------------------------------

type shared struct {
	Version int                       `json:"version"`
	Root    string                    `json:"drive_root"`
	Games   map[string]map[string]any `json:"games"`
}

func (m *Manager) readShared(ctx context.Context) (root string, s shared, err error) {
	if root, err = m.Drive.Folder(ctx, rootFolder, "root", false); err != nil || root == "" {
		return
	}
	f, err := m.Drive.Find(ctx, "games.json", root)
	if err != nil || f == nil {
		return root, s, err
	}
	var b bytes.Buffer
	if err = m.Drive.Download(ctx, f.ID, &b); err == nil {
		err = json.Unmarshal(b.Bytes(), &s)
	}
	return
}

func sharedPaths(e map[string]any) []Path {
	b, _ := json.Marshal(e["save_paths"])
	var l, out []Path
	_ = json.Unmarshal(b, &l)
	for _, p := range l {
		if portable(p.Template) {
			out = append(out, Path{p.Kind, p.Template, ""})
		}
	}
	return out
}

// pull adds games known from other PCs, and fills in save folders found there.
func (m *Manager) pull(ctx context.Context, onlyFill bool) error {
	_, s, err := m.readShared(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, e := range s.Games {
		id, _ := strconv.Atoi(k)
		p := sharedPaths(e)
		if id == 0 || len(p) == 0 || m.cfg.Removed[id] {
			continue
		}
		g, have := m.cfg.Games[id]
		if !have {
			if onlyFill {
				continue
			}
			name, _ := e["name"].(string)
			auto, _ := e["auto_download"].(bool)
			g = &Game{AppID: id, Name: name, Auto: true, Download: auto}
			m.cfg.Games[id] = g
		}
		if len(g.Paths) == 0 {
			g.Paths = p
			if r := m.roots(id); r != nil {
				for i := range g.Paths {
					g.Paths[i].Path = r.Resolve(g.Paths[i].Template)
				}
			}
		}
	}
	m.save()
	return nil
}

// push updates the shared list. Entries of other PCs are left as they are.
func (m *Manager) push(ctx context.Context) {
	if !m.Auth.SignedIn() {
		return
	}
	root, s, err := m.readShared(ctx)
	if err != nil {
		return // never overwrite a list that could not be read
	}
	if s.Games == nil {
		s = shared{2, rootFolder, map[string]map[string]any{}}
	}
	m.mu.Lock()
	for id := range m.cfg.Removed {
		delete(s.Games, strconv.Itoa(id))
	}
	for id, g := range m.cfg.Games {
		e := s.Games[strconv.Itoa(id)]
		if e == nil {
			e = map[string]any{}
		}
		var l []map[string]string
		for _, p := range g.Paths {
			if p.Template != "" {
				l = append(l, map[string]string{"kind": p.Kind, "template": p.Template})
			}
		}
		if len(l) == 0 {
			continue
		}
		e["appid"], e["name"], e["auto_download"], e["save_paths"] = id, g.Name, g.Download, l
		if !g.LastSync.IsZero() {
			e["last_sync"] = g.LastSync.Unix()
		}
		s.Games[strconv.Itoa(id)] = e
	}
	m.mu.Unlock()
	if root == "" {
		if root, err = m.Drive.Folder(ctx, rootFolder, "root", true); err != nil {
			return
		}
	}
	_ = m.putJSON(ctx, "games.json", root, s)
}

// ---- Sign-in -------------------------------------------------------------------

// SignIn connects Google Drive and brings everything up to date.
func (m *Manager) SignIn(ctx context.Context, open func(string)) error {
	if err := m.Auth.SignIn(ctx, open); err != nil {
		return err
	}
	m.Drive.Forget()
	m.host.Changed()
	return nil
}

// SignOut disconnects. Backups stay on Drive.
func (m *Manager) SignOut() {
	m.Auth.SignOut()
	m.Drive.Forget()
	m.mu.Lock()
	m.account = ""
	m.status = map[int]Status{}
	m.mu.Unlock()
	m.host.Changed()
}

// Refresh loads the shared list and syncs every game that is safe to sync.
// It also catches up on games played while this program was closed.
func (m *Manager) Refresh(ctx context.Context) {
	if !m.Auth.SignedIn() {
		return
	}
	m.op.Lock()
	defer m.op.Unlock()
	if a, err := m.Drive.Account(ctx); err == nil {
		m.mu.Lock()
		m.account = a
		m.mu.Unlock()
	}
	_ = m.pull(ctx, false)
	did := false
	for _, g := range m.View().Games {
		if ctx.Err() != nil || !m.Auth.SignedIn() {
			break
		}
		if g.Status.State != Playing {
			did = m.sync(ctx, g.AppID, "auto") != "" || did
		}
	}
	if did {
		m.push(ctx)
	}
	m.host.Changed()
}

// ---- Noticing when a game closes -------------------------------------------------

// Watch looks at the running programs every few seconds and backs a game up
// once all programs from its folder have closed.
func (m *Manager) Watch(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	hourly := time.NewTicker(time.Hour)
	defer hourly.Stop()
	gone := map[int]int{}
	for {
		for _, id := range m.poll(gone) {
			go m.afterPlay(ctx, id, 4*time.Second)
		}
		select {
		case <-tick.C:
		case <-hourly.C:
			go m.Refresh(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// poll returns the games that closed. A game counts as closed after two looks
// in a row, because launchers often hand over to a second program.
func (m *Manager) poll(gone map[int]int) (closed []int) {
	m.mu.Lock()
	n := len(m.cfg.Games)
	m.mu.Unlock()
	if n == 0 {
		return nil
	}
	procs, err := m.host.Processes()
	if err != nil {
		return nil
	}
	inst := m.host.Installed()
	changed := false
	m.mu.Lock()
	for id, g := range m.cfg.Games {
		dirs := append([]string{}, g.OldDirs...)
		if d := inst[id]; d != "" {
			dirs = append(dirs, d)
		}
		on := false
		for _, p := range procs {
			for _, d := range dirs {
				if rest, ok := under(p, d); ok && rest != "" {
					on = true
				}
			}
		}
		switch {
		case on:
			gone[id] = 0
			if !m.running[id] {
				m.running[id], changed = true, true
			}
		case m.running[id]:
			if gone[id]++; gone[id] >= 2 {
				delete(m.running, id)
				delete(gone, id)
				closed = append(closed, id)
				changed = true
			}
		}
	}
	m.mu.Unlock()
	if changed {
		m.host.Changed()
	}
	return closed
}

func (m *Manager) afterPlay(ctx context.Context, id int, wait time.Duration) {
	if !m.Auth.SignedIn() {
		return
	}
	for try := 0; try < 3; try++ { // give the game time to let go of its files
		select {
		case <-time.After(wait << try):
		case <-ctx.Done():
			return
		}
		m.op.Lock()
		act := m.sync(ctx, id, "auto")
		if act != "" {
			m.push(ctx)
		}
		m.op.Unlock()
		g, ok := m.get(id)
		if !ok {
			return
		}
		m.mu.Lock()
		s, on := m.status[id], m.running[id]
		m.mu.Unlock()
		switch {
		case on:
			return
		case act == "uploaded":
			m.host.Notify(g.Name, "Your saves are backed up.")
			return
		case s.State == Conflict:
			m.host.Notify(g.Name, "Saves changed on two PCs. Open SteamLookup to choose which to keep.")
			return
		case s.State == SignedOut:
			m.host.Notify(g.Name, "Not backed up: sign in to Google again in SteamLookup.")
			return
		case s.State != Failed:
			return
		}
		if try == 2 {
			m.host.Notify(g.Name, "Not backed up: "+s.Message)
		}
	}
}

func steamUsers(steamDir, active string) []string {
	ds, _ := os.ReadDir(filepath.Join(steamDir, "userdata"))
	type u struct {
		id string
		at time.Time
	}
	var l []u
	for _, d := range ds {
		if n, err := strconv.ParseUint(d.Name(), 10, 64); err != nil || n == 0 || !d.IsDir() {
			continue
		}
		x := u{id: d.Name()}
		if st, err := os.Stat(filepath.Join(steamDir, "userdata", d.Name(), "config", "localconfig.vdf")); err == nil {
			x.at = st.ModTime()
		}
		l = append(l, x)
	}
	sort.SliceStable(l, func(i, j int) bool {
		if (l[i].id == active) != (l[j].id == active) {
			return l[i].id == active
		}
		return l[i].at.After(l[j].at)
	})
	var out []string
	for _, x := range l {
		out = append(out, x.id)
	}
	return out
}
