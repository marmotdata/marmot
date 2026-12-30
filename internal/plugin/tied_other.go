//go:build !linux

package plugin

import "os/exec"

func tieToParent(*exec.Cmd) {}
