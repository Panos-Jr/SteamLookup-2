// Package ost handles OpenSteamTool installation and the dwmapi.dll bypass.
package ost

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	metaName     = ".steam_lookup_ost_bypass.json"
	ReleaseURL   = "https://github.com/OpenSteam001/OpenSteamTool/releases/download/1.4.8/OpenSteamTool-1.4.8-Release.zip"
	cloudDLLName = "cloud_redirect.dll"
	cloudEXEName = "CloudRedirect.exe"
)

// ProxyNames is the list the original PROXY_NAMES constant holds.
var ProxyNames = []string{"dwmapi.dll", "xinput1_4.dll", "version.dll", "dxgi.dll", "d3d11.dll"}

// ExeCandidate is one program found in a game folder.
type ExeCandidate struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
	Path string `json:"path"`
	Kind string `json:"kind"` // shipping | other
}

type Assets struct {
	Dir       string `json:"dir"`
	Proxy     string `json:"proxy"`
	Handler   string `json:"handler"`
	ProxyOK   bool   `json:"proxyOk"`
	HandlerOK bool   `json:"handlerOk"`
}

type CloudAssets struct {
	Dir   string `json:"dir"`
	DLL   string `json:"dll"`
	EXE   string `json:"exe"`
	DLLOK bool   `json:"dllOk"`
	EXEOK bool   `json:"exeOk"`
}

type bypassMeta struct {
	Proxy      string `json:"proxy"`
	Handler    string `json:"handler"`
	GameExe    string `json:"game_exe"` // file name, next to the meta file
	DeployedAt int64  `json:"deployed_at"`
}

// OSTStatus reports where OpenSteamTool.dll is and whether it is active.
type OSTStatus struct {
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Path      string `json:"path,omitempty"`
}

func assetDirs(extra string) []string {
	var out []string
	if extra != "" {
		out = append(out, extra)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		out = append(out,
			filepath.Join(dir, "assets"),
			filepath.Join(dir, "steam_lookup_assets"),
		)
	}
	if cfg, err := os.UserConfigDir(); err == nil {
		out = append(out, filepath.Join(cfg, "SteamLookup2", "assets"))
	}
	return out
}

func FindAssets(extra string) Assets {
	dirs := assetDirs(extra)
	if len(dirs) == 0 {
		return Assets{}
	}
	for _, d := range dirs {
		a := Assets{Dir: d, Proxy: filepath.Join(d, "dwmapi.dll"), Handler: filepath.Join(d, "steam_handler.exe")}
		a.ProxyOK, a.HandlerOK = fileExists(a.Proxy), fileExists(a.Handler)
		if a.ProxyOK || a.HandlerOK {
			return a
		}
	}
	return Assets{Dir: dirs[0], Proxy: filepath.Join(dirs[0], "dwmapi.dll"), Handler: filepath.Join(dirs[0], "steam_handler.exe")}
}

