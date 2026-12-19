package sandbox

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckFailureSaysHowTheCheckEndedAndWhatItWrote(t *testing.T) {
	assert.EqualError(t, checkFailure(errors.New("signal: abort trap"), ""), "signal: abort trap, with nothing on its standard error")
	assert.EqualError(t, checkFailure(errors.New("exit status 1"), launcherPrefix+"reading /etc/passwd was allowed\n"), "exit status 1: reading /etc/passwd was allowed")
	assert.EqualError(t, checkFailure(nil, "dyld[42]: Library not loaded\n  Reason: denied\n"), "it ended without reporting that the sandbox holds: dyld[42]: Library not loaded Reason: denied")

	long := checkFailure(errors.New("exit status 2"), strings.Repeat("x", 3*maxCheckOutput)).Error()
	assert.Equal(t, "exit status 2: "+strings.Repeat("x", maxCheckOutput)+"...", long)
}
