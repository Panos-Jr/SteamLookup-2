package saves

import (
	"archive/zip"
	"compress/flate"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	descriptorName = "_entries.json"
	maxBytes       = 4 << 30
	maxFiles       = 50000
)

type saveFile struct {
	arc  string // name inside the archive, with forward slashes
	path string
	size int64
	mod  time.Time
	sum  string
}

// Snapshot is the state of a game's saves on this PC.
type Snapshot struct {
	files  []saveFile
	paths  []Path
	Hash   string
	Size   int64
	Newest time.Time
}

// Empty reports that there is nothing to back up.
func (s Snapshot) Empty() bool { return len(s.files) == 0 }

type pair struct{ name, sum string }

// combine gives the same value as the original program for the same files.
func combine(l []pair) string {
	sort.Slice(l, func(i, j int) bool { return l[i].name < l[j].name })
	h := sha256.New()
	for _, p := range l {
		io.WriteString(h, p.name+"\x00"+p.sum+"\n")
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Take reads the current saves. One unreadable file fails the whole snapshot:
// a backup that silently misses a file is worse than none.
func Take(paths []Path) (Snapshot, error) {
	s := Snapshot{paths: paths}
	add := func(p, arc string) error {
		st, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("%s could not be read", filepath.Base(p))
		}
		if st.IsDir() || strings.HasPrefix(filepath.Base(p), tmpPrefix) {
			return nil
		}
		if s.Size += st.Size(); s.Size > maxBytes || len(s.files) >= maxFiles {
			return errors.New("the save folder is too large. Choose the folder that only holds the saves")
		}
		s.files = append(s.files, saveFile{arc: arc, path: p, size: st.Size(), mod: st.ModTime()})
		if st.ModTime().After(s.Newest) {
			s.Newest = st.ModTime()
		}
		return nil
	}
	for i, p := range paths {
		st, err := os.Stat(p.Path)
		if errors.Is(err, fs.ErrNotExist) || p.Path == "" {
			continue
		}
		if err != nil {
			return s, fmt.Errorf("%s could not be read", p.Path)
		}
		arc := "entry_" + strconv.Itoa(i)
		if !st.IsDir() {
			if err := add(p.Path, arc); err != nil {
				return s, err
			}
			continue
		}
		err = filepath.WalkDir(p.Path, func(f string, d fs.DirEntry, err error) error {
			if err != nil {
				return fmt.Errorf("%s could not be read", f)
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(p.Path, f)
			if err != nil {
				return err
			}
			return add(f, arc+"/"+filepath.ToSlash(rel))
		})
		if err != nil {
			return s, err
		}
	}
	var l []pair
	for i := range s.files {
		sum, err := hashFile(s.files[i].path)
		if err != nil {
			return s, fmt.Errorf("%s is in use by another program", filepath.Base(s.files[i].path))
		}
		s.files[i].sum = sum
		l = append(l, pair{s.files[i].arc, sum})
	}
	s.Hash = combine(l)
	return s, nil
}

type entry struct {
	Arc      string `json:"arcname"`
	Kind     string `json:"kind"`
	Template string `json:"template"`
	Path     string `json:"path"`
}

type descriptor struct {
	Version  int     `json:"version"`
	Captured float64 `json:"captured_at"`
	Entries  []entry `json:"entries"`
}

var errChanged = errors.New("the saves changed while they were being read")

// WriteZip stores the snapshot in a file and returns that file's SHA-256.
func (s Snapshot) WriteZip(name string) (sum string, err error) {
	f, err := os.Create(name)
	if err != nil {
		return "", err
	}
	defer func() {
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = os.Remove(name)
		}
	}()
	whole := sha256.New()
	z := zip.NewWriter(io.MultiWriter(f, whole))
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestSpeed) })
	d := descriptor{Version: 1, Captured: float64(time.Now().UnixMilli()) / 1000}
	used := map[string]bool{}
	for _, x := range s.files {
		root, _, _ := strings.Cut(x.arc, "/")
		if !used[root] {
			used[root] = true
			i, _ := strconv.Atoi(strings.TrimPrefix(root, "entry_"))
			p := s.paths[i]
			kind := "dir"
			if root == x.arc {
				kind = "file"
			}
			d.Entries = append(d.Entries, entry{root, kind, p.Template, p.Path})
		}
		if err := func() error {
			in, err := os.Open(x.path)
			if err != nil {
				return fmt.Errorf("%s is in use by another program", filepath.Base(x.path))
			}
			defer in.Close()
			w, err := z.CreateHeader(&zip.FileHeader{Name: x.arc, Method: zip.Deflate, Modified: x.mod})
			if err != nil {
				return err
			}
			h := sha256.New()
			if _, err := io.Copy(io.MultiWriter(w, h), in); err != nil {
				return err
			}
			if hex.EncodeToString(h.Sum(nil)) != x.sum {
				return errChanged
			}
			return nil
		}(); err != nil {
			return "", err
		}
	}
	w, err := z.CreateHeader(&zip.FileHeader{Name: descriptorName, Method: zip.Deflate, Modified: time.Now()})
	if err != nil {
		return "", err
	}
	if err = json.NewEncoder(w).Encode(d); err != nil {
		return "", err
	}
	if err = z.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(whole.Sum(nil)), nil
}

