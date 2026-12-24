package saves

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- a small Google Drive ----------------------------------------------------

type gfile struct {
	id, name, parent, mime string
	data                   []byte
	mod                    time.Time
}
type gdrive struct {
	mu      sync.Mutex
	files   map[string]*gfile
	uploads map[string]*gfile
	target  map[string]string
	n       int
	fail    func(r *http.Request) int // status to answer with, 0 for normal
	token   string
	srv     *httptest.Server
}

func newDrive(t *testing.T) *gdrive {
	g := &gdrive{files: map[string]*gfile{}, uploads: map[string]*gfile{}, target: map[string]string{}, token: "tok"}
	g.srv = httptest.NewServer(g)
	t.Cleanup(g.srv.Close)
	return g
}

var reEq = regexp.MustCompile(`name='([^']*)'`)
var rePar = regexp.MustCompile(`'([^']*)' in parents`)

func (g *gdrive) out(w http.ResponseWriter, f *gfile) {
	s := sha256.Sum256(f.data)
	_ = json.NewEncoder(w).Encode(map[string]any{"id": f.id, "name": f.name, "size": fmt.Sprint(len(f.data)), "modifiedTime": f.mod.Format(time.RFC3339), "sha256Checksum": hex.EncodeToString(s[:])})
}

func (g *gdrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if g.fail != nil {
		if c := g.fail(r); c != 0 {
			w.WriteHeader(c)
			return
		}
	}
	if r.Header.Get("Authorization") != "Bearer "+g.token {
		w.WriteHeader(401)
		return
	}
	var in struct {
		Name, MimeType string
		Parents        []string
	}
	id := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/upload"), "/drive/v3/files")
	id = strings.Trim(id, "/")
	mk := func() *gfile {
		_ = json.Unmarshal(body, &in)
		g.n++
		f := &gfile{id: fmt.Sprint("id", g.n), name: in.Name, mime: in.MimeType, mod: time.Now()}
		if len(in.Parents) > 0 {
			f.parent = in.Parents[0]
		}
		return f
	}
	switch {
	case r.URL.Path == "/drive/v3/about":
		io.WriteString(w, `{"user":{"emailAddress":"me@example.com"}}`)
	case strings.HasPrefix(r.URL.Path, "/up/"):
		f := g.uploads[r.URL.Path]
		var a, b, total int
		if _, err := fmt.Sscanf(r.Header.Get("Content-Range"), "bytes %d-%d/%d", &a, &b, &total); err != nil || a != len(f.data) || b-a+1 != len(body) {
			w.WriteHeader(400)
			return
		}
		if f.data = append(f.data, body...); len(f.data) < total {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(f.data)-1))
			w.WriteHeader(308)
			return
		}
		if t := g.target[r.URL.Path]; t != "" {
			g.files[t].data, g.files[t].mod = f.data, time.Now()
			f = g.files[t]
		} else {
			g.files[f.id] = f
		}
		g.out(w, f)
	case strings.HasPrefix(r.URL.Path, "/upload/"):
		f := mk()
		p := "/up/" + f.id
		g.uploads[p], g.target[p] = f, id
		w.Header().Set("Location", g.srv.URL+p)
	case r.Method == "GET" && id == "":
		q := r.URL.Query().Get("q")
		var l []*gfile
		for _, f := range g.files {
			if m := reEq.FindStringSubmatch(q); m != nil && m[1] != f.name {
				continue
			}
			if m := rePar.FindStringSubmatch(q); m != nil && m[1] != f.parent {
				continue
			}
			if (f.mime == folderMIME) != strings.Contains(q, "mimeType='") {
				continue
			}
			l = append(l, f)
		}
		sort.Slice(l, func(i, j int) bool { return l[i].name > l[j].name })
		io.WriteString(w, `{"files":[`)
		for i, f := range l {
			if i > 0 {
				io.WriteString(w, ",")
			}
			g.out(w, f)
		}
		io.WriteString(w, "]}")
	case r.Method == "POST" && strings.HasSuffix(id, "/copy"):
		f := mk()
		f.data = append([]byte{}, g.files[strings.TrimSuffix(id, "/copy")].data...)
		g.files[f.id] = f
		g.out(w, f)
	case r.Method == "POST":
		f := mk()
		g.files[f.id] = f
		g.out(w, f)
	case g.files[id] == nil:
		w.WriteHeader(404)
	case r.Method == "DELETE":
		delete(g.files, id)
		w.WriteHeader(204)
	default:
		_, _ = w.Write(g.files[id].data)
	}
}

