package local

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var reTok = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|[{}]`)

// Playtime returns the minutes played according to the Steam account used most
// recently on this PC, or -1 when unknown.
func Playtime(steamDir string, appid int) int {
	files, _ := filepath.Glob(filepath.Join(globEscape(steamDir), "userdata", "*", "config", "localconfig.vdf"))
	best := ""
	var at int64
	for _, f := range files {
		if st, err := os.Stat(f); err == nil && st.ModTime().UnixNano() > at {
			best, at = f, st.ModTime().UnixNano()
		}
	}
	b, err := os.ReadFile(best)
	if err != nil {
		return -1
	}
	return playtime(string(b), appid)
}

func playtime(text string, appid int) int {
	want := "software/valve/steam/apps/" + strconv.Itoa(appid)
	var stack []string
	key := ""
	for _, m := range reTok.FindAllStringSubmatch(text, -1) {
		switch m[0] {
		case "{":
			stack = append(stack, strings.ToLower(key))
			key = ""
		case "}":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			key = ""
		default:
			if key == "" {
				key = m[1]
				continue
			}
			if strings.EqualFold(key, "Playtime") && strings.HasSuffix(strings.Join(stack, "/"), want) {
				if n, err := strconv.Atoi(m[1]); err == nil {
					return n
				}
			}
			key = ""
		}
	}
	return -1
}
