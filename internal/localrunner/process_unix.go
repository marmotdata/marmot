//go:build unix

package localrunner

import (
	"os"
	"os/exec"
	"syscall"
)

// ownGroup starts cmd as the leader of a process group of its own.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	dieWithParent(cmd.SysProcAttr)
}

// killGroup kills every process in the group pid leads.
func killGroup(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

func askToStop(p *os.Process) error { return p.Signal(syscall.SIGTERM) }

// killOwnGroup ends this process and everything it started, if it leads a group of its own. It does not return in that case.
func killOwnGroup() {
	if syscall.Getpgrp() == os.Getpid() {
		killGroup(os.Getpid())
		select {}
	}
}
