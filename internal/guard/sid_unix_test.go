//go:build unix

package guard

import (
	"os/exec"
	"syscall"
)

func setsid(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