func (g *gdrive) named(name string) (l []*gfile) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, f := range g.files {
		if strings.HasSuffix(f.name, name) {
			l = append(l, f)
		}
	}
	return
}

// ---- a PC ----------------------------------------------------------------------

type pc struct {
	*Manager
	home  string
	play  int
	procs []string
	notes []string
	wiki  []string
}

var bg = context.Background()

func newPC(t *testing.T, g *gdrive) *pc {
	p := &pc{home: t.TempDir(), play: -1, wiki: []string{`{{p|appdata}}\Game\Saves`}}
	p.Manager = p.open(t, g)
	return p
}

func (p *pc) open(t *testing.T, g *gdrive) *Manager {
	m := New(filepath.Join(p.home, "cfg"), Host{
		Installed: func() map[int]string { return map[int]string{7: filepath.Join(p.home, "games", "Seven")} },
		SteamDir:  func() string { return filepath.Join(p.home, "steam") },
		Playtime:  func(int) int { return p.play },
		Wiki:      func(context.Context, int) ([]string, error) { return p.wiki, nil },
		Changed:   func() {},
		Notify:    func(a, b string) { p.notes = append(p.notes, a+": "+b) },
		Processes: func() ([]string, error) { return p.procs, nil },
		Roots: func(s, d string) Roots {
			return Roots{"steam": {s}, "game": {d}, "userprofile": {p.home}, "appdata": {filepath.Join(p.home, "AppData", "Roaming")}, "uid": steamUsers(s, "")}
		},
	})
	_ = m.Auth.store("refresh")
	m.Drive.Base, m.Drive.Wait = g.srv.URL, time.Millisecond
	m.Drive.Token = func(context.Context, bool) (string, error) { return "tok", nil }
	return m
}

func (p *pc) dir() string { return filepath.Join(p.home, "AppData", "Roaming", "Game", "Saves") }
func (p *pc) write(t *testing.T, name, text string) {
	t.Helper()
	f := filepath.Join(p.dir(), name)
	_ = os.MkdirAll(filepath.Dir(f), 0o755)
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
func (p *pc) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(p.dir(), name))
	return string(b)
}
func (p *pc) state(t *testing.T, want string) {
	t.Helper()
	if s := p.View().Games[0].Status; s.State != want {
		t.Fatalf("state %s (%s), want %s", s.State, s.Message, want)
	}
}

func TestTwoPCs(t *testing.T) {
	g := newDrive(t)
	a := newPC(t, g)
	a.write(t, "slot1.sav", "one")
	a.write(t, "sub/slot2.sav", "two")
	if err := a.Add(bg, 7, "Seven"); err != nil {
		t.Fatal(err)
	}
	a.state(t, Synced)

	// A fresh PC learns about the game and is offered the backup, untouched.
	b := newPC(t, g)
	b.Refresh(bg)
	b.state(t, CloudNew)
	if b.read("slot1.sav") != "" {
		t.Fatal("restored without being asked")
	}
	b.Sync(bg, 7, "download")
	b.state(t, Synced)
	if b.read("slot1.sav") != "one" || b.read("sub/slot2.sav") != "two" {
		t.Fatal("restore incomplete")
	}

	// B plays, A picks it up by itself once allowed.
	b.write(t, "slot1.sav", "one+")
	b.Sync(bg, 7, "auto")
	b.state(t, Synced)
	a.Sync(bg, 7, "auto")
	a.state(t, CloudNew)
	a.SetAuto(7, true, true)
	a.Sync(bg, 7, "auto")
	a.state(t, Synced)
	if a.read("slot1.sav") != "one+" {
		t.Fatal("newer save not fetched")
	}

	// Both play: nothing is overwritten until the user decides.
	a.write(t, "slot1.sav", "from A")
	b.write(t, "slot1.sav", "from B")
	a.Sync(bg, 7, "auto")
	b.SetAuto(7, true, true)
	b.Sync(bg, 7, "auto")
	b.state(t, Conflict)
	if b.read("slot1.sav") != "from B" {
		t.Fatal("conflict overwrote local saves")
	}
	b.Sync(bg, 7, "download")
	b.state(t, Synced)
	if b.read("slot1.sav") != "from A" {
		t.Fatal("chosen side not applied")
	}
	// What the restore replaced is in the history and can come back.
	h, err := b.History(bg, 7)
	if err != nil || len(h) < 3 {
		t.Fatal(h, err)
	}
	id := ""
	for _, v := range h {
		f := filepath.Join(t.TempDir(), "h.zip")
		_ = os.WriteFile(f, g.files[v.ID].data, 0o644)
		d := t.TempDir()
		_, _ = Unzip(f, func(entry) string { return d })
		if x, _ := os.ReadFile(filepath.Join(d, "slot1.sav")); v.Local && string(x) == "from B" {
			id = v.ID
		}
	}
	b.Restore(bg, 7, id)
	b.state(t, Synced)
	if b.read("slot1.sav") != "from B" {
		t.Fatal("history restore failed:", b.read("slot1.sav"))
	}
	a.Sync(bg, 7, "auto")
	if a.read("slot1.sav") != "from B" {
		t.Fatal("other PC did not get the restored version")
	}
	if k, _ := filepath.Glob(filepath.Join(b.home, "cfg", "before restore", "7", "*.zip")); len(k) == 0 {
		t.Fatal("no local safety copy")
	}
}

