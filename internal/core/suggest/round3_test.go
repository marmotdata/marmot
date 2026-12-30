package suggest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestTwentyFiveBlindDockerHosts is the third round, by someone who built none of it. Its truth is blind3_truth.yaml, committed before the engine was read. The bar, fixed beforehand: at most 1 wrong offer and at least 85% of the 36 wanted ones. The blind run failed it with 4 wrong and 4 missed. The engine was mended after that, so passing here is no blind result.
func TestTwentyFiveBlindDockerHosts(t *testing.T) {
	wrong, missed := judgeHosts(t, "testdata/docker_hosts3.yaml", 25)
	assert.LessOrEqual(t, len(wrong), 1)
	assert.LessOrEqual(t, len(missed), 5)
}
