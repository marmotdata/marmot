package actions

import (
	"net/http"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
)

// statuses are the codes of refusals answered with something other than 409.
var statuses = map[string]int{
	// Also the answer to someone a change is not for, who learns nothing more than about one that does not exist.
	"not_found":        http.StatusNotFound,
	"asset_not_found":  http.StatusNotFound,
	"not_signed_in":    http.StatusForbidden,
	"decide_in_marmot": http.StatusForbidden,
	"reauth_required":  http.StatusForbidden,
	"not_allowed":      http.StatusForbidden,
	"denied":           http.StatusForbidden,
	"confirm_name":     http.StatusUnprocessableEntity,
	"reason_required":  http.StatusUnprocessableEntity,
	"runner_offline":   http.StatusServiceUnavailable,
	"unavailable":      http.StatusServiceUnavailable,
	"busy":             http.StatusServiceUnavailable,
}

// classify turns an error from the service into what a client is told. known is false for one whose text may not be shown.
func classify(err error) (status int, code, message string, known bool) {
	code, message, known = core.CodeOf(err)
	if !known {
		return http.StatusInternalServerError, core.CodeFailed, "Marmot could not do this. Its log says why", false
	}
	if status = statuses[code]; status == 0 {
		status = http.StatusConflict
	}
	return status, code, message, true
}

// Classify is the status, code and words this API answers an error from the service with, for what passes on a decision made elsewhere. known is false for one whose text may not be shown.
func Classify(err error) (status int, code, message string, known bool) {
	status, code, message, known = classify(err)
	return status, code, common.Sentence(message), known
}

func respond(w http.ResponseWriter, r *http.Request, err error) {
	status, code, message, known := classify(err)
	if !known || strings.Contains(err.Error(), "\n") {
		log.Error().Err(err).Str("path", r.URL.Path).Str("request_id", w.Header().Get(common.RequestIDHeader)).Msg("A request about a change failed")
	}
	if code == "busy" {
		w.Header().Set("Retry-After", "5")
	}
	common.RespondCoded(w, status, code, message)
}

func invalid(w http.ResponseWriter, message string) {
	common.RespondCoded(w, http.StatusBadRequest, "invalid", message)
}
