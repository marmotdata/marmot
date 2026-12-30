package common

import (
	"bufio"
	"net"
	"net/http"

	"github.com/marmotdata/marmot/internal/fault"
)

// AnswerFaults answers a request whose handler panics with a plain 500, or cuts the connection when part of an answer is out by then. net/http would write the panic's text to the log, and it can quote what was asked.
func AnswerFaults(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen := &begunWriter{ResponseWriter: w}
		abort := false
		about := fault.About{"method": r.Method}
		err := fault.Try(about, "Answering a request failed", func() error {
			defer func() {
				p := recover()
				if p == http.ErrAbortHandler { //nolint:errorlint // net/http compares it the same way
					abort = true
				} else if p != nil {
					// The path as it was registered, since the one asked for can hold a name
					about["route"], about["request_id"] = r.Pattern, w.Header().Get(RequestIDHeader)
					panic(p)
				}
			}()
			next.ServeHTTP(seen, r)
			return nil
		})
		if abort || (err != nil && seen.begun) {
			panic(http.ErrAbortHandler)
		}
		if err != nil {
			w.Header().Del("Content-Length")
			w.Header().Del("Content-Encoding")
			RespondError(w, http.StatusInternalServerError, "Something went wrong inside Marmot")
		}
	})
}

// begunWriter knows whether any of an answer is out.
type begunWriter struct {
	http.ResponseWriter
	begun bool
}

func (w *begunWriter) WriteHeader(code int) {
	w.begun = w.begun || code >= http.StatusOK
	w.ResponseWriter.WriteHeader(code)
}

func (w *begunWriter) Write(p []byte) (int, error) {
	w.begun = true
	return w.ResponseWriter.Write(p)
}

func (w *begunWriter) Flush() {
	_ = w.FlushError() //nolint:errcheck // http.Flusher has no way to say so
}

// FlushError is what http.ResponseController asks for, and tells of a connection that is gone.
func (w *begunWriter) FlushError() error {
	w.begun = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack lets a websocket have the connection.
func (w *begunWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.begun = true
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// Unwrap lets http.ResponseController reach the server's writer.
func (w *begunWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
