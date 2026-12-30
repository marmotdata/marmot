package land

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestABrokenWalkGivesNoCounts(t *testing.T) {
	lots := slices.Repeat([]int{0}, 5*together)
	lots[2*together] = 1
	assert.Panics(t, func() {
		follow(&web{walkers: make([]*walker, walkers)}, lots, func(_ *walker, some []int) {
			if slices.Contains(some, 1) {
				panic("broken")
			}
		})
	})
}