func TestNeverReplaceBackupWithNothing(t *testing.T) {
	g := newDrive(t)
	a := newPC(t, g)
	a.write(t, "s", "x")
	_ = a.Add(bg, 7, "Seven")
	_ = os.RemoveAll(a.dir())
	a.Sync(bg, 7, "auto")
	a.state(t, CloudNew)
	a.Sync(bg, 7, "upload")
	a.state(t, Failed)
	if n := g.named("save.zip"); len(n) != 1 || len(n[0].data) < 50 {
		t.Fatal("backup harmed")
	}
}

func TestInterruptedUpload(t *testing.T) {
	g := newDrive(t)
	a := newPC(t, g)
	a.write(t, "s", "1")
	_ = a.Add(bg, 7, "Seven")
	// The connection dies after save.zip but before its description.
	zips := 0
	g.fail = func(r *http.Request) int {
		if strings.HasPrefix(r.URL.Path, "/up/") {
			if zips++; zips > 1 {
				return 500
			}
		}
		return 0
	}
	a.write(t, "s", "2")
	a.Sync(bg, 7, "auto")
	a.state(t, Failed)
	g.fail = nil
	b := newPC(t, g)
	b.Refresh(bg)
	b.Sync(bg, 7, "download")
	b.state(t, Synced)
	if b.read("s") != "2" {
		t.Fatal("got", b.read("s"))
	}
	a.Sync(bg, 7, "auto")
	a.state(t, Synced)
}

func TestFailuresLeaveSavesAlone(t *testing.T) {
	g := newDrive(t)
	a, b := newPC(t, g), newPC(t, g)
	a.write(t, "s", "good")
	_ = a.Add(bg, 7, "Seven")
	b.write(t, "s", "mine")
	b.Refresh(bg)
	b.state(t, Conflict) // first contact without a record: ask

	z := g.named("save.zip")[0]
	good := z.data
	z.data = append([]byte{}, good[:len(good)/2]...)
	b.Sync(bg, 7, "download")
	b.state(t, Failed)
	if b.read("s") != "mine" {
		t.Fatal("damaged backup touched local saves")
	}
	z.data = good

	// Without a history copy the old backup must survive.
	g.fail = func(r *http.Request) int {
		if strings.HasSuffix(r.URL.Path, "/copy") {
			return 403
		}
		return 0
	}
	b.Sync(bg, 7, "upload")
	b.state(t, Failed)
	if !bytes.Equal(z.data, good) {
		t.Fatal("backup replaced without a history copy")
	}
	g.fail = nil

	// Temporary server errors are retried.
	n := 0
	g.fail = func(r *http.Request) int {
		if n++; n%3 == 1 {
			return 503
		}
		return 0
	}
	b.Sync(bg, 7, "upload")
	b.state(t, Synced)
}

func TestBigSaveInPieces(t *testing.T) {
	g := newDrive(t)
	a, b := newPC(t, g), newPC(t, g)
	big := make([]byte, 19<<20)
	x := uint32(1)
	for i := range big { // does not compress
		x = x*1664525 + 1013904223
		big[i] = byte(x >> 24)
	}
	a.write(t, "big", string(big))
	_ = a.Add(bg, 7, "Seven")
	a.state(t, Synced)
	b.Refresh(bg)
	b.Sync(bg, 7, "download")
	if b.read("big") != string(big) {
		t.Fatal("content differs")
	}
}

