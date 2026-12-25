# SteamLookup 2
SteamLookup brings together live Steam game data, DRM and anti-cheat detection, and download sources, with direct links to Steam and PCGamingWiki. It also integrates the Hubcap API to simplify manifest management through SteamTools and OpenSteamTool, and backs up your game saves directly to your own Google Drive.

A lightweight Windows desktop application, with no Python or Chrome dependencies.
## What it does

- **DRM check** — asks Steam, PCGamingWiki, licence agreements, developer
  announcements, the Denuvo tracker, anti-cheat databases and (for installed
  games) the files on your PC. Shows which source said what, and how sure
  the answer is.
- **Denuvo list** — the "Denuvo Games" curator, with a watchlist so you get
  told when a game gains or loses Denuvo.
- **Installed** — reads each game's folder and reports what it finds.
- **Saves** — backs up saves to your own Google Drive, restores on another
  PC, keeps 20 earlier versions, never overwrites without asking.
- **Tools** — applies Hubcap manifests, installs OpenSteamTool, toggles it
  on/off, and checks download sources.

## Build

Run `build.ps1` in PowerShell with Go 1.26 or newer installed.
Output goes to `dist\SteamLookup.exe`.

The build needs the icons at `build/windows/icon-*.png` (16 through 256 px)
next to `winres/winres.json`; the icon step fails without them.

## The assets folder

