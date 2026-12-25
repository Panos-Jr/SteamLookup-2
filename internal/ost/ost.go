// Package ost handles OpenSteamTool installation and per-game OST bypass.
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
	"sync"
	"time"
)

const (
	ReleaseURL     = "https://github.com/OpenSteam001/OpenSteamTool/releases/download/1.4.8/OpenSteamTool-1.4.8-Release.zip"
	cloudDLLName   = "cloud_redirect.dll"
	cloudEXEName   = "CloudRedirect.exe"
	configFileName = "ost_bypass.json"
	watchInterval  = 250 * time.Millisecond
)

type ExeCandidate struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type CloudAssets struct {
	Dir   string `json:"dir"`
	DLL   string `json:"dll"`
	EXE   string `json:"exe"`
	DLLOK bool   `json:"dllOk"`
	EXEOK bool   `json:"exeOk"`
}

// Deprecated: retained for compatibility with older callers.
type Assets struct {
	Dir       string `json:"dir"`
	Proxy     string `json:"proxy"`
	Handler   string `json:"handler"`
	ProxyOK   bool   `json:"proxyOk"`
	HandlerOK bool   `json:"handlerOk"`
}

type OSTStatus struct {
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Path      string `json:"path,omitempty"`
}

type BypassGame struct {
	GameExe     string `json:"game_exe"`
	GameDir     string `json:"game_dir"`
	InstalledAt int64  `json:"installed_at"`
}

type bypassConfig struct {
	Games []BypassGame `json:"games"`
}

// WatcherLog receives diagnostic messages from the watcher.
var WatcherLog func(format string, args ...interface{})

// WatcherNotify sends a user-facing notification.
// The application assigns this to its native notification handler.
var WatcherNotify func(title, message string)

func logW(format string, args ...interface{}) {
	if WatcherLog != nil {
		WatcherLog(format, args...)
	}
}

func notifyW(title, message string) {
	if WatcherNotify != nil {
		WatcherNotify(title, message)
	}
}

// ---------------------------------------------------------------------------
// Config store
// ---------------------------------------------------------------------------

func configPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "SteamLookup2", configFileName), nil
}

func loadConfig() bypassConfig {
	p, err := configPath()
	if err != nil {
		return bypassConfig{}
	}

	b, err := os.ReadFile(p)
	if err != nil {
		return bypassConfig{}
	}

	var c bypassConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return bypassConfig{}
	}

	return c
}

func saveConfig(c bypassConfig) error {
	p, err := configPath()
	if err != nil {
		return err
	}

	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "ost-bypass-*.tmp")
	if err != nil {
		return err
	}

	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}

	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	if err := os.Rename(tmpName, p); err != nil {
		return err
	}

	return nil
}

func ListGames() []BypassGame {
	return loadConfig().Games
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func absolutePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func within(p, root string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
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

// Deprecated: retained for compatibility.
func FindAssets(extra string) Assets {
	dirs := assetDirs(extra)
	if len(dirs) == 0 {
		return Assets{}
	}

	a := Assets{
		Dir:     dirs[0],
		Proxy:   filepath.Join(dirs[0], "dwmapi.dll"),
		Handler: filepath.Join(dirs[0], "steam_handler.exe"),
	}

	a.ProxyOK = fileExists(a.Proxy)
	a.HandlerOK = fileExists(a.Handler)

	return a
}

func FindCloudAssets(extra string) CloudAssets {
	dirs := assetDirs(extra)
	if len(dirs) == 0 {
		return CloudAssets{}
	}

	for _, d := range dirs {
		a := CloudAssets{
			Dir: d,
			DLL: filepath.Join(d, cloudDLLName),
			EXE: filepath.Join(d, cloudEXEName),
		}

		a.DLLOK = fileExists(a.DLL)
		a.EXEOK = fileExists(a.EXE)

		if a.DLLOK || a.EXEOK {
			return a
		}
	}

	return CloudAssets{
		Dir: dirs[0],
		DLL: filepath.Join(dirs[0], cloudDLLName),
		EXE: filepath.Join(dirs[0], cloudEXEName),
	}
}

// ---------------------------------------------------------------------------
// Game exe discovery
// ---------------------------------------------------------------------------

var skipExeNames = map[string]bool{
	"steam_handler.exe": true,
	"steam.exe":         true,
	"launcher.exe":      true,
}

func FindGameExes(folder string) []ExeCandidate {
	var ship64, ship, ship32, other []ExeCandidate

	seen := map[string]bool{}
	n := 0

	_ = filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}

		if d.IsDir() {
			return nil
		}

		n++
		if n > 60000 {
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

		c := ExeCandidate{
			Name: d.Name(),
			Dir:  filepath.Dir(abs),
			Path: abs,
			Kind: "other",
		}

		switch {
		case strings.HasSuffix(low, "-win64-shipping.exe"):
			c.Kind = "shipping"
			ship64 = append(ship64, c)

		// Must come before the generic Shipping match.
		case strings.HasSuffix(low, "-win32-shipping.exe"):
			c.Kind = "shipping"
			ship32 = append(ship32, c)

		case strings.HasSuffix(low, "shipping.exe"):
			c.Kind = "shipping"
			ship = append(ship, c)

		default:
			if !skipExeNames[low] {
				other = append(other, c)
			}
		}

		return nil
	})

	byPath := func(l []ExeCandidate) {
		sort.Slice(l, func(i, j int) bool {
			return strings.ToLower(l[i].Path) < strings.ToLower(l[j].Path)
		})
	}

	byPath(ship64)
	byPath(ship)
	byPath(ship32)

	sort.SliceStable(other, func(i, j int) bool {
		a := strings.Count(other[i].Dir, string(filepath.Separator))
		b := strings.Count(other[j].Dir, string(filepath.Separator))

		if a != b {
			return a < b
		}

		return strings.ToLower(other[i].Path) <
			strings.ToLower(other[j].Path)
	})

	out := append([]ExeCandidate{}, ship64...)
	out = append(out, ship...)
	out = append(out, ship32...)

	return append(out, other...)
}

