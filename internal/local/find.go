package local

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// libraryDirs returns steamDir plus every library in libraryfolders.vdf.
func libraryDirs(steamDir string) []string {
	if steamDir == "" {
		return nil
	}
	out := []string{steamDir}
	if b, err := os.ReadFile(filepath.Join(steamDir, "steamapps", "libraryfolders.vdf")); err == nil {
		for _, m := range rePath.FindAllStringSubmatch(string(b), -1) {
			out = append(out, filepath.Clean(unescape(m[1])))
		}
	}
	return out
}

// DirForApp reads the app manifest and returns the folder the game lives in,
// or "" when the game is not installed.
func DirForApp(steamDir string, appID int) string {
	for _, lib := range libraryDirs(steamDir) {
		b, err := os.ReadFile(filepath.Join(lib, "steamapps", fmt.Sprintf("appmanifest_%d.acf", appID)))
		if err != nil {
			continue
		}
		kv := map[string]string{}
		for _, m := range reKV.FindAllStringSubmatch(string(b), -1) {
			k := strings.ToLower(m[1])
			if _, dup := kv[k]; !dup {
				kv[k] = unescape(m[2])
			}
		}
		in := kv["installdir"]
		if in == "" {
			continue
		}
		d := filepath.Join(lib, "steamapps", "common", in)
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return d
		}
	}
	return ""
}

// FindDirByName looks for a folder in steamapps/common whose name matches the
// game title. It is a fallback for games unlocked by a manifest before Steam
// has written an appmanifest for them.
func FindDirByName(steamDir, name string) string {
	want := cleanName(name)
	if want == "" {
		return ""
	}
	for _, lib := range libraryDirs(steamDir) {
		es, err := os.ReadDir(filepath.Join(lib, "steamapps", "common"))
		if err != nil {
			continue
		}
		for _, e := range es {
			if e.IsDir() && cleanName(e.Name()) == want {
				return filepath.Join(lib, "steamapps", "common", e.Name())
			}
		}
	}
	return ""
}

func cleanName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}