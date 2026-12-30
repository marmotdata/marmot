package actions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A quotation mark of another kind closes the name for whoever reads it, so one asset is read as two.
func TestTesterNoQuotationMarkInANameEndsIt(t *testing.T) {
	for _, name := range []string{"web＂ and ＂checkout", "web” and “checkout", `web" and "checkout`} {
		assert.NotRegexp(t, "[＂”“].* and ", dependsOn(t, name))
		assert.NotEqual(t, dependsOn(t, "web", "checkout"), dependsOn(t, name))
	}
}
