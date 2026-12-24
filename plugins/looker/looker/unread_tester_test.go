package looker

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Looker leaves out folders and models an API key may not see without an error.
func TestTester_AConfiguredFolderOrModelTheKeyNoLongerSees(t *testing.T) {
	for name, c := range map[string]struct {
		config map[string]any
		route  string
		answer string
	}{
		"folder": {map[string]any{"folders": []string{"Finance"}}, "GET /folders", `[{"id":"1","name":"Shared","is_shared_root":true}]`},
		"model":  {map[string]any{"models": []string{"shop"}}, "GET /lookml_models", `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			whole, err := f.source().Discover(t.Context(), f.config(c.config))
			require.NoError(t, err)
			f.set(c.route, j(c.answer))
			result, err := f.source().Discover(t.Context(), f.config(c.config))
			if err == nil && len(result.NotRead) == 0 {
				assert.Failf(t, "neither failed nor named", "the pipeline names it and it isn't there: %d assets instead of %d, no error, nothing named", len(result.Assets), len(whole.Assets))
			}
		})
	}
}

func TestTester_AKeyThatSeesNoFolder(t *testing.T) {
	f := newFake(t)
	f.set("GET /folders", j(`[]`))
	result, err := f.source().Discover(t.Context(), f.config(nil))
	if err == nil && len(result.NotRead) == 0 {
		assert.Failf(t, "neither failed nor named", "%d assets, no error", len(result.Assets))
	}
}
