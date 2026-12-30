package elasticsearch

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The HTTP client itself waits for an answer without end.
func TestAServerThatNeverAnswersEndsTheWait(t *testing.T) {
	defer func(limit time.Duration) { answerTimeout = limit }(answerTimeout)
	answerTimeout = time.Second

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c) }()
		}
	}()

	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			start := time.Now()
			done := make(chan error, 1)
			go func() {
				_, err := discover(pluginsdk.RawConfig{"addresses": []any{scheme + "://" + listener.Addr().String()}, "tls_skip_verify": true})
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("no error from a server that never answered")
				}
				if time.Since(start) < 500*time.Millisecond {
					t.Fatalf("it never got to waiting: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("still waiting after 30 s")
			}
		})
	}
}

// The limit is on the start of an answer: a large one that is still arriving when it is over must come through whole.
func TestALargeAnswerThatIsStillArrivingIsNotCut(t *testing.T) {
	defer func(limit time.Duration) { answerTimeout = limit }(answerTimeout)
	answerTimeout = 500 * time.Millisecond

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Elastic-Product", "Elasticsearch")
		switch r.URL.Path {
		case "/":
			_, _ = io.WriteString(w, `{"cluster_name":"c","version":{"number":"8.12.0"}}`)
		case "/_cat/indices":
			_, _ = io.WriteString(w, "[")
			for i := range 10 {
				if i > 0 {
					_, _ = io.WriteString(w, ",")
				}
				_, _ = fmt.Fprintf(w, `{"index":"logs-%d","health":"green","status":"open"}`, i)
				_ = http.NewResponseController(w).Flush()
				time.Sleep(150 * time.Millisecond)
			}
			_, _ = io.WriteString(w, "]")
		default:
			_, _ = io.WriteString(w, "{}")
		}
	}))
	defer server.Close()

	result, err := discover(pluginsdk.RawConfig{"addresses": []any{server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Assets) != 10 {
		t.Fatalf("%d indices of 10", len(result.Assets))
	}
}

func discover(raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	s := &Source{}
	if _, err := s.Validate(raw); err != nil {
		return nil, err
	}
	return s.Discover(context.Background(), raw)
}
