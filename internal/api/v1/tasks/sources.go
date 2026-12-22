package tasks

import (
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/tasks"
)

// AlertSourceList is what may send to this instance's webhooks.
type AlertSourceList struct {
	AlertSources []*core.AlertSource `json:"alert_sources"`
} // @name TaskAlertSourceList

// WebhookAccepted says how many of the events in a request started or joined a run.
type WebhookAccepted struct {
	Accepted int `json:"accepted"`
} // @name TaskWebhookAccepted

// eventSources says where events can come from
// @Summary List where events come from
// @Description Everything that can start an agent, for choosing one: the catalog, pipelines, each plugin with its pipelines and what they report, and each alerting system or webhook. Pipelines are named only for those who may see them. An event with switched_on false can be chosen, and the agent waits until someone switches it on.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} core.EventSourceList
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID listTaskEventSources
// @Router /api/v1/task-event-sources [get]
func (h *Handler) eventSources(w http.ResponseWriter, r *http.Request) {
	list, err := h.service.ListEventSources(r.Context(), common.HasPermission(r.Context(), "ingestion", "view"))
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, list)
}

// sourceActions returns the tools and events of a pipeline
// @Summary List the tools an agent can use on a pipeline
// @Description The tools and events of one pipeline, by name, for choosing what an agent may use. allowed is false where the runner's policy leaves one out. One with switched_on false can be chosen, and the agent waits until someone switches it on. A pipeline nothing can run tools for is answered like one that does not exist.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param source path string true "Pipeline name"
// @Success 200 {object} core.SourceActions
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID getTaskSourceActions
// @Router /api/v1/task-actions/sources/{source} [get]
func (h *Handler) sourceActions(w http.ResponseWriter, r *http.Request) {
	out, err := h.service.SourceActions(r.Context(), r.PathValue("source"))
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// listAlertSources returns what may send to webhooks
// @Summary List alert sources
// @Description List the alerting systems and other senders that may start agents, each with the URL it sends to and how it proves who it is. Administrators only.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} AlertSourceList
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID listTaskAlertSources
// @Router /api/v1/task-alert-sources [get]
func (h *Handler) listAlertSources(w http.ResponseWriter, r *http.Request) {
	list, err := h.service.ListAlertSources(r.Context(), true)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, AlertSourceList{AlertSources: list})
}

// createAlertSource makes a webhook
// @Summary Set up an alert source
// @Description Make a URL and a secret for something that starts agents: alertmanager, grafana, datadog, or generic for anything that can sign a request. The secret is in this answer and never shown again. Administrators only. Grafana and generic need an encryption key on the server, and are refused with needs_encryption_key without one.
// @Tags tasks
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param source body core.AlertSourceInput true "Its name and what it is"
// @Success 201 {object} core.AlertSourceSecret
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID createTaskAlertSource
// @Router /api/v1/task-alert-sources [post]
func (h *Handler) createAlertSource(w http.ResponseWriter, r *http.Request) {
	var in core.AlertSourceInput
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	src, err := h.service.CreateAlertSource(r.Context(), actor(r), in)
	answerSecret(w, r, http.StatusCreated, src, err)
}

// answerSecret sends a secret that is shown once, so nothing on the way may keep it.
func answerSecret(w http.ResponseWriter, r *http.Request, status int, src *core.AlertSourceSecret, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, status, src)
}

// rotateAlertSource replaces a webhook's URL and secret
// @Summary Replace an alert source's URL and secret
// @Description Give an alert source a new URL and secret. The old ones stop working at once. The secret is in this answer and never shown again. Administrators only.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Alert source ID"
// @Success 200 {object} core.AlertSourceSecret
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID rotateTaskAlertSource
// @Router /api/v1/task-alert-sources/{id}/rotate [post]
func (h *Handler) rotateAlertSource(w http.ResponseWriter, r *http.Request) {
	src, err := h.service.RotateAlertSource(r.Context(), actor(r), r.PathValue("id"))
	answerSecret(w, r, http.StatusOK, src, err)
}

