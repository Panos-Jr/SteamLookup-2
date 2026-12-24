package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"steamlookup/internal/hubcap"
	"steamlookup/internal/local"
	"steamlookup/internal/ost"
	"steamlookup/internal/sources"
)

// ApplyReply is the outcome of applying a Hubcap manifest. It has no error
// return on purpose: the interface needs the status to tell a rejected key
// from a bad connection and to show the right link.
type ApplyReply struct {
	OK      bool          `json:"ok"`
	Status  string        `json:"status"` // ok | rejected | unreachable | notfound | limit | error
	Message string        `json:"message,omitempty"`
	KeyURL  string        `json:"keyUrl"`
	Result  hubcap.Result `json:"result"`
}

// RemoveReply is the outcome of removing a manifest.
type RemoveReply struct {
	OK      bool     `json:"ok"`
	Message string   `json:"message"`
	Removed int      `json:"removed"`
	Failed  []string `json:"failed,omitempty"`
}

func (c *Core) ApplyManifest(appid int, tool string, restart bool) ApplyReply {
	s := c.Settings()
	if tool == "" {
		tool = s.ApplyTool
	}
	if tool == "" {
		tool = "SteamTools"
	}
	reply := ApplyReply{KeyURL: hubcap.KeyPage}
	root := local.SteamDir(s.SteamDir)
	if root == "" {
		reply.Status, reply.Message = hubcap.KindOther, "The Steam folder was not found. Set it in Settings."
		return reply
	}
	key := s.HubcapKey
	if key == "" {
		key = hubcap.LoadKey()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := hubcap.Apply(ctx, appid, root, tool, key)
	reply.Result = res
	if err != nil {
		kind := hubcap.KindOther
		var he *hubcap.Error
		if errors.As(err, &he) {
			kind = he.Kind
		}
		reply.Status, reply.Message = kind, err.Error()
		return reply
	}
	name := c.appliedName(appid)
	if g := c.game(appid); g != nil {
		name = g.Name
	}
	if name == "" {
		name = c.trackerName(appid)
	}
	c.rememberApplied(appid, name, res.Tool)
	if restart {
		if err := c.RestartSteam(); err != nil {
			reply.Message = "Manifest applied, but Steam could not be restarted: " + err.Error()
		}
	}
	reply.OK, reply.Status = true, "ok"
	return reply
}

// RemoveManifest deletes the manifest, Lua and cache files of one game. It
// uses the same six folders, file-name pattern and error handling as
// remove_game_files() in the original SteamLookup.
func (c *Core) RemoveManifest(appid int) RemoveReply {
	reply := RemoveReply{}
	root := local.SteamDir(c.Settings().SteamDir)
	if root == "" {
		reply.Message = "The Steam folder was not found. Set it in Settings."
		return reply
	}
	removed, failed, err := hubcap.RemoveGame(root, appid)
	reply.Removed, reply.Failed = removed, failed
	if err != nil {
		reply.Message = err.Error()
		return reply
	}
	if len(failed) > 0 {
		reply.Message = fmt.Sprintf("Removed %d file(s); %d could not be deleted: %s", removed, len(failed), failed[0])
		return reply
	}
	c.forgetApplied(appid)
	reply.OK = true
	if removed == 0 {
		reply.Message = "No manifest files were found for this game."
	} else {
		reply.Message = fmt.Sprintf("Removed %d file(s).", removed)
	}
	return reply
}

// HubcapStats returns the usage summary for the saved key.
func (c *Core) HubcapStats() hubcap.StatsResult {
	key := c.Settings().HubcapKey
	if key == "" {
		key = hubcap.LoadKey()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return hubcap.FetchStats(ctx, key)
}

// OSTExeCandidates lists the programs in the game folder so the user can pick
// the one that starts the game.
func (c *Core) OSTExeCandidates(appid int) ([]ost.ExeCandidate, error) {
	d := c.gameDir(appid, c.appliedName(appid))
	if d == "" {
		return nil, errors.New("the game folder could not be found. Start the game once so Steam creates it, or install it first")
	}
	return ost.FindGameExes(d), nil
}

// OSTDeploy installs the bypass using the first suitable executable.
func (c *Core) OSTDeploy(appid int) (string, error) { return c.OSTDeployExe(appid, "") }

// OSTDeployExe installs the bypass next to a chosen executable.
func (c *Core) OSTDeployExe(appid int, exe string) (string, error) {
	d := c.gameDir(appid, c.appliedName(appid))
	if d == "" {
		return "", errors.New("the game folder could not be found. Start the game once so Steam creates it, or install it first")
	}
	return ost.Deploy(d, ost.FindAssets(""), exe)
}

func (c *Core) OSTRemove(appid int) (string, error) {
	d := c.gameDir(appid, c.appliedName(appid))
	if d == "" {
		return "", errors.New("the game folder could not be found")
	}
	return ost.Remove(d)
}

func (c *Core) OSTLaunch(appid int) error {
	d := c.gameDir(appid, c.appliedName(appid))
	if d == "" {
		return errors.New("the game folder could not be found")
	}
	return ost.Launch(d, local.SteamDir(c.Settings().SteamDir))
}

func (c *Core) OSTInstall() (string, error) {
	root := local.SteamDir(c.Settings().SteamDir)
	if root == "" {
		return "", errors.New("the Steam folder was not found. Set it in Settings")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	msg, err := ost.InstallRelease(ctx, root)
	if err == nil {
		_ = c.RestartSteam()
	}
	return msg, err
}

// OSTStatus reports where OpenSteamTool.dll is and whether it is active.
func (c *Core) OSTStatus() ost.OSTStatus {
	root := local.SteamDir(c.Settings().SteamDir)
	if root == "" {
		return ost.OSTStatus{}
	}
	return ost.FindOST(root)
}

// OSTSetEnabled turns OpenSteamTool on or off by renaming its DLL.
func (c *Core) OSTSetEnabled(on bool) (string, error) {
	root := local.SteamDir(c.Settings().SteamDir)
	if root == "" {
		return "", errors.New("the Steam folder was not found. Set it in Settings")
	}
	return ost.SetEnabled(root, on)
}

func (c *Core) OSTAssetsStatus() ost.Assets { return ost.FindAssets("") }

func (c *Core) CloudRedirectInstall() (string, error) {
	root := local.SteamDir(c.Settings().SteamDir)
	if root == "" {
		return "", errors.New("the Steam folder was not found. Set it in Settings")
	}
	a := ost.FindCloudAssets("")
	if _, err := ost.CopyCloudRedirect(root, a); err != nil {
		return "", err
	}
	_ = c.RestartSteam()
	if err := ost.LaunchCloudRedirect(a); err != nil {
		return "cloud_redirect.dll was copied, but CloudRedirect.exe could not be started: " + err.Error(), nil
	}
	return "Installed cloud_redirect.dll and started CloudRedirect.exe.", nil
}

func (c *Core) CloudRedirectRemove() (string, error) {
	root := local.SteamDir(c.Settings().SteamDir)
	if root == "" {
		return "", errors.New("the Steam folder was not found. Set it in Settings")
	}
	return ost.RemoveCloudRedirect(root)
}

func (c *Core) DownloadSources(appid int, name string) []sources.Result {
	if name == "" {
		if g := c.game(appid); g != nil {
			name = g.Name
		}
	}
	if name == "" {
		return []sources.Result{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return sources.CheckAll(ctx, name)
}