package plugin

import (
	"os/exec"
	"syscall"
)

// tieToParent has the kernel kill the plugin when this process dies.
func tieToParent(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
