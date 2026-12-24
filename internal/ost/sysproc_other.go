//go:build !windows

package ost

import "os/exec"

func detach(*exec.Cmd) {}