//go:build unix && !linux

package localrunner

import "syscall"

func dieWithParent(*syscall.SysProcAttr) {}