// ---------------------------------------------------------------------------
// Deploy / Remove / HasBypass
// ---------------------------------------------------------------------------

func Deploy(gameDir string, a Assets, exe string) (string, error) {
	_ = a

	absDir, err := absolutePath(gameDir)
	if err != nil {
		return "", err
	}

	st, err := os.Stat(absDir)
	if err != nil || !st.IsDir() {
		return "", errors.New("the game folder does not exist")
	}

	var chosenPath string

	if exe != "" {
		chosenPath, err = absolutePath(exe)
		if err != nil {
			return "", err
		}

		st, err := os.Stat(chosenPath)
		if err != nil || st.IsDir() {
			return "", fmt.Errorf(
				"the chosen executable does not exist: %s",
				chosenPath,
			)
		}

		if _, ok := within(chosenPath, absDir); !ok {
			return "", errors.New(
				"the chosen executable is outside the game folder",
			)
		}
	} else {
		list := FindGameExes(absDir)
		if len(list) == 0 {
			return "", fmt.Errorf("no .exe found in %s", absDir)
		}

		chosenPath = list[0].Path
	}

	// Best-effort cleanup of legacy deployment files.
	legacyDir := filepath.Dir(chosenPath)
	_ = os.Remove(filepath.Join(legacyDir, "steam_handler.exe"))
	_ = os.Remove(filepath.Join(legacyDir, ".steam_lookup_ost_bypass.json"))

	cfg := loadConfig()
	found := false

	for i := range cfg.Games {
		existing, err := absolutePath(cfg.Games[i].GameExe)
		if err != nil {
			continue
		}

		if strings.EqualFold(existing, chosenPath) {
			cfg.Games[i].GameExe = chosenPath
			cfg.Games[i].GameDir = absDir
			cfg.Games[i].InstalledAt = time.Now().Unix()
			found = true
			break
		}
	}

	if !found {
		cfg.Games = append(cfg.Games, BypassGame{
			GameExe:     chosenPath,
			GameDir:     absDir,
			InstalledAt: time.Now().Unix(),
		})
	}

	if err := saveConfig(cfg); err != nil {
		return "", err
	}

	logW("deploy: registered %s", chosenPath)

	return fmt.Sprintf(
		"OST bypass enabled for %s. The watcher will handle OST state when it runs.",
		filepath.Base(chosenPath),
	), nil
}

