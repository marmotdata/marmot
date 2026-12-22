//go:build !unix

package localrunner

import (
	"os"
	"os/exec"
)

func ownGroup(*exec.Cmd) {}

func killGroup(int) {}

func askToStop(p *os.Process) error { return p.Kill() }

func killOwnGroup() {}
