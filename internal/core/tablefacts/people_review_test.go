package tablefacts

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A first name among the columns makes the whole table one about people, of which only plain kinds are asked for.
func TestReviewATableWithAFirstNameIsReadForItsKindsAlone(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.named("jobs", "status", "état", "prénom", "salário")
	b.exec(`UPDATE shop.jobs SET status = 'open'`)
	for range 3 {
		b.check()
	}
	for _, s := range b.source.asked {
		for _, c := range []string{"état", "prénom", "salário"} {
			assert.NotContains(t, s, c)
		}
	}
	got := b.facts(a)
	for _, c := range []string{"état", "prénom", "salário"} {
		assert.NotContains(t, got, c)
	}
}
