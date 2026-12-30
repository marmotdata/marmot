package elasticsearch

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// With several addresses one node that never answers costs time and not the run, whichever node is asked first.
func TestOneSilentNodeOfTwoDoesNotEndTheRun(t *testing.T) {
	defer func(limit time.Duration) { answerTimeout = limit }(answerTimeout)
	answerTimeout = 200 * time.Millisecond

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c) }()
		}
	}()
	well := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `{"cluster_name":"c","version":{"number":"8.12.0"}}`)
		case "/_cat/indices":
			_, _ = io.WriteString(w, `[{"index":"logs","health":"green","status":"open"}]`)
		default:
			_, _ = io.WriteString(w, "{}")
		}
	}))
	defer well.Close()

	// Which node is asked first depends on the client, on chance or on the order, so one run proves nothing.
	for i := range 10 {
		addresses := []any{"http://" + silent.Addr().String(), well.URL}
		if i%2 == 1 {
			slices.Reverse(addresses)
		}
		raw := pluginsdk.RawConfig{"addresses": addresses}
		source := &Source{}
		if _, err := source.Validate(raw); err != nil {
			t.Fatal(err)
		}
		result, err := source.Discover(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Assets) != 1 {
			t.Fatalf("%d indices of 1", len(result.Assets))
		}
	}
}
