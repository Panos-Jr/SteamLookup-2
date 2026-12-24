// Package hubcap applies Hubcap manifests to SteamTools / OpenSteamTool.
package hubcap

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	APIBase = "https://hubcapmanifest.com/api/v1"
	// KeyPage is where a user creates or manages their API keys.
	KeyPage = "https://hubcapmanifest.com/api-keys/stats"
)

// KeyFormat matches Hubcap keys: "smm_" followed by 96 lowercase hex characters.
var KeyFormat = regexp.MustCompile(`^smm_[0-9a-f]{96}$`)

// Error kinds returned to the interface.
const (
	KindRejected    = "rejected"    // the server refused the key (401/403)
	KindUnreachable = "unreachable" // no usable answer: offline, DNS, 5xx, WAF
	KindNotFound    = "notfound"    // no manifest for this app
	KindLimit       = "limit"       // daily limit for the key is used up
	KindOther       = "error"
)

// Error carries a kind so the UI can tell a bad key from a bad connection.
type Error struct {
	Kind string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func fail(kind, format string, a ...any) *Error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, a...)}
}

// Stats is the usage summary Hubcap returns for a key.
type Stats struct {
	Username        string `json:"username"`
	DailyUsage      int    `json:"daily_usage"`
	DailyLimit      int    `json:"daily_limit"`
	UsageCount      int    `json:"api_key_usage_count"`
	ExpiresAt       string `json:"api_key_expires_at"`
	CanMakeRequests bool   `json:"can_make_requests"`
}

// StatsResult is what the Tools page shows.
type StatsResult struct {
	Status  string `json:"status"` // ok | nokey | rejected | unreachable
	Message string `json:"message,omitempty"`
	Stats   *Stats `json:"stats,omitempty"`
	KeyURL  string `json:"keyUrl"`
}

var httpClient = &http.Client{Timeout: 20 * time.Second}

const userAgent = "SteamLookup/2.0 (+https://github.com/Panos-Jr/SteamLookup)"

// Result is the outcome of applying a manifest.
type Result struct {
	AppID      int    `json:"appid"`
	Tool       string `json:"tool"`
	Manifests  int    `json:"manifests"`
	Luas       int    `json:"luas"`
	DepotCache string `json:"depotCache"`
	LuaDir     string `json:"luaDir"`
}

// KeyPath is the JSON file shared with the original SteamLookup and OpenSteamTray.
func KeyPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".steam_lookup_hubcap.json")
}

func LoadKey() string {
	b, err := os.ReadFile(KeyPath())
	if err != nil {
		return ""
	}
	var c struct {
		APIKey string `json:"api_key"`
	}
	_ = json.Unmarshal(b, &c)
	return strings.TrimSpace(c.APIKey)
}

func SaveKey(key string) error {
	p := KeyPath()
	var data map[string]any
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &data)
	}
	if data == nil {
		data = map[string]any{}
	}
	data["api_key"] = strings.TrimSpace(key)
	b, _ := json.MarshalIndent(data, "", "  ")
	return os.WriteFile(p, b, 0o600)
}

// looksOff reports a key that does not match the known format. It is only a
// hint: the request is still made, because Hubcap may change the format.
func looksOff(key string) bool { return !KeyFormat.MatchString(key) }

const formatHint = " Hubcap keys start with smm_ and are 100 characters long."

// FetchStats asks Hubcap about a key and its daily usage.
//
// Only a 401/403 means the key was rejected. A timeout, a DNS/TLS failure, a
// 5xx or a Cloudflare page means Hubcap could not be reached, and the key may
// be perfectly fine; the UI must not blame the key for that.
func FetchStats(ctx context.Context, key string) StatsResult {
	key = strings.TrimSpace(key)
	out := StatsResult{KeyURL: KeyPage}
	if key == "" {
		out.Status, out.Message = "nokey", "No Hubcap API key is saved yet."
		return out
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, APIBase+"/user/stats?api_key="+url.QueryEscape(key), nil)
	if err != nil {
		out.Status, out.Message = KindUnreachable, "The request could not be built."
		return out
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		out.Status = KindUnreachable
		out.Message = "Could not reach Hubcap. Check your internet connection and try again."
		return out
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		out.Status = KindRejected
		out.Message = "Hubcap rejected this API key. It may have expired or been deleted."
		if looksOff(key) {
			out.Message += formatHint
		}
		return out
	case resp.StatusCode == http.StatusTooManyRequests:
		out.Status = KindUnreachable // not a key problem
		out.Message = "Hubcap is rate limiting requests right now. Try again in a minute."
		return out
	case resp.StatusCode != http.StatusOK:
		out.Status = KindUnreachable
		out.Message = fmt.Sprintf("Hubcap answered with HTTP %d. Try again later.", resp.StatusCode)
		return out
	}
	var s Stats
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&s); err != nil {
		out.Status, out.Message = KindUnreachable, "Hubcap sent an unreadable answer."
		return out
	}
	out.Status, out.Stats = "ok", &s
	return out
}

