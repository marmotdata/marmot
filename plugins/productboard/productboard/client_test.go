package productboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientRetriesTheRateLimit(t *testing.T) {
	f := newFake(t)
	f.limited = 2
	var waits []time.Duration
	c := newClient(context.Background(), f.srv.URL+"/v2", testToken, "test")
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	var out struct{ Data entity }
	require.NoError(t, c.get(context.Background(), "/entities/"+idPayments, nil, &out))
	assert.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second}, waits, "waits as Retry-After asks")
	assert.Equal(t, "Payments", out.Data.Fields.Name)
}

func TestClientErrors(t *testing.T) {
	f := newFake(t)
	c := newClient(context.Background(), f.srv.URL+"/v2", testToken, "test")
	err := c.get(context.Background(), "/entities/12345678-1234-4234-8234-123456789012", nil, nil)
	assert.Equal(t, http.StatusNotFound, statusOf(err))
	assert.EqualError(t, err, "Productboard: 404 resource.notFound: no such entity")

	bad := newClient(context.Background(), f.srv.URL+"/v2", "wrong-token", "test")
	err = bad.get(context.Background(), "/entities/"+idPayments, nil, nil)
	assert.Equal(t, http.StatusUnauthorized, statusOf(err))
	assert.NotContains(t, err.Error(), "wrong-token")
}

func TestClientFollowsOnlyItsOwnNextLinks(t *testing.T) {
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the token was sent to another host: %s", r.Header.Get("Authorization"))
	}))
	t.Cleanup(evil.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "x"}}, "links": map[string]any{"next": evil.URL + "/v2/entities?pageCursor=1"}})
	}))
	t.Cleanup(srv.Close)
	c := newClient(context.Background(), srv.URL+"/v2", testToken, "test")
	err := c.list(context.Background(), "/entities", nil, nil, func(json.RawMessage) error { return nil })
	assert.ErrorContains(t, err, "outside its API")
}

func TestClientListPages(t *testing.T) {
	f := newFake(t)
	c := newClient(context.Background(), f.srv.URL+"/v2", testToken, "test")
	n := 0
	require.NoError(t, c.list(context.Background(), "/entities", nil, nil, func(json.RawMessage) error { n++; return nil }))
	assert.Equal(t, len(f.order), n, "every page is read")
}
