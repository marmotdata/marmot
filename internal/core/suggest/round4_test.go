package suggest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFortyBlindDockerHosts is the fourth round, by someone who built none of it. Its truth was committed before the engine was read. The bar, fixed beforehand: at most 1 wrong offer and at least 85% of the 55 wanted ones. The blind run failed it with 1 wrong and 11 missed.
func TestFortyBlindDockerHosts(t *testing.T) {
	wrong, missed := judgeHosts(t, "testdata/blind4_truth.yaml", 40)
	assert.LessOrEqual(t, len(wrong), 1)
	assert.LessOrEqual(t, len(missed), 8)
}
