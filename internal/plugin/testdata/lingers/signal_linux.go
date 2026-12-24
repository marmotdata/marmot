package main

import (
	"os"
	"syscall"
)

// outliveParent turns off the signal Linux sends the plugin when its host dies, so a test sees what happens on a system that has none.
func outliveParent() {
	if os.Getenv("TEST_WITHOUT_PARENT_DEATH_SIGNAL") != "" {
		if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_PDEATHSIG, 0, 0); errno != 0 {
			panic(errno)
		}
	}
}