func FindCloudAssets(extra string) CloudAssets {
	dirs := assetDirs(extra)
	if len(dirs) == 0 {
		return CloudAssets{}
	}
	for _, d := range dirs {
		a := CloudAssets{Dir: d, DLL: filepath.Join(d, cloudDLLName), EXE: filepath.Join(d, cloudEXEName)}
		a.DLLOK, a.EXEOK = fileExists(a.DLL), fileExists(a.EXE)
		if a.DLLOK || a.EXEOK {
			return a
		}
	}
	return CloudAssets{Dir: dirs[0], DLL: filepath.Join(dirs[0], cloudDLLName), EXE: filepath.Join(dirs[0], cloudEXEName)}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

var skipExeNames = map[string]bool{"steam_handler.exe": true, "steam.exe": true, "launcher.exe": true}

// FindGameExes lists the executables in a game folder. The order is the one
// the original find_game_exe() tries: *-Win64-Shipping.exe, *Shipping.exe,
// *-Win32-Shipping.exe, then any other .exe that is not a known helper.
func FindGameExes(folder string) []ExeCandidate {
	var ship64, ship, ship32, other []ExeCandidate
	seen := map[string]bool{}
	n := 0
	_ = filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if n++; n > 60000 {
			return fs.SkipAll
		}
		low := strings.ToLower(d.Name())
		if !strings.HasSuffix(low, ".exe") {
			return nil
		}
		abs, e := filepath.Abs(p)
		if e != nil {
			abs = p
		}
		key := strings.ToLower(abs)
		if seen[key] {
			return nil
		}
		seen[key] = true
		c := ExeCandidate{Name: d.Name(), Dir: filepath.Dir(abs), Path: abs, Kind: "other"}
		switch {
		case strings.HasSuffix(low, "-win64-shipping.exe"):
			c.Kind = "shipping"
			ship64 = append(ship64, c)
		case strings.HasSuffix(low, "shipping.exe"):
			c.Kind = "shipping"
			ship = append(ship, c)
		case strings.HasSuffix(low, "-win32-shipping.exe"):
			c.Kind = "shipping"
			ship32 = append(ship32, c)
		default:
			if !skipExeNames[low] {
				other = append(other, c)
			}
		}
		return nil
	})
	byPath := func(l []ExeCandidate) {
		sort.Slice(l, func(i, j int) bool { return strings.ToLower(l[i].Path) < strings.ToLower(l[j].Path) })
	}
	byPath(ship64)
	byPath(ship)
	byPath(ship32)
	sort.SliceStable(other, func(i, j int) bool {
		a, b := strings.Count(other[i].Dir, string(filepath.Separator)), strings.Count(other[j].Dir, string(filepath.Separator))
		if a != b {
			return a < b
		}
		return strings.ToLower(other[i].Path) < strings.ToLower(other[j].Path)
	})
	out := append([]ExeCandidate{}, ship64...)
	out = append(out, ship...)
	out = append(out, ship32...)
	return append(out, other...)
}

// Deploy installs the proxy DLL and the handler into the folder that holds the
// chosen game executable: the proxy has to sit next to the .exe for the game
// to load it, not at the top of the game folder. exe may be empty, in which
// case the first candidate is used.
func Deploy(gameDir string, a Assets, exe string) (string, error) {
	if !a.ProxyOK {
		return "", fmt.Errorf("missing dwmapi.dll (looked in %s)", a.Dir)
	}
	if !a.HandlerOK {
		return "", fmt.Errorf("missing steam_handler.exe (looked in %s)", a.Dir)
	}
	if st, err := os.Stat(gameDir); err != nil || !st.IsDir() {
		return "", errors.New("the game folder does not exist")
	}
	var chosen ExeCandidate
	if exe != "" {
		abs, err := filepath.Abs(exe)
		if err != nil {
			return "", err
		}
		if st, err := os.Stat(abs); err != nil || st.IsDir() {
			return "", fmt.Errorf("the chosen executable does not exist: %s", abs)
		}
		if _, ok := within(abs, gameDir); !ok {
			return "", errors.New("the chosen executable is outside the game folder")
		}
		chosen = ExeCandidate{Name: filepath.Base(abs), Dir: filepath.Dir(abs), Path: abs}
	} else {
		list := FindGameExes(gameDir)
		if len(list) == 0 {
			return "", fmt.Errorf("no .exe found in %s", gameDir)
		}
		chosen = list[0]
	}
	target := filepath.Dir(chosen.Path)
	// Drop bypass files left in a different folder from an earlier deploy.
	for _, d := range metaDirs(gameDir) {
		if !strings.EqualFold(d, target) {
			removeFromDir(d)
		}
	}
	_ = os.Remove(filepath.Join(target, "dwmapi.dll"))
	_ = os.Remove(filepath.Join(target, "steam_handler.exe"))
	if err := copyFile(a.Proxy, filepath.Join(target, "dwmapi.dll")); err != nil {
		return "", err
	}
	if err := copyFile(a.Handler, filepath.Join(target, "steam_handler.exe")); err != nil {
		return "", err
	}
	m := bypassMeta{Proxy: "dwmapi.dll", Handler: "steam_handler.exe", GameExe: filepath.Base(chosen.Path), DeployedAt: time.Now().Unix()}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(target, metaName), b, 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("Installed OST bypass to %s (starts %s).", target, filepath.Base(chosen.Path)), nil
}