func TestPlaying(t *testing.T) {
	g := newDrive(t)
	a := newPC(t, g)
	a.write(t, "s", "1")
	_ = a.Add(bg, 7, "Seven")
	gone := map[int]int{}
	exe := filepath.Join(a.home, "games", "Seven", "bin", "game.exe")
	a.procs = []string{filepath.Join(a.home, "games", "Seventh", "x.exe")}
	if a.poll(gone); a.running[7] {
		t.Fatal("a neighbouring folder counted")
	}
	a.procs = []string{exe}
	a.poll(gone)
	a.state(t, Playing)
	a.write(t, "s", "2")
	a.Sync(bg, 7, "download")
	a.procs = nil
	if len(a.poll(gone)) != 0 {
		t.Fatal("closed too early")
	}
	a.procs = []string{exe} // launcher handed over
	a.poll(gone)
	a.procs = nil
	a.poll(gone)
	if c := a.poll(gone); len(c) != 1 {
		t.Fatal("close not noticed")
	}
	a.afterPlay(bg, 7, time.Millisecond)
	a.state(t, Synced)
	if len(a.notes) != 1 || !strings.Contains(a.notes[0], "backed up") {
		t.Fatal(a.notes)
	}
}

func TestHistoryIsPruned(t *testing.T) {
	g := newDrive(t)
	a := newPC(t, g)
	a.write(t, "s", "0")
	_ = a.Add(bg, 7, "Seven")
	for i := 1; i < 26; i++ {
		a.write(t, "s", fmt.Sprint(i))
		a.Sync(bg, 7, "auto")
	}
	if h, _ := a.History(bg, 7); len(h) != keepHistory {
		t.Fatal(len(h))
	}
}

func TestUnzipIsSafe(t *testing.T) {
	for _, evil := range []string{"entry_0/../../evil", `entry_0\..\..\evil`, "entry_0//etc/x"} {
		d := t.TempDir()
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, _ := z.Create(evil)
		io.WriteString(w, "x")
		w, _ = z.Create(descriptorName)
		io.WriteString(w, `{"entries":[{"arcname":"entry_0","kind":"dir"}]}`)
		_ = z.Close()
		f := filepath.Join(d, "a.zip")
		_ = os.WriteFile(f, b.Bytes(), 0o644)
		_, err := Unzip(f, func(entry) string { return filepath.Join(d, "in", "deep") })
		if _, e := os.Stat(filepath.Join(d, "evil")); e == nil || err == nil {
			t.Errorf("%q: %v", evil, err)
		}
	}
}

func TestPaths(t *testing.T) {
	h := t.TempDir()
	r := Roots{"userprofile": {h}, "documents": {filepath.Join(h, "OneDrive", "Documents")}, "appdata": {filepath.Join(h, "AppData", "Roaming")},
		"steam": {filepath.Join(h, "steam")}, "game": {filepath.Join(h, "g")}, "uid": {"11", "22"}}
	mk := func(s string) string {
		p := filepath.Join(h, filepath.FromSlash(s))
		_ = os.MkdirAll(p, 0o755)
		return p
	}
	moved := mk("OneDrive/Documents/My Games/X")
	if g := r.Resolve(`{{p|userprofile}}\Documents\My Games\X`); g != moved {
		t.Error("moved Documents folder not followed:", g)
	}
	if g := r.Template(moved); g != `{{p|userprofile}}\Documents\My Games\X` {
		t.Error(g)
	}
	u := mk("steam/userdata/22/7/remote")
	if g := r.Resolve(`{{P|steam}}\userdata\{{P|uid}}\7\remote`); g != u {
		t.Error(g)
	}
	if g := r.Template(u); g != `{{p|steam}}\userdata\{{p|uid}}\7\remote` {
		t.Error(g)
	}
	for _, s := range []string{".", "OneDrive/Documents", "OneDrive/Documents/My Games", "AppData", "AppData/Roaming", "g", "steam/userdata"} {
		if !r.TooBroad(filepath.Join(h, filepath.FromSlash(s))) {
			t.Error("accepted", s)
		}
	}
	if r.TooBroad(moved) || r.TooBroad(filepath.Join(h, "g", "saves")) {
		t.Error("refused a proper save folder")
	}
	mk("g/saves")
	p := r.FromWiki([]string{`{{p|hkcu}}\Software\X`, `{{p|game}}`, `{{p|game}}\saves\*.sav`, `{{p|appdata}}\Nope`})
	if len(p) != 1 || p[0].Path != filepath.Join(h, "g", "saves") {
		t.Error(p)
	}
}

