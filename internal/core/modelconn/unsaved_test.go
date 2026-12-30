package modelconn

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A connection saved exactly as it was tested shows that test, and one that differs in anything is shown as not tested.
func TestSavingWhatWasTestedKeepsTheTest(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if down.Load() {
			http.Error(w, `{"error":{"message":"no such model"}}`, http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"model":"m","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	settings := func(name string) Input {
		in := ollamaInput(name)
		in.BaseURL, in.APIKey = srv.URL+"/v1", str("sk-one")
		return in
	}
	try := func(in Input, id string) {
		t.Helper()
		_, err := s.TestInput(ctx, in, id, "")
		require.NoError(t, err)
	}

	in := settings("Tested")
	try(in, "")
	c, err := s.Create(ctx, in, "admin")
	require.NoError(t, err)
	require.NotNil(t, c.LastTestOK)
	assert.True(t, *c.LastTestOK)
	assert.Contains(t, c.LastTestMessage, "The model answered.")
	assert.WithinDuration(t, time.Now(), *c.LastTestAt, time.Minute)
	stored, err := s.Get(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, c, stored)

	// Anything that differs from what was tested leaves it untested
	price := 3.0
	for name, change := range map[string]func(*Input){
		"name":           func(in *Input) { in.Name = "another name" },
		"model":          func(in *Input) { in.Model = "another" },
		"context tokens": func(in *Input) { in.ContextTokens = 40000 },
		"max output":     func(in *Input) { in.MaxOutputTokens = 100 },
		"effort":         func(in *Input) { in.Effort = "low" },
		"price":          func(in *Input) { in.InputPricePerMTok = &price },
		"base URL":       func(in *Input) { in.BaseURL += "/other" },
		"API key":        func(in *Input) { in.APIKey = str("sk-two") },
		"no API key":     func(in *Input) { in.APIKey = nil },
	} {
		in := settings("Changed " + name)
		try(in, "")
		change(&in)
		other, err := s.Create(ctx, in, "admin")
		require.NoError(t, err, name)
		assert.Nil(t, other.LastTestOK, name)
	}

	// An edit that keeps the stored key is tested with it and saved with it
	in.APIKey, in.Model = nil, "newer"
	try(in, c.ID)
	c, err = s.Update(ctx, c.ID, in)
	require.NoError(t, err)
	require.NotNil(t, c.LastTestOK)
	assert.True(t, *c.LastTestOK)

	// The test was used up by that save, so saving the same settings again later is not a new test
	c, err = s.Update(ctx, c.ID, in)
	require.NoError(t, err)
	assert.Nil(t, c.LastTestOK)

	// Tested with the stored key but saved without it
	try(in, c.ID)
	cleared := in
	cleared.ClearAPIKey = true
	c, err = s.Update(ctx, c.ID, cleared)
	require.NoError(t, err)
	assert.Nil(t, c.LastTestOK)

	// The latest test counts, also when an earlier one of the same settings passed
	last := settings("Broke")
	try(last, "")
	down.Store(true)
	try(last, "")
	broke, err := s.Create(ctx, last, "admin")
	require.NoError(t, err)
	require.NotNil(t, broke.LastTestOK)
	assert.False(t, *broke.LastTestOK)
}

func TestUnsavedTestsAreForgottenWithTime(t *testing.T) {
	var u unsavedTests
	in := ollamaInput("Old")
	u.remember(in, "sk", TestResult{OK: true})
	for id, old := range u.byID {
		old.at = time.Now().Add(-unsavedTestTTL - time.Second)
		u.byID[id] = old
	}
	_, ok := u.take(in, "sk")
	assert.False(t, ok)
	u.remember(in, "sk", TestResult{OK: true})
	for id, old := range u.byID {
		old.at = time.Now().Add(-unsavedTestTTL - time.Second)
		u.byID[id] = old
	}
	u.remember(ollamaInput("New"), "sk", TestResult{OK: true})
	assert.Len(t, u.byID, 1)
}
