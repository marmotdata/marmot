package actions

import (
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
)

// LogPage is part of the action log, newest first.
type LogPage struct {
	Entries []core.Event `json:"entries"`
} // @name ToolActionLogPage

// readLog returns part of the action log
// @Summary Read the action log
// @Description Read the log of everything asked for, approved, refused and run through plugin tools, of what was read through them and of the rules and switches for them, newest first. For the next page send the seq of the last entry as before.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param kind query string false "Only entries of this kind, such as approved"
// @Param actor query string false "Only entries by this actor, as the log writes it, such as user:alice"
// @Param task query string false "Only entries about the agent with this ID"
// @Param since query string false "Only entries from this time on, as RFC 3339"
// @Param until query string false "Only entries before this time, as RFC 3339"
// @Param before query int false "Only entries before the one with this seq"
// @Param limit query int false "At most this many, up to 100" default(25)
// @Success 200 {object} LogPage
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.CodedError
// @ID listToolActionLog
// @Router /api/v1/actions/log [get]
func (h *Handler) readLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := core.LogFilter{Kind: q.Get("kind"), Actor: q.Get("actor"), TaskID: q.Get("task"), Limit: common.ParseLimit(q.Get("limit"), defaultPage, maxPage)}
	for name, into := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if v := q.Get(name); v != "" {
			at, err := time.Parse(time.RFC3339, v)
			if err != nil {
				invalid(w, name+" must be a time as in RFC 3339, such as 2026-01-31T09:00:00Z")
				return
			}
			*into = at
		}
	}
	if v := q.Get("before"); v != "" {
		var err error
		if f.Before, err = strconv.ParseInt(v, 10, 64); err != nil || f.Before < 1 {
			invalid(w, "before must be the seq of an entry")
			return
		}
	}
	entries, err := h.service.Log(r.Context(), principal(r), f)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, LogPage{Entries: entries})
}

// exportLog returns the whole action log
// @Summary Export the action log
// @Description Export the whole action log, oldest first, as one JSON object to a line: each entry's body exactly as it was hashed, the hash before it and its own. The last line has how many entries there are and the last hash. An export without it was cut short.
// @Tags actions
// @Produce application/x-ndjson
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {string} string "One JSON object to a line"
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @ID exportToolActionLog
// @Router /api/v1/actions/log/export [get]
func (h *Handler) exportLog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="action-log-`+time.Now().UTC().Format("20060102-150405")+`.jsonl"`)
	w.Header().Set("Cache-Control", "no-store")
	out := &began{Writer: w}
	err := h.service.ExportLog(r.Context(), principal(r), out)
	switch {
	case err == nil:
	case !out.yes:
		w.Header().Del("Content-Disposition")
		respond(w, r, err)
	default:
		log.Error().Err(err).Msg("Exporting the action log failed")
		// Cut the connection, or what was sent so far looks like a whole download
		panic(http.ErrAbortHandler)
	}
}

// began notes whether anything was written.
type began struct {
	io.Writer
	yes bool
}

func (b *began) Write(p []byte) (int, error) {
	b.yes = true
	return b.Writer.Write(p)
}