func Remove(gameDir string) (string, error) {
	absDir, err := absolutePath(gameDir)
	if err != nil {
		return "", err
	}

	cfg := loadConfig()
	var kept []BypassGame
	var removed []string

	for _, g := range cfg.Games {
		gameExe, exeErr := absolutePath(g.GameExe)
		entryDir, dirErr := absolutePath(g.GameDir)

		inDir := dirErr == nil && strings.EqualFold(entryDir, absDir)

		if !inDir && exeErr == nil {
			_, inDir = within(gameExe, absDir)
		}

		if inDir {
			removed = append(removed, filepath.Base(g.GameExe))
		} else {
			kept = append(kept, g)
		}
	}

	cfg.Games = kept

	if err := saveConfig(cfg); err != nil {
		return "", err
	}

	returnMessage := "No OST bypass entries were found for this folder."
	if len(removed) > 0 {
		returnMessage = "Removed OST bypass for: " + strings.Join(removed, ", ")
	}

	return returnMessage, nil
}

func HasBypass(gameDir string) bool {
	absDir, err := absolutePath(gameDir)
	if err != nil {
		return false
	}

	for _, g := range loadConfig().Games {
		entryDir, dirErr := absolutePath(g.GameDir)
		if dirErr == nil && strings.EqualFold(entryDir, absDir) {
			return true
		}

		gameExe, exeErr := absolutePath(g.GameExe)
		if exeErr == nil {
			if _, ok := within(gameExe, absDir); ok {
				return true
			}
		}
	}

	return false
}

// ---------------------------------------------------------------------------
// Launch
// ---------------------------------------------------------------------------

func Launch(gameDir, steamDir string) error {
	absDir, err := absolutePath(gameDir)
	if err != nil {
		return err
	}

	cfg := loadConfig()
	var target *BypassGame

	for i := range cfg.Games {
		entryDir, dirErr := absolutePath(cfg.Games[i].GameDir)
		if dirErr == nil && strings.EqualFold(entryDir, absDir) {
			target = &cfg.Games[i]
			break
		}

		gameExe, exeErr := absolutePath(cfg.Games[i].GameExe)
		if exeErr == nil {
			if _, ok := within(gameExe, absDir); ok {
				target = &cfg.Games[i]
				break
			}
		}
	}

	if target == nil {
		return errors.New("OST bypass is not registered for this game folder")
	}

	if !fileExists(target.GameExe) {
		return errors.New("the game executable is missing")
	}

	if steamDir != "" {
		if st := FindOST(steamDir); st.Installed && st.Enabled {
			if err := killSteamProcess(); err != nil {
				logW("launch: could not stop Steam: %v", err)
			}

			if _, err := SetEnabled(steamDir, false); err != nil {
				return err
			}
		}
	}

	cmd := exec.Command(target.GameExe)
	cmd.Dir = filepath.Dir(target.GameExe)

	detach(cmd)

	if err := cmd.Start(); err != nil {
		return err
	}

	return cmd.Process.Release()
}

// ---------------------------------------------------------------------------
// Watcher
// ---------------------------------------------------------------------------

const (
	steamShutdownTimeout = 30 * time.Second
	steamStartupTimeout  = 30 * time.Second
	gameExitTimeout      = 15 * time.Second
	gameStartupTimeout   = 30 * time.Second
	steamStartupSettle   = 2 * time.Second
)

type watcherState struct {
	steamRoot         string
	mu                sync.Mutex
	activeExe         string
	disabledByWatcher bool
}

var (
	watcherMu     sync.Mutex
	watcherCancel context.CancelFunc
	watcherInst   *watcherState
)

func StartWatcher(parent context.Context, steamRoot string) {
	if parent == nil {
		parent = context.Background()
	}

	watcherMu.Lock()
	defer watcherMu.Unlock()

	if watcherCancel != nil {
		watcherCancel()
	}

	ctx, cancel := context.WithCancel(parent)
	watcherCancel = cancel

	st := &watcherState{steamRoot: steamRoot}
	watcherInst = st

	logW("watcher: started (steamRoot=%s)", steamRoot)
	if steamRoot == "" {
		logW("watcher: Steam folder is not configured")
	}

	go runWatcher(ctx, st)
}

func StopWatcher() {
	watcherMu.Lock()
	defer watcherMu.Unlock()

	if watcherCancel != nil {
		watcherCancel()
		watcherCancel = nil
		watcherInst = nil
		logW("watcher: stopped")
	}
}

func runWatcher(ctx context.Context, st *watcherState) {
	t := time.NewTicker(watchInterval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			watcherTick(st)
		}
	}
}

// processRunning checks whether a process name is currently present.
func processRunning(wanted string) (bool, error) {
	running, err := listProcessNames()
	if err != nil {
		return false, err
	}

	for _, name := range running {
		if strings.EqualFold(name, wanted) {
			return true, nil
		}
	}

	return false, nil
}