OST bypass and CloudRedirect need a few binaries that are not part of the
source tree. Put an `assets` folder **next to `SteamLookup.exe`** (so
`dist\assets\` alongside `dist\SteamLookup.exe`), containing:

- `dwmapi.dll` — OST bypass proxy
- `steam_handler.exe` — OST bypass handler
- `cloud_redirect.dll` — CloudRedirect DLL
- `CloudRedirect.exe` — CloudRedirect launcher

SteamLookup looks in, in order: `assets\` next to the exe, then
`steam_lookup_assets\` next to the exe, then `%AppData%\SteamLookup2\assets`.
Missing files are reported in the Tools page rather than failing silently.

## How a verdict is made

All sources are asked at the same time and the window updates as each answers.

| Source | What it adds |
| --- | --- |
| Installed files | Steam DRM wrapper, VMProtect, Themida, SecuROM and others, read from the .exe on your PC |
| Steam store API and page | The publisher's own DRM, account and anti-cheat notices |
| Denuvo tracker | The "Denuvo Games" Steam curator: games that use it and games that dropped it |
| PCGamingWiki | Active and removed DRM for the Steam version, DRM-free status, middleware |
| Licence agreement | Denuvo and others named in the EULA, often before the store notice appears |
| Developer announcements | Dated posts saying Denuvo was removed |
| Steam build data | Launchers and anti-cheat in the launch command |
| Are We Anti-Cheat Yet | Anti-cheat |

Rules, all in `internal/drm/verdict.go`:

- An explicit removal beats a standing store notice, because notices often
  stay up long after the DRM is gone.
- A newer official announcement beats an older tracker entry.
- A dated removal note on PCGamingWiki beats an older tracker entry too.
  Notes about another store's version are shown but never applied to Steam.
- Games in `internal/drm/manual.go` are set by hand (TramSim Vienna and
  Munich: Aderow).
- The wiki page and its source are only combined when both are the same
  revision. The newer one wins, so an old cached copy cannot bring back
  removed DRM.
- "May be protected by" in a licence is shown as possible, never as fact.
- "DRM-free" needs a source that says so. Silence or a failed request never
  counts.
- The file check for Denuvo is an estimate and never decides a verdict alone.

## Save Sync

Rebuilt inside the program (`internal/saves`). It uses the same Google
Drive folder and format as the original, so existing backups, games and the
Google sign-in are taken over on the first start. The original's files are
only read.

- Nothing is placed in game folders. A game closing is noticed from the list
  of running programs.
- An automatic step only happens when one side changed since the last sync.
  If both did, the user chooses.
- Every replaced version is kept: 20 on Drive (`history`), and the last 10
  before a restore on the PC.
- A file that cannot be read fails the backup instead of being left out.
- Restores are written completely before any existing file is replaced, and
  undone if that fails halfway.
- The Google sign-in is stored encrypted for the Windows user (DPAPI) and
  can only reach files this program created.

State is in `%AppData%\SteamLookup2\saves`.

## Tools

### Hubcap manifests

Adds a game to SteamTools or OpenSteamTool using your Hubcap API key. The
key is stored in `%AppData%\SteamLookup2\settings.json` and also written to
`~/.steam_lookup_hubcap.json`, the file the original SteamLookup and
OpenSteamTray read, so the same key works in all of them.

The Tools page shows your usage (`X of Y requests today`), the key's expiry,
and tells a rejected key (`401/403` from Hubcap) apart from a bad connection
(`Couldn't reach Hubcap`, which is not the key's fault). Get a key or check
your limits at [hubcapmanifest.com/api-keys/stats](https://hubcapmanifest.com/api-keys/stats).

Manifests are applied to `depotcache` and the tool's Lua folder
(`config\stplug-in` for SteamTools, `config\lua` for OpenSteamTool). The
**Applied manifests** list is read from those two Lua folders, so games
applied by other tools show up too. Each entry can be removed by exact
file name, or — for files written by something else — by the same
`^<appid[:-1]>\d\D+` pattern the original tool uses.

### OpenSteamTool

Installs the OpenSteamTool 1.4.8 release into the Steam folder. The DLL can
be turned off and on without uninstalling, by renaming
`OpenSteamTool.dll` ↔ `OpenSteamTool.dll.disabled`.

### OST bypass

SteamLookup includes its own OST bypass — no external proxy DLL, handler executable or payload required.

When launching a registered game, SteamLookup temporarily disables OpenSteamTool, restarts Steam quietly and launches the game directly. Once the game closes, it restores OpenSteamTool and restarts Steam again.

The process is handled automatically in the background.
Requires that the program is still open in background when closed (enabled by default), can be disabled in `Saves` section

### CloudRedirect

Copies `cloud_redirect.dll` into the Steam folder and starts
`CloudRedirect.exe`.

### Download sources

Checks the list of download sites the original SteamLookup knew about for
the game's name, and opens the match. Sites that use a Cloudflare challenge
are shown as "Couldn't check" rather than "Not found".

The site list lives in `internal/sources/sites.json`, which is built into
the program. To change a site without rebuilding, put a `sites.json` with
the same shape next to `SteamLookup.exe`, or at
`%AppData%\SteamLookup2\sites.json`; the one next to the exe wins, then the
one in AppData, then the built-in list. The file is a JSON array of
`{ "name", "url", "queryUrl", "kind", "selenium" }` objects. Set
`"kind": "gog"` on a site that uses the JSON catalogue instead of the search
page. A damaged override is ignored (and logged) rather than breaking the
list; a damaged built-in file is logged and leaves the list empty.

## Layout

- `main.go` — Windows window and what the interface may call
- `frontend/` — interface, plain HTML, CSS and JavaScript
- `internal/drm` — sources and verdict rules
- `internal/local` — finds and reads installed games (read-only)
- `internal/saves` — Save Sync
- `internal/hubcap` — Hubcap manifests, apply and remove
- `internal/ost` — OpenSteamTool, OST bypass, CloudRedirect
- `internal/sources` — download-source checks
- `internal/netx` — connections, retries, cache
- `internal/steam` — store search, details, images and names
- `cmd/devserver` — runs the app in a browser, or prints one lookup:
  `go run ./cmd/devserver -appid 1091500`

Settings are in `%AppData%\SteamLookup2`, downloaded data in
`%LocalAppData%\SteamLookup2`.

## Credits

A rewrite of [Panos-Jr/SteamLookup](https://github.com/Panos-Jr/SteamLookup)
in Go, using the same verdict rules, save format and Hubcap key file, so
existing backups and settings carry over. The DRM verdict rules and the
Hubcap / OST / download-source lists come from that project.

## License

MIT — see `LICENSE`.
