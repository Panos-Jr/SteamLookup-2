package hubcap

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// RemoveGame deletes the manifest, Lua and cache files for one app. It is a
// direct port of remove_game_files() in steam_lookup/steam_ops.py: the same
// six folders, the same file-name pattern, and the same behaviour of carrying
// on when a single file cannot be deleted.
//
// The pattern is the one SteamTools uses: all digits of the app ID but the
// last, then one digit, then a non-digit. For 1091500 that is
// "^109150\d\D+", which matches 1091500.lua, 1091500_123.manifest and
// 1091500.manifest. Files in StatsExport carry "_<appid>_" instead.
func RemoveGame(steamRoot string, appID int) (removed int, failed []string, err error) {
	s := strconv.Itoa(appID)
	if len(s) < 2 {
		return 0, nil, fmt.Errorf("app ID %d is too short", appID)
	}
	if st, e := os.Stat(steamRoot); e != nil || !st.IsDir() {
		return 0, nil, fmt.Errorf("Steam folder not found: %s", steamRoot)
	}
	pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(s[:len(s)-1]) + `\d\D+`)
	dirs := []struct{ key, dir string }{
		{"stplugin", filepath.Join(steamRoot, "config", "stplug-in")},
		{"config_depotcache", filepath.Join(steamRoot, "config", "depotcache")},
		{"depotcache", filepath.Join(steamRoot, "depotcache")},
		{"stui", filepath.Join(steamRoot, "config", "stUI")},
		{"stats", filepath.Join(steamRoot, "config", "StatsExport")},
		{"lua", filepath.Join(steamRoot, "config", "lua")},
	}
	for _, d := range dirs {
		entries, e := os.ReadDir(d.dir)
		if e != nil {
			continue // folder does not exist on this PC
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			match := pattern.MatchString(name)
			if d.key == "stats" {
				match = strings.Contains(name, "_"+s+"_")
			}
			if !match {
				continue
			}
			full := filepath.Join(d.dir, name)
			if e := os.Remove(full); e != nil {
				failed = append(failed, name+": "+e.Error())
				continue // the original logs and carries on
			}
			removed++
		}
	}
	return removed, failed, nil
}