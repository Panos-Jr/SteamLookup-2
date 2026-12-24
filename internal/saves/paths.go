// Package saves backs up game saves to the user's own Google Drive. It reads and
// writes the layout of the original Save Sync, so existing backups keep working.
// Nothing is ever placed in a game's folder.
package saves

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Path is one save location. Template is its portable form, such as
// {{p|appdata}}\Game, which means the right folder on any PC.
type Path struct {
	Kind     string `json:"kind"` // dir | file
	Template string `json:"template"`
	Path     string `json:"path"`
}

// Roots maps placeholder names to folders. "uid" lists Steam accounts, the
// active one first.
type Roots map[string][]string

var rePH = regexp.MustCompile(`(?i)\{\{p\|([^}\\/]+)([\\/][^}]*)?\}\}`)

func portable(t string) bool { return rePH.MatchString(t) }

func native(s string) string {
	return filepath.Clean(filepath.FromSlash(strings.ReplaceAll(s, `\`, "/")))
}

// Expand returns the folders a template can mean on this PC, best first.
func (r Roots) Expand(t string) []string {
	c := []string{strings.TrimSpace(t)}
	for n := 0; n < 6; n++ {
		var next []string
		again := false
		for _, s := range c {
			m := rePH.FindStringSubmatchIndex(s)
			if m == nil {
				next = append(next, s)
				continue
			}
			again = true
			tail := ""
			if m[4] >= 0 {
				tail = s[m[4]:m[5]]
			}
			for _, v := range r[strings.ToLower(strings.TrimSpace(s[m[2]:m[3]]))] {
				if v != "" {
					next = append(next, s[:m[0]]+v+tail+s[m[1]:])
				}
			}
		}
		if c = next; !again {
			break
		}
	}
	var out []string
	for _, s := range c {
		if s == "" || rePH.MatchString(s) {
			continue
		}
		s = native(s)
		// Documents may have been moved, most often into OneDrive.
		for _, home := range r["userprofile"] {
			std := filepath.Join(home, "Documents")
			for _, d := range r["documents"] {
				if rest, ok := under(s, std); ok && !strings.EqualFold(filepath.Clean(d), std) {
					out = append(out, filepath.Join(d, rest))
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// Resolve picks the location that exists, or the most likely one.
func (r Roots) Resolve(t string) string {
	l := r.Expand(t)
	for _, p := range l {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if len(l) > 0 {
		return l[0]
	}
	return ""
}

func under(p, root string) (string, bool) {
	p, root = filepath.Clean(p), filepath.Clean(root)
	if strings.EqualFold(p, root) {
		return "", true
	}
	pre := strings.TrimRight(root, string(filepath.Separator)) + string(filepath.Separator)
	if len(p) > len(pre) && strings.EqualFold(p[:len(pre)], pre) {
		return p[len(pre):], true
	}
	return "", false
}

// Template turns a folder on this PC into its portable form, or "".
func (r Roots) Template(p string) string {
	type cand struct{ key, dir string }
	var l []cand
	for _, k := range []string{"game", "steam", "documents", "localappdata", "appdata", "userprofile", "programdata", "public"} {
		for _, d := range r[k] {
			if d != "" {
				l = append(l, cand{k, d})
			}
		}
	}
	best := cand{}
	rest := ""
	for _, c := range l {
		if t, ok := under(p, c.dir); ok && len(c.dir) > len(best.dir) {
			best, rest = c, t
		}
	}
	if best.dir == "" {
		return ""
	}
	key := "{{p|" + best.key + "}}"
	if best.key == "documents" {
		key = `{{p|userprofile}}\Documents`
	}
	rest = strings.ReplaceAll(filepath.ToSlash(rest), "/", `\`)
	if best.key == "steam" {
		seg := strings.Split(rest, `\`)
		if len(seg) > 1 && strings.EqualFold(seg[0], "userdata") {
			for _, u := range r["uid"] {
				if seg[1] == u {
					seg[1] = "{{p|uid}}"
				}
			}
			rest = strings.Join(seg, `\`)
		}
	}
	if rest == "" {
		return key
	}
	return key + `\` + rest
}

// TooBroad reports folders that hold far more than one game's saves.
func (r Roots) TooBroad(p string) bool {
	p = filepath.Clean(p)
	if filepath.Dir(p) == p {
		return true
	}
	for k, l := range r {
		if k == "uid" {
			continue
		}
		for _, d := range l {
			if d == "" {
				continue
			}
			if _, ok := under(d, p); ok { // p is this root or one of its parents
				return true
			}
			if k == "userprofile" {
				for _, s := range []string{"Documents", "Saved Games", "Documents/My Games", "Desktop", "Downloads", "AppData/LocalLow", "OneDrive", "OneDrive/Documents"} {
					if strings.EqualFold(p, filepath.Join(d, filepath.FromSlash(s))) {
						return true
					}
				}
			}
			if (k == "documents" && strings.EqualFold(p, filepath.Join(d, "My Games"))) ||
				(k == "steam" && (strings.EqualFold(p, filepath.Join(d, "userdata")) || strings.EqualFold(p, filepath.Join(d, "steamapps")) || strings.EqualFold(p, filepath.Join(d, "steamapps", "common")))) {
				return true
			}
		}
	}
	return false
}

// FromWiki turns PCGamingWiki's save locations into paths. When at least one
// exists only those are kept; otherwise all are, for games not started yet.
func (r Roots) FromWiki(templates []string) []Path {
	var all, have []Path
	seen := map[string]bool{}
	for _, t := range templates {
		t = strings.TrimSpace(t)
		// "...\*.sav" means the folder that holds those files.
		if i := strings.LastIndexAny(t, `\/`); i > 0 && strings.Contains(t[i:], "*") {
			t = t[:i]
		}
		p := r.Resolve(t)
		if !portable(t) || p == "" || strings.ContainsAny(p, "*?<>|") || r.TooBroad(p) || seen[strings.ToLower(p)] {
			continue
		}
		seen[strings.ToLower(p)] = true
		x := Path{Kind: "dir", Template: t, Path: p}
		st, err := os.Stat(p)
		if err == nil && !st.IsDir() || err != nil && filepath.Ext(p) != "" {
			x.Kind = "file"
		}
		all = append(all, x)
		if err == nil {
			have = append(have, x)
		}
	}
	if len(have) > 0 {
		return have
	}
	return all
}