func arcName(f *zip.File) string { return strings.ReplaceAll(f.Name, `\`, "/") }

// zipHash computes the content hash of an archive, checking every file in it.
func zipHash(name string) (string, error) {
	z, err := zip.OpenReader(name)
	if err != nil {
		return "", errors.New("the backup is damaged")
	}
	defer z.Close()
	var l []pair
	for _, f := range z.File {
		n := arcName(f)
		if strings.HasSuffix(n, "/") || n == descriptorName {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return "", errors.New("the backup is damaged")
		}
		h := sha256.New()
		_, err = io.Copy(h, io.LimitReader(r, maxBytes))
		r.Close()
		if err != nil {
			return "", errors.New("the backup is damaged")
		}
		l = append(l, pair{n, hex.EncodeToString(h.Sum(nil))})
	}
	return combine(l), nil
}

const tmpPrefix = ".steamlookup-"

// Unzip puts an archive's files back. All files are written next to their
// targets first and only then moved into place, so a full disk or a damaged
// archive changes nothing.
func Unzip(name string, dest func(entry) string) (files int, err error) {
	z, err := zip.OpenReader(name)
	if err != nil {
		return 0, errors.New("the backup is damaged")
	}
	defer z.Close()
	var d descriptor
	for _, f := range z.File {
		if arcName(f) == descriptorName {
			r, err := f.Open()
			if err != nil {
				return 0, errors.New("the backup is damaged")
			}
			err = json.NewDecoder(io.LimitReader(r, 4<<20)).Decode(&d)
			r.Close()
			if err != nil {
				return 0, errors.New("the backup is damaged")
			}
		}
	}
	if len(d.Entries) == 0 {
		return 0, errors.New("the backup does not say where its files belong")
	}
	roots := map[string]entry{}
	targets := map[string]string{}
	for _, e := range d.Entries {
		if t := dest(e); t != "" {
			roots[e.Arc], targets[e.Arc] = e, t
		}
	}
	if len(roots) == 0 {
		return 0, errors.New("the save folder on this PC is not known yet. Choose it first")
	}
	type move struct {
		tmp, to string
		mod     time.Time
	}
	var todo []move
	defer func() {
		for _, m := range todo {
			if m.tmp != "" {
				_ = os.Remove(m.tmp)
			}
		}
	}()
	var total int64
	for _, f := range z.File {
		n := arcName(f)
		if strings.HasSuffix(n, "/") || n == descriptorName {
			continue
		}
		root, rel, nested := strings.Cut(n, "/")
		e, ok := roots[root]
		if !ok {
			continue
		}
		to := targets[root]
		if nested {
			if e.Kind == "file" || !filepath.IsLocal(filepath.FromSlash(rel)) {
				return 0, errors.New("the backup contains an unsafe file name")
			}
			to = filepath.Join(to, filepath.FromSlash(rel))
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return 0, fmt.Errorf("the folder %s could not be created", filepath.Dir(to))
		}
		t, err := os.CreateTemp(filepath.Dir(to), tmpPrefix+"*")
		if err != nil {
			return 0, fmt.Errorf("cannot write to %s", filepath.Dir(to))
		}
		m := move{t.Name(), to, f.Modified}
		if len(f.Extra) == 0 { // old archives hold local time without a zone
			y := f.Modified
			m.mod = time.Date(y.Year(), y.Month(), y.Day(), y.Hour(), y.Minute(), y.Second(), 0, time.Local)
		}
		todo = append(todo, m)
		r, err := f.Open()
		if err == nil {
			var c int64
			c, err = io.Copy(t, io.LimitReader(r, maxBytes-total+1))
			total += c
			r.Close()
		}
		if e := t.Close(); err == nil {
			err = e
		}
		if total > maxBytes {
			err = errors.New("too large")
		}
		if err != nil {
			return 0, fmt.Errorf("%s could not be restored: the backup is damaged or the disk is full", filepath.Base(to))
		}
	}
	for i := range todo {
		m := &todo[i]
		_ = os.Chtimes(m.tmp, time.Now(), m.mod)
		if err := os.Rename(m.tmp, m.to); err != nil {
			return files, fmt.Errorf("%s is in use by another program", filepath.Base(m.to))
		}
		m.tmp = ""
		files++
	}
	return files, nil
}
