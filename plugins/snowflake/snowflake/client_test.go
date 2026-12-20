package snowflake

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fakeClient(t *testing.T, f *fakeSnowflake) *client {
	t.Helper()
	cfg, err := loadConfig(f.config(nil))
	require.NoError(t, err)
	c, err := testSource().newClient(context.Background(), cfg)
	require.NoError(t, err)
	return c
}

func TestClientPollsAnAsyncStatement(t *testing.T) {
	f := newFake(t)
	var polls atomic.Int32
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		switch req.Marker {
		case "slow":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "333334", "statementHandle": "h-1", "statementStatusUrl": "/api/v2/statements/h-1"})
			return true
		case "GET /api/v2/statements/h-1":
			if polls.Add(1) < 3 {
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "333334", "statementHandle": "h-1"})
				return true
			}
			writeResult(w, http.StatusOK, tbl("N:fixed", r("7")))
			return true
		}
		return false
	}
	res, err := fakeClient(t, f).exec(context.Background(), statement{SQL: "/* marmot:slow */ SELECT 7"})
	require.NoError(t, err)
	assert.Equal(t, "7", *res.Rows[0][0])
	assert.Equal(t, int32(3), polls.Load())
}

func TestClientReadsEveryPartition(t *testing.T) {
	f := newFake(t)
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		switch {
		case req.Marker == "big":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statementHandle": "h-2",
				"resultSetMetaData": map[string]any{
					"numRows": 3, "format": "jsonv2", "rowType": []column{{Name: "N", Type: "fixed"}},
					"partitionInfo": []map[string]any{{"rowCount": 1}, {"rowCount": 1}, {"rowCount": 1}},
				},
				"data": [][]*string{r("0")},
			})
			return true
		case req.Marker == "GET /api/v2/statements/h-2":
			n := strings.TrimPrefix(req.Query, "partition=")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": [][]*string{r(n)}})
			return true
		}
		return false
	}
	res, err := fakeClient(t, f).exec(context.Background(), statement{SQL: "/* marmot:big */ SELECT N"})
	require.NoError(t, err)
	require.Len(t, res.Rows, 3)
	assert.Equal(t, []string{"0", "1", "2"}, []string{*res.Rows[0][0], *res.Rows[1][0], *res.Rows[2][0]})
}

func TestClientCancelsWhenTheCallerStops(t *testing.T) {
	f := newFake(t)
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		if req.Marker == "many" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statementHandle": "h-3",
				"resultSetMetaData": map[string]any{
					"rowType": []column{{Name: "N", Type: "fixed"}}, "partitionInfo": []map[string]any{{"rowCount": 1}, {"rowCount": 1}},
				},
				"data": [][]*string{r("0")},
			})
			return true
		}
		return false
	}
	err := fakeClient(t, f).run(context.Background(), statement{SQL: "/* marmot:many */ SELECT N"}, func([]column, [][]*string) (bool, error) { return false, nil })
	require.NoError(t, err)
	assert.Equal(t, []string{"many", "POST /api/v2/statements/h-3/cancel"}, f.markers())
}

func TestClientRetriesThrottledRequestsAsTheSameRequest(t *testing.T) {
	f := newFake(t)
	var calls atomic.Int32
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		if calls.Add(1) <= 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		return false
	}
	_, err := fakeClient(t, f).exec(context.Background(), statement{SQL: "/* marmot:x */ SELECT 1"})
	require.NoError(t, err)
	reqs := f.requests()
	require.Len(t, reqs, 3)
	assert.False(t, reqs[0].Retry)
	assert.True(t, reqs[1].Retry)
	assert.True(t, reqs[2].Retry)
	id := func(q string) string {
		_, after, _ := strings.Cut(q, "requestId=")
		id, _, _ := strings.Cut(after, "&")
		return id
	}
	assert.Equal(t, id(reqs[0].Query), id(reqs[2].Query), "a retry keeps the request id so Snowflake runs the statement once")
}

func TestClientGivesUpAfterRepeatedThrottling(t *testing.T) {
	f := newFake(t)
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	}
	_, err := fakeClient(t, f).exec(context.Background(), statement{SQL: "/* marmot:x */ SELECT 1"})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusTooManyRequests, apiErr.Status)
	assert.Len(t, f.requests(), maxAttempts)
}

func TestClientSendsBindingsAndQueryTag(t *testing.T) {
	f := newFake(t)
	_, err := fakeClient(t, f).exec(context.Background(), statement{SQL: "/* marmot:x */ SELECT ?", Bindings: []binding{text("A")}, QueryTag: "marmot task_run:1 alice"})
	require.NoError(t, err)
	body := f.requests()[0].Body
	assert.Equal(t, map[string]binding{"1": {Type: "TEXT", Value: "A"}}, body.Bindings)
	assert.Equal(t, map[string]string{"query_tag": "marmot task_run:1 alice"}, body.Parameters)
	assert.Equal(t, 300, body.Timeout)
}

func TestConvert(t *testing.T) {
	cases := []struct {
		col  column
		in   string
		want any
	}{
		{column{Type: "fixed"}, "42", int64(42)},
		{column{Type: "fixed", Scale: 2}, "4.20", "4.20"},
		{column{Type: "real"}, "1.5", 1.5},
		{column{Type: "boolean"}, "true", true},
		{column{Type: "date"}, "19000", "2022-01-08"},
		{column{Type: "time"}, "3723.5", "01:02:03.5"},
		{column{Type: "timestamp_ntz"}, "1700000000.123000000", "2023-11-14T22:13:20.123Z"},
		{column{Type: "timestamp_tz"}, "1700000000.000000000 1500", "2023-11-14T23:13:20+01:00"},
		{column{Type: "text"}, "x", "x"},
	}
	for _, c := range cases {
		in := c.in
		assert.Equal(t, c.want, convert(c.col, &in), "%s %s", c.col.Type, c.in)
	}
	assert.Nil(t, convert(column{Type: "fixed"}, nil))
}

func TestIdentifiers(t *testing.T) {
	assert.Equal(t, `"SHOP"."My ""Schema"""."t"`, qualified("SHOP", `My "Schema"`, "t"))
	assert.Equal(t, []string{"SHOP", "My.Schema", `a"b`}, splitName(`SHOP."My.Schema"."a""b"`))
	assert.Equal(t, objectKey("A", "B", "C"), keyOf("A.B.C"))
	assert.Equal(t, "", keyOf("A.B"))
	assert.Equal(t, []string{"MY", "Mixed", "T"}, splitSQLName(`my."Mixed".t`))
}
