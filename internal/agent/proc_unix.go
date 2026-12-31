//go:build unix

package agent

import (
	"os/exec"
	"syscall"
	"time"
)

// group puts the agent in its own process group so stopping it also stops
// everything it started.
func group(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.WaitDelay = 5 * time.Second
}

func kill(c *exec.Cmd) {
	if c.Process == nil {
		return
	}
	pid := c.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	time.AfterFunc(5*time.Second, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
}
