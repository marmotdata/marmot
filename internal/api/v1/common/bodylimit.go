package common

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// BodyLimit is the most a request body may carry and how long it may take to arrive, with the settings that change them, which the 413 and 408 answers name so an administrator knows what to raise.
type BodyLimit struct {
	Bytes          int64
	Setting        string
	Timeout        time.Duration
	TimeoutSetting string
}

// BodyLimits holds the limit for every route and the routes that take a different one, keyed by path without a trailing slash.
type BodyLimits struct {
	Default BodyLimit
	Routes  map[string]BodyLimit
}

// LimitRequestBodies holds every request body to its route's limits before any handler sees it. A body that declares a length over the size limit is answered with 413 unread, and one sent without a length is cut off at the limit, after which the handler's own error answer is replaced with the same 413 so every handler reports it alike whatever it does with the read error. A body the handler has not finished reading when the route's timeout runs out fails to read in the same way and is answered with 408, and once it has been read the handler may take as long as it needs. Handlers that set a smaller limit of their own keep it. GET, HEAD and OPTIONS requests, which include websocket handshakes, pass through untouched.
func LimitRequestBodies(next http.Handler, limits BodyLimits) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !carriesBody(r) {
			next.ServeHTTP(w, r)
			return
		}
		limit := limits.Default
		if l, ok := limits.Routes[strings.TrimSuffix(r.URL.Path, "/")]; ok {
			limit = l
		}
		if limit.Bytes <= 0 && limit.Timeout <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		closeConn := r.ProtoMajor == 1
		if limit.Bytes > 0 && r.ContentLength > limit.Bytes {
			respondBodyTooLarge(w, limit, closeConn)
			return
		}
		body := &limitedBody{ReadCloser: r.Body}
		if limit.Bytes > 0 {
			// MaxBytesReader gets the server's own writer so it can mark the connection to close once the limit is hit.
			body.ReadCloser = http.MaxBytesReader(w, r.Body, limit.Bytes)
		}
		if limit.Timeout > 0 {
			// Only reads of the body are held to it: net/http lifts an HTTP/1 connection's deadline once the body has been read and an HTTP/2 stream's applies to its body alone. A writer without deadlines, as in tests, leaves the body untimed.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(limit.Timeout))
		}
		r.Body = body
		next.ServeHTTP(&bodyLimitWriter{ResponseWriter: w, body: body, limit: limit, closeConn: closeConn}, r)
	})
}

// carriesBody reports whether a request may have a body for a handler to read; GET, HEAD and OPTIONS bodies are never read, and an Upgrade header earns nothing because net/http ignores it unless a handler hijacks the connection and a websocket handshake is always a GET.
func carriesBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// respondBodyTooLarge closes an HTTP/1 connection so the rest of the body is not read, but not an HTTP/2 one, where the header would end every other stream on the connection too.
func respondBodyTooLarge(w http.ResponseWriter, limit BodyLimit, closeConn bool) {
	h := w.Header()
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	if closeConn {
		h.Set("Connection", "close")
	}
	RespondError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Request body is over the %s limit set by %s", formatBytes(limit.Bytes), limit.Setting))
}

// respondBodyTimedOut answers a body that did not arrive in time; an HTTP/1 connection is closed because the rest of the body may still be on its way.
func respondBodyTimedOut(w http.ResponseWriter, limit BodyLimit, closeConn bool) {
	h := w.Header()
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	if closeConn {
		h.Set("Connection", "close")
	}
	RespondError(w, http.StatusRequestTimeout, fmt.Sprintf("Request body did not arrive within the %s set by %s", formatDuration(limit.Timeout), limit.TimeoutSetting))
}

func formatDuration(d time.Duration) string {
	if d == time.Second {
		return "1 second"
	}
	if d > time.Second && d%time.Second == 0 {
		return fmt.Sprintf("%d seconds", d/time.Second)
	}
	return d.String()
}

func formatBytes(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MiB", n>>20)
	}
	if n >= 1<<10 && n%(1<<10) == 0 {
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// limitedBody records whether the handler ran into the size limit or the timeout.
type limitedBody struct {
	io.ReadCloser
	exceeded atomic.Bool
	timedOut atomic.Bool
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		var tooLarge *http.MaxBytesError
		var netErr net.Error
		switch {
		case errors.As(err, &tooLarge):
			b.exceeded.Store(true)
		case errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
			b.timedOut.Store(true)
		}
	}
	return n, err
}

// bodyLimitWriter turns a handler's error answer into 413 once its body has run into the size limit, or 408 once it ran out of time, since handlers report a failed read as 400 or 500. Successful answers are left alone because the handler has already acted on them.
type bodyLimitWriter struct {
	http.ResponseWriter
	body        *limitedBody
	limit       BodyLimit
	closeConn   bool
	wroteHeader bool
	replaced    bool
}

func (w *bodyLimitWriter) WriteHeader(code int) {
	if w.replaced {
		return
	}
	if code < http.StatusOK {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.wroteHeader && code >= http.StatusBadRequest && code != http.StatusRequestEntityTooLarge && code != http.StatusRequestTimeout {
		switch {
		case w.body.exceeded.Load():
			w.wroteHeader = true
			w.replaced = true
			respondBodyTooLarge(w.ResponseWriter, w.limit, w.closeConn)
			return
		case w.body.timedOut.Load():
			w.wroteHeader = true
			w.replaced = true
			respondBodyTimedOut(w.ResponseWriter, w.limit, w.closeConn)
			return
		}
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *bodyLimitWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// Flush keeps streamed answers working through the wrapper.
func (w *bodyLimitWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.replaced {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the server's writer.
func (w *bodyLimitWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