// waitForProcessState waits until a process either appears or disappears.
func waitForProcessState(name string, wantRunning bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	for {
		running, err := processRunning(name)
		if err != nil {
			return err
		}

		if running == wantRunning {
			return nil
		}

		if time.Now().After(deadline) {
			if wantRunning {
				return fmt.Errorf("timed out waiting for %s to start", name)
			}
			return fmt.Errorf("timed out waiting for %s to exit", name)
		}

		time.Sleep(250 * time.Millisecond)
	}
}

// shutdownSteamGracefully asks Steam to close through its own command-line
// interface, then verifies that the Steam process has actually exited.
func shutdownSteamGracefully(steamRoot string) error {
	steamExe := filepath.Join(steamRoot, "steam.exe")

	running, err := processRunning("steam.exe")
	if err != nil {
		return fmt.Errorf("could not inspect Steam process: %w", err)
	}

	if !running {
		logW("watcher: Steam is already closed")
		return nil
	}

	if !fileExists(steamExe) {
		return fmt.Errorf("steam.exe was not found at %s", steamExe)
	}

	logW("watcher: requesting graceful Steam shutdown")

	cmd := exec.Command(steamExe, "-shutdown")
	detach(cmd)

	if err := cmd.Start(); err != nil {
		// Steam may have closed between our process check and command start.
		running, checkErr := processRunning("steam.exe")
		if checkErr == nil && !running {
			return nil
		}
		return fmt.Errorf("could not request Steam shutdown: %w", err)
	}

	_ = cmd.Process.Release()

	if err := waitForProcessState("steam.exe", false, steamShutdownTimeout); err != nil {
		return fmt.Errorf("Steam did not shut down gracefully: %w", err)
	}

	logW("watcher: Steam has exited")
	return nil
}

// startSteamQuietly launches Steam in silent mode and waits for its process
// to appear before allowing the game launch to continue.
func startSteamQuietly(steamRoot string) error {
	steamExe := filepath.Join(steamRoot, "steam.exe")

	if !fileExists(steamExe) {
		return fmt.Errorf("steam.exe was not found at %s", steamExe)
	}

	running, err := processRunning("steam.exe")
	if err != nil {
		return fmt.Errorf("could not inspect Steam process: %w", err)
	}

	if running {
		logW("watcher: Steam is already running")
		return nil
	}

	logW("watcher: starting Steam quietly")

	cmd := exec.Command(steamExe, "-silent")
	detach(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start Steam: %w", err)
	}

	_ = cmd.Process.Release()

	if err := waitForProcessState("steam.exe", true, steamStartupTimeout); err != nil {
		return err
	}

	time.Sleep(steamStartupSettle)

	logW("watcher: Steam is running")
	return nil
}

// waitForGameExit ensures the original game process has gone away before
// launching a fresh instance after Steam has restarted.
func waitForGameExit(gameExe string) error {
	return waitForProcessState(
		filepath.Base(gameExe),
		false,
		gameExitTimeout,
	)
}

func launchRegisteredGame(gameExe string) error {
	if !fileExists(gameExe) {
		return fmt.Errorf("registered game executable was not found: %s", gameExe)
	}

	cmd := exec.Command(gameExe)
	cmd.Dir = filepath.Dir(gameExe)
	detach(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not launch %s: %w", filepath.Base(gameExe), err)
	}

	_ = cmd.Process.Release()

	// Wait for the game process to appear before the watcher starts
	// interpreting its absence as the game having closed.
	if err := waitForProcessState(
		filepath.Base(gameExe),
		true,
		gameStartupTimeout,
	); err != nil {
		return fmt.Errorf("game process did not appear after launch: %w", err)
	}

	logW("watcher: launched game %s", gameExe)
	return nil
}

// restoreAfterFailure attempts to leave Steam and OST in a usable state if
// the initial game launch sequence fails.
func restoreAfterFailure(st *watcherState) {
	if err := shutdownSteamGracefully(st.steamRoot); err != nil {
		logW("watcher: recovery Steam shutdown failed: %v", err)
	}

	if st.disabledByWatcher {
		status := FindOST(st.steamRoot)
		if status.Installed && !status.Enabled {
			if _, err := SetEnabled(st.steamRoot, true); err != nil {
				logW("watcher: recovery OST restoration failed: %v", err)
			} else {
				st.disabledByWatcher = false
			}
		}
	}

	if err := startSteamQuietly(st.steamRoot); err != nil {
		logW("watcher: recovery Steam startup failed: %v", err)
	}
}

