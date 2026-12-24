package core

import (
	"os/exec"
	"syscall"
)

// detach hides console windows of helper programs.
func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000 /* CREATE_NO_WINDOW */}
}