func toolDir(tool string) (dir, name string, err error) {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "", "steamtools":
		return filepath.Join("config", "stplug-in"), "SteamTools", nil
	case "opensteamtool", "ryuu opensteamtool":
		return filepath.Join("config", "lua"), "OpenSteamTool", nil
	}
	return "", "", fmt.Errorf("unknown apply tool %q", tool)
}

// Apply downloads the manifest archive for appID and copies its .manifest
// files to depotcache and .lua files to the chosen tool's Lua folder.
func Apply(ctx context.Context, appID int, steamRoot, tool, key string) (Result, error) {
	res := Result{AppID: appID, Tool: tool}
	key = strings.TrimSpace(key)
	if key == "" {
		return res, fail(KindRejected, "No Hubcap API key is set. Add one in Tools or Settings.")
	}
	if st, err := os.Stat(steamRoot); err != nil || !st.IsDir() {
		return res, fail(KindOther, "The Steam folder was not found")
	}
	luaRel, canonical, err := toolDir(tool)
	if err != nil {
		return res, fail(KindOther, "%s", err.Error())
	}
	res.Tool = canonical
	res.DepotCache = filepath.Join(steamRoot, "depotcache")
	res.LuaDir = filepath.Join(steamRoot, luaRel)
	if err := os.MkdirAll(res.DepotCache, 0o755); err != nil {
		return res, fail(KindOther, "the depotcache folder could not be created: %v", err)
	}
	if err := os.MkdirAll(res.LuaDir, 0o755); err != nil {
		return res, fail(KindOther, "the Lua folder could not be created: %v", err)
	}

	u := fmt.Sprintf("%s/manifest/%d?api_key=%s", APIBase, appID, url.QueryEscape(key))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return res, fail(KindOther, "the request could not be built")
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := (&http.Client{Timeout: 3 * time.Minute}).Do(req)
	if err != nil {
		return res, fail(KindUnreachable, "Could not reach Hubcap. Check your internet connection and try again.")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		msg := "Hubcap rejected this API key. It may have expired or been deleted."
		if looksOff(key) {
			msg += formatHint
		}
		return res, fail(KindRejected, "%s", msg)
	case http.StatusNotFound:
		return res, fail(KindNotFound, "No manifest is available for this game on Hubcap.")
	case http.StatusTooManyRequests:
		return res, fail(KindLimit, "The daily limit for this Hubcap key has been reached. Try again tomorrow.")
	default:
		return res, fail(KindOther, "Hubcap answered with HTTP %d.", resp.StatusCode)
	}

	tmp, err := os.CreateTemp("", "steamlookup-hubcap-*.zip")
	if err != nil {
		return res, fail(KindOther, "a temporary file could not be created: %v", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, 512<<20)); err != nil {
		tmp.Close()
		return res, fail(KindUnreachable, "The download was interrupted. Try again.")
	}
	if err := tmp.Close(); err != nil {
		return res, fail(KindOther, "a temporary file could not be written: %v", err)
	}
	zr, err := zip.OpenReader(tmp.Name())
	if err != nil {
		return res, fail(KindOther, "the downloaded manifest archive is damaged")
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(f.Name)
		var dest string
		switch strings.ToLower(filepath.Ext(base)) {
		case ".manifest":
			dest = filepath.Join(res.DepotCache, base)
			res.Manifests++
		case ".lua":
			dest = filepath.Join(res.LuaDir, base)
			res.Luas++
		default:
			continue
		}
		if err := copyZipFile(f, dest); err != nil {
			return res, fail(KindOther, "%s could not be written: %v", base, err)
		}
	}
	if res.Manifests == 0 && res.Luas == 0 {
		return res, fail(KindOther, "the archive contained no .manifest or .lua files")
	}
	return res, nil
}

func copyZipFile(f *zip.File, dest string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	w, err := os.Create(dest)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, rc)
	cerr := w.Close()
	if err != nil {
		return err
	}
	return cerr
}

// AsError reports the kind of an apply failure.
func AsError(err error) (kind string, ok bool) {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind, true
	}
	return "", false
}