func watcherTick(st *watcherState) {
	games := loadConfig().Games

	watch := make(map[string]string, len(games))
	for _, g := range games {
		if g.GameExe == "" {
			continue
		}
		watch[strings.ToLower(filepath.Base(g.GameExe))] = g.GameExe
	}

	running, err := listProcessNames()
	if err != nil {
		logW("watcher: listProcessNames failed: %v", err)
		return
	}

	var matched []string
	for _, name := range running {
		if full, ok := watch[strings.ToLower(name)]; ok {
			matched = append(matched, full)
		}
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	// A registered game has started through Steam.
	if st.activeExe == "" && len(matched) > 0 {
		st.activeExe = matched[0]
		gameExe := st.activeExe
		game := filepath.Base(gameExe)

		logW("watcher: detected game start %s", game)
		notifyW("Game detected", game+" launched. Preparing OST bypass...")

		if st.steamRoot == "" {
			logW("watcher: Steam folder is not configured")
			notifyW("OST bypass unavailable", "Your Steam folder is not configured.")
			st.activeExe = ""
			return
		}

		// Stage 1: Gracefully close Steam. This also closes the original
		// game instance that Steam launched.
		notifyW("Closing Steam", "Shutting Steam down gracefully...")
		if err := shutdownSteamGracefully(st.steamRoot); err != nil {
			logW("watcher: graceful Steam shutdown failed: %v", err)
			notifyW("Steam shutdown failed", err.Error())
			st.activeExe = ""
			return
		}

		// Make sure the original game process has exited before relaunching.
		if err := waitForGameExit(gameExe); err != nil {
			logW("watcher: original game did not exit: %v", err)
			notifyW("Game shutdown timed out", err.Error())
			// Do not rename OST or launch a second copy if the original
			// process is still alive.
			st.activeExe = ""
			_ = startSteamQuietly(st.steamRoot)
			return
		}

		// Stage 2: Inspect the actual DLL state before changing it.
		status := FindOST(st.steamRoot)

		switch {
		case !status.Installed:
			logW("watcher: OpenSteamTool was not found")
			notifyW("OST bypass skipped", "OpenSteamTool.dll was not found.")

		case status.Enabled:
			notifyW("Disabling OST", "Renaming OpenSteamTool.dll...")
			if _, err := SetEnabled(st.steamRoot, false); err != nil {
				logW("watcher: could not disable OST: %v", err)
				notifyW("OST bypass failed", err.Error())
				st.activeExe = ""
				_ = startSteamQuietly(st.steamRoot)
				return
			}

			st.disabledByWatcher = true
			logW("watcher: OST DLL renamed to disabled")
			notifyW("OST disabled", "OpenSteamTool has been disabled.")

		default:
			logW("watcher: OST was already disabled")
			notifyW("OST already disabled", "OpenSteamTool was already disabled; leaving it that way.")
			st.disabledByWatcher = false
		}

		// Stage 3: Restart Steam quietly with OST in the desired state.
		notifyW("Restarting Steam", "Starting Steam quietly...")
		if err := startSteamQuietly(st.steamRoot); err != nil {
			logW("watcher: Steam restart failed: %v", err)
			notifyW("Steam restart failed", err.Error())
			restoreAfterFailure(st)
			st.activeExe = ""
			return
		}

		// Stage 4: Launch the registered executable again.
		notifyW("Launching game", "Starting "+game+"...")
		if err := launchRegisteredGame(gameExe); err != nil {
			logW("watcher: game relaunch failed: %v", err)
			notifyW("Game launch failed", err.Error())
			restoreAfterFailure(st)
			st.activeExe = ""
			return
		}

		logW("watcher: bypass sequence complete for %s", game)
		notifyW("Game relaunched", game+" is running with the OST bypass applied.")
		return
	}

	// The game we relaunched has now exited.
	if st.activeExe != "" && len(matched) == 0 {
		game := filepath.Base(st.activeExe)

		logW("watcher: game exited %s", game)
		notifyW("Game closed", game+" has closed.")

		// Stage 5: Close Steam before restoring the DLL.
		notifyW("Closing Steam", "Shutting Steam down before restoring OpenSteamTool...")
		if err := shutdownSteamGracefully(st.steamRoot); err != nil {
			logW("watcher: Steam shutdown before restore failed: %v", err)
			notifyW("Steam shutdown failed", err.Error())
			// Keep activeExe set so the watcher can retry next tick.
			return
		}

		// Stage 6: Inspect the DLL state and restore only if this watcher
		// was responsible for disabling it.
		status := FindOST(st.steamRoot)

		if st.disabledByWatcher {
			switch {
			case !status.Installed:
				logW("watcher: OST DLL missing during restoration")
				notifyW("OST restoration failed", "OpenSteamTool.dll.disabled was not found.")

			case status.Enabled:
				logW("watcher: OST is already enabled")
				notifyW("OST already restored", "OpenSteamTool is already enabled.")

			default:
				notifyW("Restoring OST", "Renaming OpenSteamTool.dll.disabled...")
				if _, err := SetEnabled(st.steamRoot, true); err != nil {
					logW("watcher: OST restoration failed: %v", err)
					notifyW("OST restoration failed", err.Error())
					// Keep activeExe set so restoration can be retried.
					return
				}

				logW("watcher: OST DLL restored")
				notifyW("OST restored", "OpenSteamTool has been enabled again.")
			}
		} else {
			logW("watcher: OST was not disabled by this watcher; leaving its state unchanged")
			notifyW("OST unchanged", "OpenSteamTool was not changed by the watcher.")
		}

		st.disabledByWatcher = false

		// Stage 7: Restart Steam quietly with OST restored.
		notifyW("Restarting Steam", "Starting Steam quietly...")
		if err := startSteamQuietly(st.steamRoot); err != nil {
			logW("watcher: Steam startup after restoration failed: %v", err)
			notifyW("Steam restart failed", err.Error())
			// Keep activeExe set so the watcher can retry Steam startup.
			return
		}

		st.activeExe = ""
		logW("watcher: restoration sequence complete")
		notifyW("Steam ready", "Steam has restarted with OpenSteamTool restored.")
	}
}

// ---------------------------------------------------------------------------
// OpenSteamTool enable / disable
// ---------------------------------------------------------------------------

func ostDirs(steamRoot string) []string {
	return []string{
		steamRoot,
		filepath.Join(steamRoot, "config"),
		filepath.Join(steamRoot, "opensteamtool"),
		filepath.Join(steamRoot, "bin"),
		filepath.Join(steamRoot, "steamui"),
	}
}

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
				st.Installed = true
				st.Enabled = true
				st.Path = filepath.Join(d, e.Name())

			case "opensteamtool.dll.disabled":
				if !st.Installed {
					st.Installed = true
					st.Enabled = false
					st.Path = filepath.Join(d, e.Name())
				}
			}
		}

		if st.Installed && st.Enabled {
			break
		}
	}

	return st
}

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

	from := st.Path
	to := st.Path + ".disabled"

	if on {
		from = st.Path
		to = strings.TrimSuffix(st.Path, ".disabled")
	}

	if err := os.Rename(from, to); err != nil {
		return "", fmt.Errorf(
			"%s could not be renamed: %w",
			filepath.Base(from),
			err,
		)
	}

	if on {
		return "OpenSteamTool enabled. Restart Steam to load it.", nil
	}

	return "OpenSteamTool disabled. Restart Steam to unload it.", nil
}

