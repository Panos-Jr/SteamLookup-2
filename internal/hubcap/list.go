package hubcap

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// AppliedFile is one Lua file found in a tool folder.
type AppliedFile struct {
	Name string `json:"name"`
	Tool string `json:"tool"` // SteamTools | OpenSteamTool
}

// DiscoverApplied returns the games that have Lua files in the two tool
// folders, with the files themselves. These are the applied manifests:
// config/stplug-in for SteamTools and config/lua for OpenSteamTool.
// Depotcache entries are the downloaded manifests but are not the source of
// truth for what has been applied.
func DiscoverApplied(steamRoot string) map[int][]AppliedFile {
	if steamRoot == "" {
		return nil
	}
	out := map[int][]AppliedFile{}
	for _, d := range []struct{ rel, tool string }{
		{filepath.Join("config", "stplug-in"), "SteamTools"},
		{filepath.Join("config", "lua"), "OpenSteamTool"},
	} {
		dir := filepath.Join(steamRoot, d.rel)
		es, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range es {
			if e.IsDir() {
				continue
			}
			base := strings.ToLower(e.Name())
			if !strings.HasSuffix(base, ".lua") {
				continue
			}
			stem := strings.TrimSuffix(base, ".lua")
			if i := strings.IndexByte(stem, '_'); i > 0 {
				stem = stem[:i]
			}
			n, err := strconv.Atoi(stem)
			if err != nil || n <= 0 {
				continue
			}
			out[n] = append(out[n], AppliedFile{Name: e.Name(), Tool: d.tool})
		}
	}
	return out
}