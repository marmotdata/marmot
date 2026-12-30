package collibra

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Collibra leaves communities a user may not view out of the list without an error.
func TestTester_AConfiguredCommunityTheLoginNoLongerSees(t *testing.T) {
	f := shopFake()
	cfg := shopConfig(f.server(t).URL)
	assert.NotEmpty(t, discover(t, f, cfg).Assets)

	f.communities, f.domains = nil, nil
	result, err := (&Source{}).Discover(t.Context(), cfg)
	if err == nil && len(result.NotRead) == 0 {
		assert.Failf(t, "neither failed nor named", "the pipeline names two communities, none is there: %d assets, no error, nothing named", len(result.Assets))
	}
}

func TestTester_OneOfTheConfiguredCommunitiesIsHidden(t *testing.T) {
	f := shopFake()
	cfg := shopConfig(f.server(t).URL)
	cfg["communities"] = []any{"Finance", "People"}
	whole := discover(t, f, cfg)

	f.communities = f.communities[:2]
	result, err := (&Source{}).Discover(t.Context(), cfg)
	if err == nil && len(result.NotRead) == 0 {
		assert.Failf(t, "neither failed nor named", "People is hidden: %d assets instead of %d, no error, nothing named", len(result.Assets), len(whole.Assets))
	}
}
