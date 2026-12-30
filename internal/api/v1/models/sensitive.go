package models

import (
	"encoding/json"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// SensitiveDataRequest chooses where sensitive data may go, in full: what is empty or left out goes back to its default.
type SensitiveDataRequest struct {
	// Allowed is per_model to go by the private_data of each model, local_private for local and private models, which leaving it out means too, local for local ones only, and any for every model but those whose private_data is withheld.
	Allowed string `json:"allowed" enums:"per_model,local_private,local,any"`
	// Untraced says whether data that cannot be traced to the catalog, such as what a tool returned, counts as sensitive, the default, or may go to every model.
	Untraced string `json:"untraced" enums:"sensitive,allowed"`
	// ContinueOn is the id of the model to go on with when the one in use may not receive something. Empty means to stop.
	ContinueOn string `json:"continue_on"`
} // @name ModelSensitiveDataRequest

// SuggestLocationRequest is a model's address and name as someone typed them.
type SuggestLocationRequest struct {
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
} // @name SuggestModelLocationRequest

// getSensitiveData returns the rule in force
// @Summary Get where sensitive data may go
// @Description Get which models may receive sensitive data. allowed is per_model until someone chooses another rule, and chosen is false until then. The from_config fields mark a part the server's configuration sets. continue_on_removed and continue_on_not_allowed mean the model to go on with cannot be used, so Marmot stops instead.
// @Tags models
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.SensitiveDataState
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getModelSensitiveData
// @Router /api/v1/models/sensitive-data [get]
func (h *Handler) getSensitiveData(w http.ResponseWriter, r *http.Request) {
	st, err := h.service.SensitiveDataState(r.Context())
	if err != nil {
		respondServiceError(w, err, "get where sensitive data may go")
		return
	}
	common.RespondJSON(w, http.StatusOK, st)
}

// setSensitiveData chooses the rule
// @Summary Set where sensitive data may go
// @Description Choose which models may receive sensitive data. A part the server's configuration sets must be sent unchanged, and the model to go on with must be one the rule lets sensitive data go to.
// @Tags models
// @Accept json
// @Produce json
// @Param choice body SensitiveDataRequest true "Where sensitive data may go"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.SensitiveDataState
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID setModelSensitiveData
// @Router /api/v1/models/sensitive-data [put]
func (h *Handler) setSensitiveData(w http.ResponseWriter, r *http.Request) {
	// The assistant is held to this rule, so it never changes it
	if origin.IsAssistant(r.Context()) {
		common.RespondError(w, http.StatusForbidden, "The assistant cannot change where sensitive data may go")
		return
	}
	var in SensitiveDataRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	st, err := h.service.SetSensitiveData(r.Context(), modelconn.SensitiveData{Allowed: in.Allowed, Untraced: in.Untraced, ContinueOn: in.ContinueOn}, by(r))
	if err != nil {
		respondServiceError(w, err, "set where sensitive data may go")
		return
	}
	common.RespondJSON(w, http.StatusOK, st)
}

// suggestLocation guesses where a model runs
// @Summary Suggest where a model runs
// @Description Suggest whether a model is local or external from its address and name, for a form to offer. Nothing is called or stored, and a local address does not prove that the model runs there, so ask the person to confirm.
// @Tags models
// @Accept json
// @Produce json
// @Param model body SuggestLocationRequest true "Address and model name"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.LocationSuggestion
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID suggestModelLocation
// @Router /api/v1/models/suggest-location [post]
func (h *Handler) suggestLocation(w http.ResponseWriter, r *http.Request) {
	var in SuggestLocationRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	common.RespondJSON(w, http.StatusOK, modelconn.SuggestFor(in.BaseURL, in.Model))
}
