package modelconn

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelusage"
)

func TestTestingAConnectionIsRecordedAsUsage(t *testing.T) {
	s := newService(t, false)
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"model":"answered","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	in := ollamaInput("Hosted")
	price := 1.0
	in.BaseURL, in.InputPricePerMTok, in.OutputPricePerMTok = srv.URL+"/v1", &price, &price
	in.Location = LocationPrivate
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	res, err := s.Test(ctx, c.ID, testUser)
	require.NoError(t, err)
	assert.True(t, res.OK, res.Message)

	in.Name = "Not saved"
	res, err = s.TestInput(ctx, in, "", testUser)
	require.NoError(t, err)
	assert.True(t, res.OK, res.Message)

	got, err := s.Usage().Models(ctx, modelusage.Filter{Month: time.Now(), UserID: testUser})
	require.NoError(t, err)
	require.Len(t, got, 2)
	for i, want := range [][]any{{c.ID, "Hosted"}, {"", "Not saved"}} {
		assert.Equal(t, want, []any{got[i].ConnectionID, got[i].Name})
		assert.Equal(t, []any{"run", "private", "answered", int64(20), int64(2)}, []any{got[i].Slot, got[i].Location, got[i].Model, got[i].InputTokens, got[i].OutputTokens})
		assert.InDelta(t, 0.000022, *got[i].CostUSD, 1e-12)
	}
	uses, err := s.Usage().TotalsBy(ctx, modelusage.ByUse, modelusage.Filter{Month: time.Now()})
	require.NoError(t, err)
	assert.Equal(t, int64(2), uses["test"].Calls)
}

// The rule on sensitive data never stands in the way of a test, because it sends none.
func TestAConnectionThatMayHaveNothingSensitiveCanBeTested(t *testing.T) {
	s := newService(t, false)
	m := &llmtest.Recorder{}
	require.NoError(t, s.AddProvided(Provided{Connection: member("hosted", LocationExternal), Build: func(Purpose) (llm.ChatModel, error) { return m, nil }}))
	require.NoError(t, s.settings.Set(t.Context(), SensitiveDataKey, SensitiveData{Allowed: AllowedLocal}, ""))
	res, err := s.Test(t.Context(), "hosted", "")
	require.NoError(t, err)
	assert.True(t, res.OK, res.Message)
	require.Len(t, m.Requests(), 1)
	assert.Equal(t, testSystem, m.Requests()[0].System)
	assert.Equal(t, llm.Turn{Text: testQuestion}, m.Requests()[0].Turn)
}
