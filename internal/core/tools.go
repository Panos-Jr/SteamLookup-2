package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"steamlookup/internal/local"
	"steamlookup/internal/netx"
)

// RestartSteam closes Steam the way its own Exit command does and starts it again.
func (c *Core) RestartSteam() error {
	dir := local.SteamDir(c.Settings().SteamDir)
	exe := filepath.Join(dir, "steam.exe")
	if _, err := os.Stat(exe); dir == "" || err != nil {
		return errors.New("steam.exe was not found. Set the Steam folder in Settings")
	}
	if steamRunning() {
		cmd := exec.Command(exe, "-shutdown")
		detach(cmd)
		if err := cmd.Run(); err != nil {
			return errors.New("Steam could not be closed: " + err.Error())
		}
		for end := time.Now().Add(25 * time.Second); steamRunning(); time.Sleep(500 * time.Millisecond) {
			if time.Now().After(end) {
				return errors.New("Steam did not close. A game or download may still be running")
			}
		}
	}
	cmd := exec.Command(exe)
	cmd.Dir = dir
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return errors.New("Steam could not be started: " + err.Error())
	}
	return cmd.Process.Release()
}

func steamRunning() bool {
	cmd := exec.Command("tasklist", "/FI", "IMAGENAME eq steam.exe", "/NH")
	detach(cmd)
	out, err := cmd.Output()
	return err == nil && strings.Contains(strings.ToLower(string(out)), "steam.exe")
}

// NewerVersion returns the version published in the repository when it is newer
// than current, else "".
func (c *Core) NewerVersion(current string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	b, _, err := c.net.Get(ctx, netx.Request{URL: "https://raw.githubusercontent.com/Panos-Jr/SteamLookup/main/version.txt", TTL: 6 * time.Hour, UA: netx.AppUA})
	if v := strings.TrimSpace(string(b)); err == nil && len(v) < 24 && versionLess(current, v) {
		return v
	}
	return ""
}

func versionLess(a, b string) bool {
	p := func(s string) (n [3]int) {
		s, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(s), "v"), " ")
		for i, x := range strings.SplitN(s, ".", 3) {
			n[i], _ = strconv.Atoi(x)
		}
		return
	}
	x, y := p(a), p(b)
	for i := range x {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return false
}