func within(p, root string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// metaDirs returns every folder in the game that has a bypass record.
func metaDirs(gameDir string) []string {
	var out []string
	n := 0
	_ = filepath.WalkDir(gameDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n > 40000 {
			return fs.SkipAll
		}
		if !d.IsDir() && d.Name() == metaName {
			out = append(out, filepath.Dir(p))
		}
		return nil
	})
	return out
}

// HasBypass reports whether an OST bypass is installed anywhere in the game.
func HasBypass(gameDir string) bool {
	found := false
	n := 0
	_ = filepath.WalkDir(gameDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n > 40000 {
			return fs.SkipAll
		}
		if !d.IsDir() && d.Name() == metaName {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func Remove(gameDir string) (string, error) {
	var removed []string
	dirs := metaDirs(gameDir)
	if len(dirs) == 0 {
		dirs = []string{gameDir} // files from an older deploy without a record
	}
	for _, d := range dirs {
		removed = append(removed, removeFromDir(d)...)
	}
	if len(removed) == 0 {
		return "No OST bypass files were found.", nil
	}
	return "Removed: " + strings.Join(removed, ", "), nil
}

func removeFromDir(dir string) (removed []string) {
	metaPath := filepath.Join(dir, metaName)
	if b, err := os.ReadFile(metaPath); err == nil {
		var m bypassMeta
		if json.Unmarshal(b, &m) == nil {
			if m.Proxy != "" {
				removeIfExists(dir, m.Proxy, &removed)
			}
			if m.Handler != "" {
				removeIfExists(dir, m.Handler, &removed)
			}
		}
	}
	for _, n := range append(append([]string{}, ProxyNames...), "steam_handler.exe") {
		removeIfExists(dir, n, &removed)
		removeIfExists(dir, n+".disabled", &removed)
	}
	_ = os.Remove(metaPath)
	return removed
}

func removeIfExists(dir, name string, removed *[]string) {
	if err := os.Remove(filepath.Join(dir, name)); err == nil {
		*removed = append(*removed, name)
	}
}

// Launch starts the handler from the folder it was deployed to.
func Launch(gameDir, steamDir string) error {
	dirs := metaDirs(gameDir)
	if len(dirs) == 0 {
		return errors.New("OST bypass is not installed in this game folder")
	}
	dir := dirs[0]
	b, err := os.ReadFile(filepath.Join(dir, metaName))
	if err != nil {
		return errors.New("the OST bypass record could not be read")
	}
	var m bypassMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return errors.New("the OST bypass record is damaged")
	}
	handler := filepath.Join(dir, m.Handler)
	if _, err := os.Stat(handler); err != nil {
		return errors.New("steam_handler.exe is missing from the game folder")
	}
	exe := m.GameExe
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(dir, exe)
	}
	if st, err := os.Stat(exe); err != nil || st.IsDir() {
		if list := FindGameExes(dir); len(list) > 0 {
			exe = list[0].Path
		} else if list := FindGameExes(gameDir); len(list) > 0 {
			exe = list[0].Path
		} else {
			return errors.New("the game executable could not be found")
		}
	}
	cmd := exec.Command(handler, "--game-exe", exe, "--steam-path", steamDir, "--detach")
	cmd.Dir = dir
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// ---- OpenSteamTool enable / disable -------------------------------------------

// ostDirs are the places OpenSteamTool.dll can live. Scanning the whole Steam
// folder would walk every installed game, so only these are checked.
func ostDirs(steamRoot string) []string {
	return []string{
		steamRoot,
		filepath.Join(steamRoot, "config"),
		filepath.Join(steamRoot, "opensteamtool"),
		filepath.Join(steamRoot, "bin"),
		filepath.Join(steamRoot, "steamui"),
	}
}

// FindOST locates OpenSteamTool.dll and reports whether it is active.
func FindOST(steamRoot string) OSTStatus {
	st := OSTStatus{}
	for _, d := range ostDirs(steamRoot) {
		es, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range es {
			if e.IsDir() {
				continue
			}
			switch strings.ToLower(e.Name()) {
			case "opensteamtool.dll":
				st.Installed, st.Enabled, st.Path = true, true, filepath.Join(d, e.Name())
			case "opensteamtool.dll.disabled":
				if !st.Installed {
					st.Installed, st.Enabled, st.Path = true, false, filepath.Join(d, e.Name())
				}
			}
		}
		if st.Installed && st.Enabled {
			break
		}
	}
	return st
}

// SetEnabled renames OpenSteamTool.dll, which is how the original disables it.
func SetEnabled(steamRoot string, on bool) (string, error) {
	st := FindOST(steamRoot)
	if !st.Installed {
		return "", errors.New("OpenSteamTool.dll was not found in the Steam folder")
	}
	if st.Enabled == on {
		if on {
			return "OpenSteamTool is already enabled.", nil
		}
		return "OpenSteamTool is already disabled.", nil
	}
	from, to := st.Path, st.Path+".disabled"
	if on {
		from, to = st.Path, strings.TrimSuffix(st.Path, ".disabled")
	}
	if err := os.Rename(from, to); err != nil {
		return "", fmt.Errorf("%s could not be renamed: %w", filepath.Base(from), err)
	}
	if on {
		return "OpenSteamTool enabled. Restart Steam to load it.", nil
	}
	return "OpenSteamTool disabled. Restart Steam to unload it.", nil
}

// ---- OpenSteamTool release ------------------------------------------------------

// InstallRelease downloads and extracts OpenSteamTool into steamRoot.
func InstallRelease(ctx context.Context, steamRoot string) (string, error) {
	if st, err := os.Stat(steamRoot); err != nil || !st.IsDir() {
		return "", errors.New("the Steam folder was not found")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/143.0.0.0 Safari/537.36")
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return "", fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("OpenSteamTool release answered HTTP %d", resp.StatusCode)
	}
	blob, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return "", err
	}
	zr, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		return "", errors.New("the downloaded OpenSteamTool archive is damaged")
	}
	tmp, err := os.MkdirTemp("", "steamlookup-ost-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := extractZip(zr, tmp); err != nil {
		return "", err
	}
	root, err := findPayloadRoot(tmp)
	if err != nil {
		return "", err
	}
	n, err := copyTree(root, steamRoot)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Installed OpenSteamTool into %s (%d files).", steamRoot, n), nil
}

