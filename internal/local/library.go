// Package local finds installed Steam games and inspects their files. It only
// ever reads; nothing on disk is changed.
package local

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Game is an installed title.
type Game struct {
	AppID int    `json:"appid"`
	Name  string `json:"name"`
	Dir   string `json:"dir"`

	Playtime int `json:"-"` // minutes, set for lookups
}

var (
	rePath = regexp.MustCompile(`(?i)"path"\s+"((?:[^"\\]|\\.)*)"`)
	reKV   = regexp.MustCompile(`(?m)^\s*"(\w+)"\s+"((?:[^"\\]|\\.)*)"`)
)

// SteamDir returns the Steam folder: the user's choice if valid, else detected.
func SteamDir(override string) string {
	for _, d := range append([]string{override}, candidates()...) {
		if d == "" {
			continue
		}
		if st, err := os.Stat(filepath.Join(d, "steamapps")); err == nil && st.IsDir() {
			return filepath.Clean(d)
		}
	}
	return ""
}

// Games lists installed titles in every library folder.
func Games(steamDir string) []Game {
	out := []Game{}
	if steamDir == "" {
		return out
	}
	libs := []string{steamDir}
	if b, err := os.ReadFile(filepath.Join(steamDir, "steamapps", "libraryfolders.vdf")); err == nil {
		for _, m := range rePath.FindAllStringSubmatch(string(b), -1) {
			libs = append(libs, filepath.Clean(unescape(m[1])))
		}
	}
	seenLib, seen := map[string]bool{}, map[int]bool{}
	for _, lib := range libs {
		if k := strings.ToLower(lib); seenLib[k] {
			continue
		} else {
			seenLib[k] = true
		}
		files, _ := filepath.Glob(filepath.Join(globEscape(lib), "steamapps", "appmanifest_*.acf"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			kv := map[string]string{}
			for _, m := range reKV.FindAllStringSubmatch(string(b), -1) {
				k := strings.ToLower(m[1])
				if _, dup := kv[k]; !dup { // nested sections come later
					kv[k] = unescape(m[2])
				}
			}
			id, _ := strconv.Atoi(kv["appid"])
			in := kv["installdir"]
			if id == 0 || in == "" || seen[id] || id == 228980 /* redistributables */ {
				continue
			}
			dir := filepath.Join(lib, "steamapps", "common", in)
			if st, err := os.Stat(dir); err != nil || !st.IsDir() {
				continue
			}
			name := kv["name"]
			if l := strings.ToLower(name); strings.HasPrefix(l, "proton ") || strings.HasPrefix(l, "steam linux runtime") {
				continue
			}
			seen[id] = true
			out = append(out, Game{AppID: id, Name: name, Dir: dir})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func unescape(s string) string {
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(s)
}

// globEscape neutralises [ in a library path; other wildcards are not legal in
// Windows file names.
func globEscape(s string) string { return strings.ReplaceAll(s, "[", "[[]") }
