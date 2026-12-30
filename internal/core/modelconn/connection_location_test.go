package modelconn

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestWhereAConnectionRunsIsStoredAsDeclared(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	in := ollamaInput("Local")
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	assert.Empty(t, c.Location, "a local address does not declare a local model")
	assert.Equal(t, LocationLocal, c.LocationSuggested)
	assert.NotEmpty(t, c.LocationReason)

	in.Location = " local "
	c, err = s.Update(ctx, c.ID, in)
	require.NoError(t, err)
	assert.Equal(t, LocationLocal, c.Location)
	got, err := s.Get(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, *c, *got)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"location":"local"`)
	assert.Contains(t, string(raw), `"location_suggested":"local"`)

	in.Location, in.Name = "private", "Bedrock"
	c, err = s.Create(ctx, in, "admin")
	require.NoError(t, err)
	assert.Equal(t, LocationPrivate, c.Location)

	for _, l := range []Location{"Local", "somewhere", "on-prem"} {
		in.Location = l
		_, err = s.Update(ctx, c.ID, in)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr)
		assert.Equal(t, "location", verr.Field)
	}
}

func TestTheGateGoesByTheStoredLocation(t *testing.T) {
	s := newService(t, false)
	s.SetClassifier(kindClassifier{})
	in := ollamaInput("Local")
	c, err := s.Create(t.Context(), in, "admin")
	require.NoError(t, err)
	open := func() error {
		_, err := s.Open(t.Context(), Opening{Use: UseAgent, Run: c.ID, Holds: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read customers.email"}})
		return err
	}
	require.ErrorIs(t, open(), ErrSensitiveData, "nobody declared where it runs")
	in.Location = LocationLocal
	_, err = s.Update(t.Context(), c.ID, in)
	require.NoError(t, err)
	require.NoError(t, open())
	in.Location = LocationExternal
	_, err = s.Update(t.Context(), c.ID, in)
	require.NoError(t, err)
	require.ErrorIs(t, open(), ErrSensitiveData)
}

func TestTheCachedInputPriceIsStoredAndUsed(t *testing.T) {
	s := newService(t, false)
	price := func(f float64) *float64 { return &f }
	in := ollamaInput("Local")
	in.InputPricePerMTok, in.OutputPricePerMTok, in.CachedInputPricePerMTok = price(3), price(15), price(0.3)
	c, err := s.Create(t.Context(), in, "admin")
	require.NoError(t, err)
	require.NotNil(t, c.CachedInputPricePerMTok)
	assert.Equal(t, 0.3, *c.CachedInputPricePerMTok) //nolint:testifylint // read back as it was typed

	// 1M input of which 400k were written to the cache and 500k read from it: 100k at 3, 400k at 3.75, 500k at 0.3
	cost, ok := c.Cost(llm.TokenUsage{Input: 1_000_000, CacheWrite: 400_000, CacheRead: 500_000})
	require.True(t, ok)
	assert.InDelta(t, 1.95, cost, 1e-9)

	in.CachedInputPricePerMTok = nil
	c, err = s.Update(t.Context(), c.ID, in)
	require.NoError(t, err)
	assert.Nil(t, c.CachedInputPricePerMTok)

	in.CachedInputPricePerMTok = price(-1)
	_, err = s.Update(t.Context(), c.ID, in)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, "cached_input_price_per_mtok", verr.Field)
}