func findPayloadRoot(base string) (string, error) {
	var root string
	_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || root != "" {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".dll") {
			root = filepath.Dir(p)
		}
		return nil
	})
	if root == "" {
		return "", errors.New("the archive contained no .dll files")
	}
	return root, nil
}

func copyTree(src, dst string) (int, error) {
	n := 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if err := copyFile(p, filepath.Join(dst, rel)); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
}

func extractZip(zr *zip.Reader, dst string) error {
	for _, f := range zr.File {
		p, err := safeJoin(dst, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.Create(p)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(w, rc)
		cerr := w.Close()
		rc.Close()
		if err != nil {
			return err
		}
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

func safeJoin(base, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", errors.New("unsafe path in archive")
	}
	p := filepath.Join(base, clean)
	if p != base && !strings.HasPrefix(p, base+string(os.PathSeparator)) {
		return "", errors.New("unsafe path in archive")
	}
	return p, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	cerr := out.Close()
	if err != nil {
		return err
	}
	return cerr
}

// ---- CloudRedirect ---------------------------------------------------------------

func CopyCloudRedirect(steamRoot string, a CloudAssets) (string, error) {
	if !a.DLLOK {
		return "", fmt.Errorf("missing %s (looked in %s)", cloudDLLName, a.Dir)
	}
	dst := filepath.Join(steamRoot, cloudDLLName)
	if err := copyFile(a.DLL, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func LaunchCloudRedirect(a CloudAssets) error {
	if !a.EXEOK {
		return fmt.Errorf("missing %s (looked in %s)", cloudEXEName, a.Dir)
	}
	cmd := exec.Command(a.EXE)
	cmd.Dir = a.Dir
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func RemoveCloudRedirect(steamRoot string) (string, error) {
	p := filepath.Join(steamRoot, cloudDLLName)
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return "Removed cloud_redirect.dll.", nil
}