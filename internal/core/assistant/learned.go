package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/learned"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const answerLearned fixedWords = "Answer with these numbers first, then link the page above if there is one. Do not say that Marmot does not do this."

// besideLearned is what follows a search of the documentation or a page of it that is about what Marmot works out by itself: how far it is, in the person's own numbers, read as them.
func besideLearned(ctx context.Context, tr *transport, asked string, pages ...string) (spoken, sensitivity.Origin) {
	if !learned.Asks(asked) && !slices.ContainsFunc(pages, learned.IsPage) {
		return nil, byMarmot
	}
	var known learned.Learned
	res, err := tr.do(ctx, http.MethodGet, "/api/v1/home/learned", nil)
	if err != nil || res.Status != http.StatusOK || json.Unmarshal(res.Body, &known) != nil {
		// The page still says what Marmot does
		if err != nil {
			log.Warn().Err(err).Msg("Could not read what was learned for an answer")
		}
		return nil, byMarmot
	}
	text := strings.Join(append([]string{known.Said()}, known.Named(func(s string) string { return s })...), "\n")
	return told("\n\n%s", inTag(text)).and(besideTag(answerLearned)), withAddresses(ctx, ofCatalog, text)
}