// The archive and the hash below were produced by the original Python code.
func TestReadsOriginalFormat(t *testing.T) {
	f := filepath.Join("testdata", "original.zip")
	b, err := os.ReadFile(filepath.Join("testdata", "original.hash"))
	if err != nil {
		t.Skip("no sample")
	}
	want := strings.TrimSpace(string(b))
	if got, err := zipHash(f); err != nil || got != want {
		t.Fatalf("zip hash %s want %s (%v)", got, want, err)
	}
	h := t.TempDir()
	r := Roots{"appdata": {h}}
	d := r.Resolve(`{{p|appdata}}\Game\Saves`)
	if _, err := Unzip(f, func(e entry) string { return r.Resolve(e.Template) }); err != nil {
		t.Fatal(err)
	}
	s, err := Take([]Path{{"dir", "", d}})
	if err != nil || s.Hash != want {
		t.Fatalf("local hash %s want %s (%v)", s.Hash, want, err)
	}
}

func TestImport(t *testing.T) {
	g := newDrive(t)
	a := newPC(t, g)
	old := filepath.Join(a.home, "old")
	gd := filepath.Join(a.home, "games", "Seven")
	own := filepath.Join(a.home, "other")
	for _, d := range []string{old, gd, own} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(gd, "version.dll"), []byte(`MZ..%s\SteamLookup\save_gd.exe..`), 0o644)
	_ = os.WriteFile(filepath.Join(own, "version.dll"), []byte(`MZ a mod loader`), 0o644)
	man := map[string]any{"games": map[string]any{"7": map[string]any{"name": "Seven", "auto_download": true, "last_sync": 1700000000.5,
		"deployed_dirs": []string{gd, own}, "save_paths": []map[string]string{{"kind": "dir", "template": `{{p|appdata}}\Game\Saves`, "path": `C:\wrong`}}}}}
	b, _ := json.Marshal(man)
	_ = os.WriteFile(filepath.Join(old, "save_gd_manifest.json"), b, 0o644)
	_ = os.WriteFile(filepath.Join(old, "save_gd_sync_state.json"), []byte(`{"7":{"local":"aa","remote":"bb"}}`), 0o644)
	a.Import(old)
	v := a.View()
	if len(v.Games) != 1 || v.OldHooks != 1 || !v.Games[0].Download || v.Games[0].Paths[0].Path != a.dir() || v.Games[0].Base == nil {
		t.Fatalf("%+v", v)
	}
	if n, f := a.Cleanup(); n != 1 || len(f) != 0 {
		t.Fatal(n, f)
	}
	if _, err := os.Stat(filepath.Join(own, "version.dll")); err != nil {
		t.Fatal("deleted a file that is not ours")
	}
}

func TestSignIn(t *testing.T) {
	var form url.Values
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			io.WriteString(w, `{"access_token":"A","refresh_token":"R","expires_in":3600,"scope":"`+scope+`"}`)
		default:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid_grant"}`)
		}
	}))
	defer tok.Close()
	file := filepath.Join(t.TempDir(), "g")
	a := NewAuth(file)
	a.TokenURL = tok.URL
	err := a.SignIn(bg, func(u string) {
		q, _ := url.Parse(u)
		v := q.Query()
		go func() {
			if r, err := http.Get(v.Get("redirect_uri") + "?code=evil&state=guess"); err == nil && r.StatusCode != 404 {
				t.Error("accepted a wrong state")
			}
			_, _ = http.Get(v.Get("redirect_uri") + "?code=C&state=" + v.Get("state"))
		}()
	})
	if err != nil || form.Get("code") != "C" || form.Get("code_verifier") == "" {
		t.Fatal(err, form)
	}
	if b := NewAuth(file); !b.SignedIn() {
		t.Fatal("sign-in not kept")
	}
	if _, err := a.Token(bg, true); err != ErrSignedOut || a.SignedIn() {
		t.Fatal("a revoked sign-in must be noticed:", err)
	}
}
