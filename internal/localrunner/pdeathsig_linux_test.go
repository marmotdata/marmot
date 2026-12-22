package localrunner

import (
	"os"

	"golang.org/x/sys/unix"
)

// withoutParentDeath turns off, in the child, the signal Linux sends it when the server dies, so a test sees what the pipe does alone, as on a system without that signal. It runs on the main thread, which the signal is set for.
const withoutParentDeath = "TEST_WITHOUT_PARENT_DEATH_SIGNAL"

func init() {
	if os.Getenv(withoutParentDeath) != "" && len(os.Args) == 3 && os.Args[2] == CommandName {
		if err := unix.Prctl(unix.PR_SET_PDEATHSIG, 0, 0, 0, 0); err != nil {
			panic(err)
		}
	}
}
