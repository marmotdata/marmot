package marmot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An error carries the server's code whichever type its status gives it, and none when the server gave none.
func TestErrorCode(t *testing.T) {
	var status int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	client, err := NewClient(ClientOptions{Host: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status        int
		body          string
		code, message string
	}{
		{http.StatusServiceUnavailable, `{"error":"Plugins are still loading","code":"starting"}`, "starting", "marmot: Plugins are still loading"},
		{http.StatusConflict, `{"error":"It runs elsewhere","code":"not_eligible"}`, "not_eligible", "marmot: It runs elsewhere"},
		{http.StatusNotFound, `{"error":"Pipeline not found","code":"not_found"}`, "not_found", "marmot: Pipeline not found"},
		{http.StatusUnauthorized, `{"error":"Unauthorized"}`, "", "marmot: Unauthorized"},
	} {
		status, body = tc.status, tc.body
		_, err := client.PipelineTools.Set(context.Background(), "p1", nil, nil)
		if err == nil || err.Error() != tc.message {
			t.Errorf("%d: error = %v, want %q", tc.status, err, tc.message)
		}
		if got := ErrorCode(fmt.Errorf("switching on tools: %w", err)); got != tc.code {
			t.Errorf("%d: code = %q, want %q", tc.status, got, tc.code)
		}
	}
	if got := ErrorCode(errors.New("something else")); got != "" {
		t.Errorf("code of another error = %q", got)
	}
	if got := ErrorCode(nil); got != "" {
		t.Errorf("code of no error = %q", got)
	}
}
