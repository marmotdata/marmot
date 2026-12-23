package tasks

import (
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/llm"
	core "github.com/marmotdata/marmot/internal/core/tasks"
)

// Refusal is an error a client acts on by its code. Fields says which part of a definition is wrong, with code invalid or secret_refused.
type Refusal struct {
	common.CodedError
	Fields []common.ValidationError `json:"fields,omitempty"`
} // @name TaskRefusal

const (
	codeInvalid  = "invalid"
	codeSecret   = "secret_refused"
	codeDisabled = "disabled"
	codeNotFound = "not_found"
	codeBusy     = "busy"
	codeRate     = "rate_limited"
	codeFailed   = "failed"
)

var (
	errAssistant   = errors.New("the assistant can draft an agent and stop one. Saving, starting and deleting it is for you to do yourself")
	errSwitchedOff = errors.New("agents are switched off on this instance")
	errMayNotEdit  = errors.New("you need permission to manage agents")
)

// codes are the refusals a client acts on. The first that matches counts, so one that wraps another comes before it. text, when set, is said in place of the error's own words.
var codes = []struct {
	err    error
	status int
	code   string
	text   string
}{
	// One answer for what is not there and what is someone else's to know of, a draft above all.
	{core.ErrNotFound, http.StatusNotFound, codeNotFound, "Not found"},
	{core.ErrRunNotFound, http.StatusNotFound, codeNotFound, "Not found"},
	{core.ErrDraftNotFound, http.StatusNotFound, codeNotFound, "Not found"},
	{core.ErrAlertSourceNotFound, http.StatusNotFound, codeNotFound, "Not found"},
	{core.ErrSourceNotServed, http.StatusNotFound, "source_not_served", ""},

	{errSwitchedOff, http.StatusNotImplemented, codeDisabled, ""},
	{errAssistant, http.StatusForbidden, "assistant_not_allowed", ""},
	{errMayNotEdit, http.StatusForbidden, "not_allowed", ""},
	{core.ErrNotOwner, http.StatusForbidden, "not_owner", ""},
	{core.ErrNotReader, http.StatusForbidden, "not_reader", ""},
	{core.ErrNotRunAs, http.StatusForbidden, "not_run_as", ""},
	{core.ErrRunAsNotAllowed, http.StatusForbidden, "run_as_not_allowed", ""},
	// Its own words tell an account that is not theirs from one that does not exist.
	{core.ErrServiceAccountForbidden, http.StatusForbidden, "service_account_refused", "You may not run an agent as this service account"},
	{core.ErrAlertSourceAdminOnly, http.StatusForbidden, "admin_only", ""},

	{core.ErrRunAsUnavailable, http.StatusConflict, "run_as_unavailable", "Whoever this agent would run as can no longer act: their account was removed or switched off"},
	{core.ErrAlreadyExists, http.StatusConflict, "name_taken", ""},
	{core.ErrAlertSourceExists, http.StatusConflict, "name_taken", ""},
	{core.ErrRunFinished, http.StatusConflict, "run_finished", ""},
	{core.ErrNoHeldEvents, http.StatusConflict, "no_held_events", ""},
	{core.ErrNoEventYet, http.StatusConflict, "no_event_yet", ""},
	{core.ErrNeedsSwitchingOn, http.StatusConflict, "needs_switching_on", ""},
	{core.ErrPaused, http.StatusConflict, "paused", ""},
	{core.ErrModelRemoved, http.StatusConflict, "model_removed", ""},
	{core.ErrNoDefaultModel, http.StatusConflict, "no_default", "Models are connected, and none is chosen for agents: choose one, then try again"},
	{core.ErrNoModel, http.StatusConflict, "no_model", ""},
	{core.ErrWebhookNeedsKey, http.StatusConflict, "needs_encryption_key", ""},

	{core.ErrDraftNoDefault, http.StatusConflict, "no_default", "Drafting needs a language model for chat. Models are connected, and none is chosen for it"},
	{core.ErrDraftUnavailable, http.StatusConflict, "no_model", "Drafting needs a language model for chat, and none is connected"},
	{core.ErrDraftModelTooSmall, http.StatusConflict, "context_too_small", ""},
	{core.ErrDraftRateLimited, http.StatusTooManyRequests, codeRate, ""},
	// What the model's provider said stays in the log, since it can name the request and the address it went to.
	{core.ErrDraftBusy, http.StatusServiceUnavailable, codeBusy, core.ErrDraftBusy.Error()},
	{core.ErrDraftModel, http.StatusBadGateway, "model_failed", ""},
	{core.ErrDraftFailed, http.StatusBadGateway, "draft_failed", core.ErrDraftFailed.Error()},

	{core.ErrActionsUnavailable, http.StatusServiceUnavailable, "unavailable", ""},
}

// classify turns an error from the service into what a client is told. known is false for one whose text may not be shown.
func classify(err error) (status int, out Refusal, known bool) {
	var invalid *core.ValidationError
	if errors.As(err, &invalid) {
		out.Error, out.Code = invalidWords(invalid), codeInvalid
		if errors.Is(err, core.ErrSecretRefused) {
			out.Code = codeSecret
		}
		if invalid.Field != "" {
			out.Fields = []common.ValidationError{{Field: invalid.Field, Message: invalid.Message}}
		}
		return http.StatusBadRequest, out, true
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			out.Error, out.Code = c.text, c.code
			if c.text == "" {
				out.Error = err.Error()
			}
			return c.status, out, true
		}
	}
	var refusal *actions.Refusal
	if errors.As(err, &refusal) {
		out.Error, out.Code = refusal.Message, "refused"
		if refusal.Denied {
			out.Code = "denied"
			return http.StatusForbidden, out, true
		}
		return http.StatusConflict, out, true
	}
	out.Error, out.Code = "Marmot could not do this. Its log says why", codeFailed
	return http.StatusInternalServerError, out, false
}

// boundField is a field of one tool or source, whose place in the list means nothing to a person: Fields has it for a client.
var boundField = regexp.MustCompile(`^(?:actions|sources)\[\d+\](?:\.([a-z_]+).*)?$`)

// invalidWords is a problem with a definition as a person reads it.
func invalidWords(err *core.ValidationError) string {
	m := boundField.FindStringSubmatch(err.Field)
	switch {
	case m == nil:
		return err.Error()
	case m[1] == "":
		return err.Message
	}
	return strings.ReplaceAll(m[1], "_", " ") + ": " + err.Message
}

func respond(w http.ResponseWriter, r *http.Request, err error) {
	var full *limits.ErrLimitExceeded
	if errors.As(err, &full) {
		common.RespondLimitExceeded(w, full)
		return
	}
	status, out, known := classify(err)
	out.Error, out.RequestID = common.Sentence(out.Error), w.Header().Get(common.RequestIDHeader)
	if !known {
		log.Error().Str("error", llm.RedactSecrets(err.Error())).Str("path", r.URL.Path).Str("request_id", out.RequestID).Msg("A request about an agent failed")
	}
	switch out.Code {
	case codeBusy:
		wait := 60
		if d, ok := llm.RetryAfter(err); ok {
			wait = int(math.Ceil(d.Seconds()))
		}
		w.Header().Set("Retry-After", strconv.Itoa(wait))
	case codeRate:
		w.Header().Set("Retry-After", "60")
	}
	common.RespondJSON(w, status, out)
}

func invalid(w http.ResponseWriter, message string) {
	common.RespondCoded(w, http.StatusBadRequest, codeInvalid, message)
}
