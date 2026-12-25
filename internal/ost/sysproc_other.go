
//go:build !windows

package ost

import (
	"errors"
	"os/exec"
)

func detach(cmd *exec.Cmd) {
	// No Windows-specific process flags on other platforms.
}

func noWindow(cmd *exec.Cmd) {
	// No Windows console-window handling on other platforms.
}

func listProcessNames() ([]string, error) {
	return nil, errors.New("process enumeration is only implemented on Windows")
}

func killSteamProcess() error {
	return errors.New("Steam process termination is only implemented on Windows")
}
