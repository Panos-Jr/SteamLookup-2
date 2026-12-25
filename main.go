//go:build windows

// SteamLookup tells you which DRM a Steam game uses.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"steamlookup/internal/core"
	"steamlookup/internal/hubcap"
	"steamlookup/internal/ost"
	"steamlookup/internal/saves"
	"steamlookup/internal/sources"
	"steamlookup/internal/steam"
)

//go:embed frontend
var assets embed.FS

const version = "2.0.0 test build 13"

// App is what the window can call.
type App struct {
	window string // file with the window size
	ctx    context.Context
	c      *core.Core
	quit   atomic.Bool
	told   atomic.Bool
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.c.Emit = func(ev string, d any) { runtime.EventsEmit(ctx, ev, d) }
	a.c.Notify = startNotifier(ctx, filepath.Join(filepath.Dir(a.window), "notifications.log"), a.show)
}

func (a *App) show() {
	runtime.WindowShow(a.ctx)
	runtime.WindowUnminimise(a.ctx)
}

type windowState struct {
	W, H int
	Max  bool
}

// keepWindow remembers the size for the next start.
func (a *App) keepWindow(ctx context.Context) {
	w := loadWindow(a.window)
	if w.Max = runtime.WindowIsMaximised(ctx); !w.Max && runtime.WindowIsNormal(ctx) {
		w.W, w.H = runtime.WindowGetSize(ctx)
	}
	if b, err := json.Marshal(w); err == nil {
		_ = os.WriteFile(a.window, b, 0o644)
	}
}

func loadWindow(file string) windowState {
	w := windowState{W: 1180, H: 780}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &w)
	}
	if w.W < 420 || w.H < 480 || w.W > 8000 || w.H > 8000 {
		w = windowState{W: 1180, H: 780, Max: w.Max}
	}
	return w
}

// beforeClose keeps the program running without a window when that is wanted.
func (a *App) beforeClose(ctx context.Context) bool {
    a.keepWindow(ctx)

    if a.quit.Load() || !a.c.Settings().Background {
        return false
    }

    settings := a.c.Settings()

    if settings.BackgroundNotification && !a.told.Swap(true) {
        if a.c.Notify != nil {
            log.Println("SteamLookup: sending background notification")
            a.c.Notify(
                "SteamLookup is still running",
                "It backs up saves after you play. Start it again to see the window, or quit it in Settings.",
            )
        } else {
            log.Println("SteamLookup: background notification skipped; notification system is not initialised")
        }
    } else {
        log.Printf(
            "SteamLookup: background notification skipped (enabled=%t, alreadySent=%t)",
            settings.BackgroundNotification,
            a.told.Load(),
        )
    }

    runtime.WindowHide(ctx)
    return true
}
// Quit ends the program even when it is set to keep running.
func (a *App) Quit() {
	a.quit.Store(true)
	runtime.Quit(a.ctx)
}

func (a *App) Version() string                                 { return version }
func (a *App) Search(q steam.Query) (core.SearchResult, error) { return a.c.Search(q) }
func (a *App) Lookup(appid int, force bool)                    { a.c.Lookup(appid, force) }
func (a *App) SearchWiki(term string) ([]steam.WikiHit, error) { return a.c.SearchWiki(term) }
func (a *App) LookupWiki(page string)                           { a.c.LookupWiki(page) }
func (a *App) DenuvoList() core.TrackerView                    { return a.c.DenuvoList() }
func (a *App) Installed() core.Library                         { return a.c.Installed() }
func (a *App) ScanInstalled()                                  { a.c.ScanInstalled() }
func (a *App) GetSettings() core.Settings                      { return a.c.Settings() }
func (a *App) SaveSettings(s core.Settings) error              { return a.c.SaveSettings(s) }
func (a *App) Images(ids []int) map[int]steam.Art              { return a.c.Images(ids) }
func (a *App) RestartSteam() error                             { return a.c.RestartSteam() }
func (a *App) NewerVersion() string                            { return a.c.NewerVersion(version) }
func (a *App) WatchView() core.WatchView                       { return a.c.WatchView() }
func (a *App) WatchSet(id int, name, state string, on bool) core.WatchView {
	return a.c.WatchSet(id, name, state, on)
}
func (a *App) WatchLibrary(on bool) core.WatchView { return a.c.WatchLibrary(on) }

