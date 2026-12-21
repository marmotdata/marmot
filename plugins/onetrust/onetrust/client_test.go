package onetrust

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValueStrings(t *testing.T) {
	for in, want := range map[string][]string{
		`"text"`:                  {"text"},
		`"  two\n lines "`:        {"two lines"},
		`{"id":"x","value":"EU"}`: {"EU"},
		`[{"id":"a","value":"A"},{"value":"B"},"A"]`: {"A", "B"},
		`{"id":"x"}`:   nil,
		`{"name":"N"}`: {"N"},
		`12`:           {"12"},
		`true`:         {"true"},
		`null`:         nil,
	} {
		assert.Equal(t, want, valueStrings(json.RawMessage(in)), in)
	}
}

func TestPeopleDropsEmailsAndIDs(t *testing.T) {
	r := record{"owner": json.RawMessage(`[{"id":"1","value":"Ana"},{"value":"ana@x.example"},{"value":"99999999-9999-4999-8999-000000000001"},{"id":"9"}]`)}
	assert.Equal(t, []string{"Ana"}, r.people("owner"))
}

func TestRecordReadsCustomFieldMaps(t *testing.T) {
	r := record{"selectFields": json.RawMessage(`{"customField1":{"value":"S"}}`), "textFields": json.RawMessage(`{"customField2":"T"}`)}
	assert.Equal(t, "S", r.str("customField1"))
	assert.Equal(t, "T", r.str("customField2"))
	assert.Equal(t, "", r.str(""))
}

func TestRetriesARateLimitAndRenewsAToken(t *testing.T) {
	var calls, tokens atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			n := tokens.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"t` + string(rune('0'+n)) + `","expires_in":3600}`))
			return
		}
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
		case 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			assert.Equal(t, "Bearer t2", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"data":[{"id":"a","name":"A"}],"meta":{"page":{"last":true}}}`))
		}
	}))
	defer srv.Close()
	c, err := newClient(context.Background(), srv.URL, "id", "secret")
	require.NoError(t, err)
	var slept time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
	got, err := c.listInventories(context.Background(), schemaVendors)
	require.NoError(t, err)
	assert.Equal(t, []inventorySummary{{ID: "a", Name: "A"}}, got)
	assert.Equal(t, int32(2), tokens.Load())
	assert.Equal(t, time.Second, slept)
}

func TestTokenIsReusedUntilItExpires(t *testing.T) {
	var tokens atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			tokens.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":600}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	c, err := newClient(context.Background(), srv.URL, "id", "secret")
	require.NoError(t, err)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	for range 3 {
		_, err = c.getSchema(context.Background(), schemaVendors)
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), tokens.Load())
	now = now.Add(10 * time.Minute)
	_, err = c.getSchema(context.Background(), schemaVendors)
	require.NoError(t, err)
	assert.Equal(t, int32(2), tokens.Load())
}

func TestPagingStopsWithoutMeta(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":600}`))
			return
		}
		calls.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"dataElement":{"name":"E"}}]}`))
	}))
	defer srv.Close()
	c, err := newClient(context.Background(), srv.URL, "id", "secret")
	require.NoError(t, err)
	got, err := c.listPersonalData(context.Background(), "x")
	require.NoError(t, err)
	assert.Len(t, got, 1)
	assert.Equal(t, int32(1), calls.Load())
}