// ---------------------------------------------------------------------------
// OpenSteamTool release
// ---------------------------------------------------------------------------

func InstallRelease(ctx context.Context, steamRoot string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	st, err := os.Stat(steamRoot)
	if err != nil || !st.IsDir() {
		return "", errors.New("the Steam folder was not found")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseURL, nil)
	if err != nil {
		return "", err
	}

	req.Header.Set(
		"User-Agent",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/143.0.0.0 Safari/537.36",
	)

	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return "", fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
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

		if strings.EqualFold(filepath.Ext(d.Name()), ".dll") {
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
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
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

		_, copyErr := io.Copy(w, rc)
		closeErr := w.Close()
		rc.Close()

		if copyErr != nil {
			return copyErr
		}

		if closeErr != nil {
			return closeErr
		}
	}

	return nil
}

func safeJoin(base, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))

	if clean == "." ||
		filepath.IsAbs(clean) ||
		clean == ".." ||
		strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", errors.New("unsafe path in archive")
	}

	p := filepath.Join(base, clean)
	rel, err := filepath.Rel(base, p)

	if err != nil ||
		rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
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

	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()

	if copyErr != nil {
		return copyErr
	}

	return closeErr
}

// ---------------------------------------------------------------------------
// CloudRedirect
// ---------------------------------------------------------------------------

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