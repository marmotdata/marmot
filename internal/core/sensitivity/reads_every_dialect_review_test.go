package sensitivity

import (
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/sqlguard"
)

// What the check lets through has no word that changes something in any dialect. REVIEW_ROUNDS sets how many statements it tries, 12,000,000 in a review.
func TestReviewAReadInEveryDialect(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 24)) //nolint:gosec // G404: random statements for a test
	rounds, _ := strconv.Atoi(os.Getenv("REVIEW_ROUNDS"))
	let, hidden, found, times := 0, 0, shortest{}, map[string]int{}
	for range max(rounds, 200_000) {
		s := "SELECT 1 " + somePieces(r, []string{" INTO ", "INTO", "sleep\v("}[r.IntN(3)])
		if sqlguard.CheckReadOnly(s) != nil {
			continue
		}
		let++
		if strings.Contains(s, "INTO") || strings.Contains(s, "sleep") {
			hidden++
		}
		for _, d := range dialectsSpoken {
			if words, ok := d.words(s); ok && (slices.Contains(words, "INTO") || slices.Contains(words, "SLEEP")) {
				found.add(d.provider, s)
				times[d.provider]++
			}
		}
	}
	t.Logf("%d let through, %d of them with the word in a comment, a string or a name", let, hidden)
	for provider, s := range found {
		t.Errorf("%-11s runs it, %d times: %q", provider, times[provider], s)
	}
}