// deleteAlertSource removes a webhook
// @Summary Delete an alert source
// @Description Remove an alert source. Its URL stops working, and agents that listen to it hear nothing more from it. Administrators only.
// @Tags tasks
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Alert source ID"
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID deleteTaskAlertSource
// @Router /api/v1/task-alert-sources/{id} [delete]
func (h *Handler) deleteAlertSource(w http.ResponseWriter, r *http.Request) {
	if err := h.service.DeleteAlertSource(r.Context(), actor(r), r.PathValue("id")); err != nil {
		respond(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// webhook takes what an alert source sends
// @Summary Send to an alert source
// @Description Where an alerting system, or anything that can sign a request, sends what starts agents. There is no sign-in: the URL and the secret are checked in the way the alert source was set up for. alertmanager sends Authorization: Bearer with the secret and datadog sends it in X-Marmot-Webhook-Secret. grafana and generic sign the request instead, grafana in X-Grafana-Alerting-Signature and generic in X-Marmot-Signature, which is sha256= and the hex HMAC-SHA256 of X-Marmot-Timestamp (Unix seconds), a full stop and the body. A signature counts for five minutes, and for a generic source once. A generic request with the same Idempotency-Key as an earlier one, or with the same body when it has none, is the same event again. A URL that does not exist and a secret that is wrong get the same answer. A request is at most 256 KiB, and each URL takes about one a second. 202 means what it says was recorded, and 503 that nothing was: send the same request again.
// @Tags tasks
// @Accept json
// @Produce json
// @Param endpoint path string true "The last part of the URL"
// @Param body body string true "What the sender has to say"
// @Success 202 {object} WebhookAccepted
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID sendToTaskAlertSource
// @Router /api/v1/hooks/tasks/{endpoint} [post]
func (h *Handler) webhook(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, code string, err error) { common.RespondCoded(w, status, code, err.Error()) }
	if h.service == nil {
		// An instance without agents has no webhooks, which is no more than anyone learns from a URL that does not exist
		refuse(http.StatusUnauthorized, "unauthorised", core.ErrWebhookUnauthorised)
		return
	}
	body, err := core.ReadWebhookBody(w, r)
	n := 0
	switch {
	case errors.Is(err, core.ErrWebhookTooLarge):
	case err != nil:
		invalid(w, "The request could not be read")
		return
	default:
		n, err = h.service.HandleWebhook(r.Context(), r.PathValue("endpoint"), r.Header, body)
	}
	var bad *core.ValidationError
	switch {
	case err == nil:
		common.RespondJSON(w, http.StatusAccepted, WebhookAccepted{Accepted: n})
	case errors.Is(err, core.ErrWebhookUnauthorised):
		refuse(http.StatusUnauthorized, "unauthorised", core.ErrWebhookUnauthorised)
	case errors.Is(err, core.ErrWebhookReplayed):
		refuse(http.StatusConflict, "replayed", err)
	case errors.Is(err, core.ErrWebhookTooLarge):
		refuse(http.StatusRequestEntityTooLarge, "too_large", err)
	case errors.Is(err, core.ErrWebhookRateLimited):
		w.Header().Set("Retry-After", "60")
		refuse(http.StatusTooManyRequests, codeRate, err)
	case errors.As(err, &bad):
		// Only a sender that proved who it is gets this far
		invalid(w, bad.Error())
	default:
		// Not the URL, which is half of what a sender needs
		log.Error().Err(err).Str("request_id", w.Header().Get(common.RequestIDHeader)).Msg("Handling a request to a webhook failed")
		// Nothing of it was recorded, not even its signature, so the same request may come again: 503 is what senders retry on
		w.Header().Set("Retry-After", "60")
		refuse(http.StatusServiceUnavailable, "unavailable", errors.New("Marmot could not record this. Send it again as it is")) //nolint:staticcheck // ST1005: shown as it is
	}
}