// Tools: Hubcap manifests, OpenSteamTool, CloudRedirect, download sources.
func (a *App) ApplyManifest(appid int, tool string, restart bool) core.ApplyReply {
	return a.c.ApplyManifest(appid, tool, restart)
}
func (a *App) RemoveManifest(appid int) core.RemoveReply   { return a.c.RemoveManifest(appid) }
func (a *App) AppliedView() core.AppliedView               { return a.c.AppliedView() }
func (a *App) HubcapStats() hubcap.StatsResult             { return a.c.HubcapStats() }
func (a *App) OSTDeploy(appid int) (string, error)             { return a.c.OSTDeploy(appid) }
func (a *App) OSTDeployExe(appid int, exe string) (string, error) { return a.c.OSTDeployExe(appid, exe) }
func (a *App) OSTExeCandidates(appid int) ([]ost.ExeCandidate, error) {
	return a.c.OSTExeCandidates(appid)
}
func (a *App) OSTRemove(appid int) (string, error) { return a.c.OSTRemove(appid) }
func (a *App) OSTLaunch(appid int) error                   { return a.c.OSTLaunch(appid) }
func (a *App) OSTInstall() (string, error)                 { return a.c.OSTInstall() }
func (a *App) OSTAssetsStatus() ost.Assets                 { return a.c.OSTAssetsStatus() }
func (a *App) OSTStatus() ost.OSTStatus       { return a.c.OSTStatus() }
func (a *App) OSTSetEnabled(on bool) (string, error) { return a.c.OSTSetEnabled(on) }
func (a *App) CloudRedirectInstall() (string, error)       { return a.c.CloudRedirectInstall() }
func (a *App) CloudRedirectRemove() (string, error)        { return a.c.CloudRedirectRemove() }
func (a *App) DownloadSources(appid int, name string) []sources.Result {
	return a.c.DownloadSources(appid, name)
}

func (a *App) SavesView() saves.View                       { return a.c.Saves.View() }
func (a *App) SaveAdd(id int)                              { a.c.SaveAdd(id) }
func (a *App) SaveRemove(id int)                           { a.c.SaveRemove(id) }
func (a *App) SaveCheck(id int)                            { a.c.SaveCheck(id) }
func (a *App) SaveSync(id int, dir string)                 { a.c.SaveSync(id, dir) }
func (a *App) SaveRestore(id int, file string)             { a.c.SaveRestore(id, file) }
func (a *App) SaveHistory(id int) ([]saves.Version, error) { return a.c.SaveHistory(id) }
func (a *App) SaveFolder(id int, dir string) error         { return a.c.SaveFolder(id, dir) }
func (a *App) SaveAuto(id int, auto, download bool)        { a.c.Saves.SetAuto(id, auto, download) }
func (a *App) SaveSignOut()                                { a.c.Saves.SignOut() }
func (a *App) SaveCleanup() map[string]any                 { return a.c.SaveCleanup() }
func (a *App) SaveSignIn() error {
	return a.c.SaveSignIn(func(u string) { runtime.BrowserOpenURL(a.ctx, u) })
}
func (a *App) ClearCache() { a.c.ClearCache() }

// OpenURL opens web links in the default browser and nothing else.
func (a *App) OpenURL(u string) {
	if strings.HasPrefix(u, "https://") {
		runtime.BrowserOpenURL(a.ctx, u)
	}
}

// PickFolder shows the folder picker.
func (a *App) PickFolder(title string) string {
	p, _ := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title})
	return p
}

func main() {
	cfg, err := os.UserConfigDir()
	if err != nil {
		cfg = os.TempDir()
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	app := &App{window: filepath.Join(cfg, "SteamLookup2", "window.json"), c: core.New(filepath.Join(cfg, "SteamLookup2"), filepath.Join(cache, "SteamLookup2", "cache"))}
	win, start := loadWindow(app.window), options.Normal
	if win.Max {
		start = options.Maximised
	}
	hidden := len(os.Args) > 1 && os.Args[1] == "--background"
	ui, err := fs.Sub(assets, "frontend")
	if err != nil {
		log.Fatal(err)
	}
	err = wails.Run(&options.App{
		Title: "SteamLookup", Width: win.W, Height: win.H, WindowStartState: start, MinWidth: 420, MinHeight: 480,
		BackgroundColour: &options.RGBA{R: 26, G: 37, B: 48, A: 255},
		AssetServer:      &assetserver.Options{Assets: ui},
		OnStartup:        app.startup,
		OnBeforeClose:    app.beforeClose,
		StartHidden:      hidden,
		OnDomReady:       func(ctx context.Context) { app.c.Start(ctx) },
		SingleInstanceLock: &options.SingleInstanceLock{UniqueId: "steamlookup-2", OnSecondInstanceLaunch: func(options.SecondInstanceData) {
			app.show()
		}},
		Windows: &windows.Options{Theme: windows.SystemDefault, WebviewUserDataPath: filepath.Join(cache, "SteamLookup2", "webview")},
		Bind:    []any{app},
	})
	// sources.CloseBrowserPool()
	if err != nil {
		log.Fatal(err)
	}
}