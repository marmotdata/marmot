package models

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// ListModelsResponse is every connected model.
type ListModelsResponse struct {
	Models []modelconn.Connection `json:"models"`
	// Managed is set when only the server's configuration may add models, so none can be added, changed or deleted here.
	Managed bool `json:"managed,omitempty"`
} // @name ListModelsResponse

// TestModelRequest is a connection to test before it is saved. ID names a stored connection whose API key is used when the request carries none, as long as the connection still points where it did.
type TestModelRequest struct {
	modelconn.Input
	ID string `json:"id,omitempty"`
} // @name TestModelRequest

// OfferedModelsRequest says which service to ask for its models. ID names a stored connection whose API key is used when the request carries none, as long as the connection still points there.
type OfferedModelsRequest struct {
	Protocol modelconn.Protocol `json:"protocol"`
	BaseURL  string             `json:"base_url"`
	APIKey   *string            `json:"api_key,omitempty"`
	ID       string             `json:"id,omitempty"`
} // @name OfferedModelsRequest

// DefaultsRequest chooses the default models. An empty id chooses none.
type DefaultsRequest struct {
	ChatModelID  string `json:"chat_model_id"`
	TasksModelID string `json:"tasks_model_id"`
	// PlanningModelID is the model that decides on changes in an agent's run; empty means the run's own model does. Leave it out to keep the one chosen.
	PlanningModelID *string `json:"planning_model_id,omitempty" extensions:"x-nullable"`
} // @name ModelDefaults

// by is the id stored as the author of a change: the caller's user id, or empty for a service account or synthetic user.
func by(r *http.Request) string {
	if id := common.CreatedBy(r.Context()); id != nil {
		return *id
	}
	return ""
}

// respondServiceError turns a service error into a response. Nothing from an unexpected error reaches the caller, and the log records the error without the request body, which may hold an API key.
func respondServiceError(w http.ResponseWriter, err error, action string) {
	var verr *modelconn.ValidationError
	var fixed *modelconn.FixedDefaultError
	switch {
	case errors.As(err, &verr):
		common.RespondValidationError(w, verr.Message, []common.ValidationError{{Field: verr.Field, Message: verr.Message}})
	case errors.Is(err, modelconn.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "Model connection not found")
	case errors.Is(err, modelconn.ErrNameTaken):
		common.RespondError(w, http.StatusConflict, "Another model connection has that name")
	case errors.Is(err, modelconn.ErrReadOnly):
		common.RespondError(w, http.StatusConflict, modelconn.ErrReadOnly.Error())
	case errors.Is(err, modelconn.ErrManaged):
		common.RespondError(w, http.StatusConflict, modelconn.ErrManaged.Error())
	case errors.As(err, &fixed):
		common.RespondError(w, http.StatusConflict, fixed.Error())
	case errors.Is(err, modelconn.ErrNoEncryption):
		common.RespondError(w, http.StatusBadRequest, modelconn.ErrNoEncryption.Error())
	default:
		log.Error().Err(err).Msg("Failed to " + action)
		common.RespondError(w, http.StatusInternalServerError, "Failed to "+action)
	}
}

// hideKeySource removes where a configured connection's key or identity token comes from unless the caller may manage models, since a path or a variable's name describes the server.
func hideKeySource(r *http.Request, c *modelconn.Connection) {
	if p, ok := common.PrincipalFromContext(r.Context()); !ok || !p.HasPermission("models", "manage") {
		*c = c.ForViewer()
	}
}

func (h *Handler) agentCounts(r *http.Request) (map[string]int, error) {
	if h.agents == nil {
		return nil, nil
	}
	return h.agents.CountByModel(r.Context())
}

// respondConnection answers with a connection as the caller may see it. A count that cannot be read does not hide that a change was made.
func (h *Handler) respondConnection(w http.ResponseWriter, r *http.Request, status int, c *modelconn.Connection) {
	counts, err := h.agentCounts(r)
	if err != nil {
		log.Warn().Err(err).Msg("Counting the agents of a model failed")
	}
	hideKeySource(r, c)
	c.AgentCount = counts[c.ID]
	common.RespondJSON(w, status, c)
}

// list returns every connected model
// @Summary List model connections
// @Description List the language models this instance connects to. API keys are never returned; has_api_key says whether one is set. A read_only connection comes from the server's configuration and cannot be changed or deleted here; api_key_source, shown only to callers who may manage models, says where its key comes from. workload_identity is set on one that signs in to Anthropic with a workload identity instead of a key; its identity_token_path is shown to the same callers. location is where someone said the model runs, and location_suggested what its address suggests. agent_count is how many agents name the model. name_conflict marks a connection whose name the configuration also uses. managed is set when only the configuration may add models, and creating, updating, deleting or testing unsaved settings then answers 409.
// @Tags models
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ListModelsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID listModels
// @Router /api/v1/models [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	all, err := h.service.List(r.Context())
	if err != nil {
		respondServiceError(w, err, "list model connections")
		return
	}
	counts, err := h.agentCounts(r)
	if err != nil {
		respondServiceError(w, err, "count the agents of each model")
		return
	}
	for i := range all {
		hideKeySource(r, &all[i])
		all[i].AgentCount = counts[all[i].ID]
	}
	common.RespondJSON(w, http.StatusOK, ListModelsResponse{Models: all, Managed: h.service.Managed()})
}

// get returns one connection
// @Summary Get a model connection
// @Description Get one language model connection. Its API key is never returned.
// @Tags models
// @Produce json
// @Param id path string true "Model connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.Connection
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getModel
// @Router /api/v1/models/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	c, err := h.service.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		respondServiceError(w, err, "get the model connection")
		return
	}
	h.respondConnection(w, r, http.StatusOK, c)
}

// create connects a model
// @Summary Create a model connection
// @Description Connect a language model over the OpenAI-compatible or the Anthropic protocol. An API key is stored encrypted and needs server.encryption_key.
// @Tags models
// @Accept json
// @Produce json
// @Param connection body modelconn.Input true "Connection to create"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} modelconn.Connection
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID createModel
// @Router /api/v1/models [post]
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var in modelconn.Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if refusesToAllow(w, r, in) {
		return
	}
	c, err := h.service.Create(r.Context(), in, by(r))
	if err != nil {
		respondServiceError(w, err, "create the model connection")
		return
	}
	h.respondConnection(w, r, http.StatusCreated, c)
}

// refusesToAllow answers a change in which the assistant would let a model be sent private data. It is held to that choice, so only the person makes it.
func refusesToAllow(w http.ResponseWriter, r *http.Request, in modelconn.Input) bool {
	if in.PrivateData == nil || !origin.IsAssistant(r.Context()) {
		return false
	}
	common.RespondError(w, http.StatusForbidden, "The assistant cannot choose whether a model is sent private data")
	return true
}

// update changes a connection
// @Summary Update a model connection
// @Description Change a model connection. Leave api_key out to keep the stored key, or set clear_api_key to remove it. A change of base URL or protocol needs the key again. Leave private_data out to keep what was chosen, though allowed ends with a change of base URL or protocol.
// @Tags models
// @Accept json
// @Produce json
// @Param id path string true "Model connection ID"
// @Param connection body modelconn.Input true "New settings"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.Connection
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID updateModel
// @Router /api/v1/models/{id} [put]
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	var in modelconn.Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if refusesToAllow(w, r, in) {
		return
	}
	c, err := h.service.Update(r.Context(), r.PathValue("id"), in)
	if err != nil {
		respondServiceError(w, err, "update the model connection")
		return
	}
	h.respondConnection(w, r, http.StatusOK, c)
}

// delete removes a connection
// @Summary Delete a model connection
// @Description Remove a model connection. A default that named it then has no model until another is chosen.
// @Tags models
// @Param id path string true "Model connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteModel
// @Router /api/v1/models/{id} [delete]
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.service.Delete(r.Context(), r.PathValue("id"), by(r)); err != nil {
		respondServiceError(w, err, "delete the model connection")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// test checks a stored connection
// @Summary Test a model connection
// @Description Send one short message to a connection's model and record the result on it. A failed test is a 200 with ok false and a message saying what to check.
// @Tags models
// @Produce json
// @Param id path string true "Model connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.TestResult
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID runModelTest
// @Router /api/v1/models/{id}/test [post]
func (h *Handler) test(w http.ResponseWriter, r *http.Request) {
	res, err := h.service.Test(r.Context(), r.PathValue("id"), by(r))
	if err != nil {
		respondServiceError(w, err, "test the model connection")
		return
	}
	common.RespondJSON(w, http.StatusOK, res)
}

// testInput checks a connection before it is saved
// @Summary Test unsaved model settings
// @Description Send one short message to the model the settings describe, without saving them. Give id to reuse a stored connection's API key when the request has none. A failed test is a 200 with ok false.
// @Tags models
// @Accept json
// @Produce json
// @Param connection body TestModelRequest true "Settings to test"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.TestResult
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID runModelSettingsTest
// @Router /api/v1/models/test [post]
func (h *Handler) testInput(w http.ResponseWriter, r *http.Request) {
	var req TestModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	res, err := h.service.TestInput(r.Context(), req.Input, req.ID, by(r))
	if err != nil {
		respondServiceError(w, err, "test the model settings")
		return
	}
	common.RespondJSON(w, http.StatusOK, res)
}

// found looks for a model that already runs on Marmot's machine
// @Summary Find models on Marmot's own machine
// @Description Look for models served by Ollama, LM Studio or llama.cpp at their usual ports on the machine Marmot runs on, for a form to offer. Only fixed addresses are asked, four on that machine and four on the one a container runs on, without credentials, and nothing is stored. ollama_address is what to suggest for Ollama there, and in_container says that localhost is not that machine. The list is empty when a model is connected, when only the configuration may add models and when models.find_local is off. here says that the model showed itself to run on that machine; without it a person has to say where it runs. too_small says that its context window has to be raised first.
// @Tags models
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.FoundModels
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID findModels
// @Router /api/v1/models/found [get]
func (h *Handler) found(w http.ResponseWriter, r *http.Request) {
	res, err := h.service.Found(r.Context())
	if err != nil {
		respondServiceError(w, err, "look for models")
		return
	}
	common.RespondJSON(w, http.StatusOK, res)
}

// offered lists the models a service has
// @Summary List the models a service offers
// @Description Ask the service at an address which models it has, for a form to offer. Only the API key is sent, and nothing is stored. suggested is one that can use tools, when that can be told. base_url is the address the models were found at, with the /v1 it lacked. The list is empty when the service does not answer or does not list its models, and problem says so when the address (no_answer) or the key (key_refused) is to blame. Give id to use a stored connection's API key when the request has none.
// @Tags models
// @Accept json
// @Produce json
// @Param service body OfferedModelsRequest true "Service to ask"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.Offered
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID listOfferedModels
// @Router /api/v1/models/offered [post]
func (h *Handler) offered(w http.ResponseWriter, r *http.Request) {
	var req OfferedModelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	res, err := h.service.Offered(r.Context(), modelconn.Input{Protocol: req.Protocol, BaseURL: req.BaseURL, APIKey: req.APIKey}, req.ID)
	if err != nil {
		respondServiceError(w, err, "list the service's models")
		return
	}
	common.RespondJSON(w, http.StatusOK, res)
}

// getDefaults returns the chosen defaults
// @Summary Get the default models
// @Description Get the models used for chat and for agents when a request names none. An empty id means no default is chosen. chat_from_config and tasks_from_config mark a default that the server's configuration sets, and chat_removed and tasks_removed one whose model is no longer connected. chat_in_use_id and tasks_in_use_id are the models that answer, which without a default is the only one connected. planning_model_id is the model that decides on changes in an agent's run; empty means the run's own model does.
// @Tags models
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.DefaultsState
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getModelDefaults
// @Router /api/v1/models/defaults [get]
func (h *Handler) getDefaults(w http.ResponseWriter, r *http.Request) {
	d, err := h.service.DefaultsState(r.Context())
	if err != nil {
		respondServiceError(w, err, "get the default models")
		return
	}
	common.RespondJSON(w, http.StatusOK, d)
}

// setDefaults chooses the defaults
// @Summary Set the default models
// @Description Choose the models used for chat and for agents when a request names none, and the one that decides on changes in an agent's run. Each id names a connection or is empty. Leave planning_model_id out to keep the one chosen. A default the server's configuration sets must be sent unchanged.
// @Tags models
// @Accept json
// @Produce json
// @Param choice body DefaultsRequest true "Default models"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} modelconn.DefaultsState
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID setModelDefaults
// @Router /api/v1/models/defaults [put]
func (h *Handler) setDefaults(w http.ResponseWriter, r *http.Request) {
	var in DefaultsRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	d := modelconn.Defaults{ChatModelID: in.ChatModelID, TasksModelID: in.TasksModelID}
	if in.PlanningModelID != nil {
		d.PlanningModelID = *in.PlanningModelID
	} else {
		now, err := h.service.Defaults(r.Context())
		if err != nil {
			respondServiceError(w, err, "get the default models")
			return
		}
		d.PlanningModelID = now.PlanningModelID
	}
	if _, err := h.service.SetDefaults(r.Context(), d, by(r)); err != nil {
		respondServiceError(w, err, "set the default models")
		return
	}
	out, err := h.service.DefaultsState(r.Context())
	if err != nil {
		respondServiceError(w, err, "get the default models")
		return
	}
	common.RespondJSON(w, http.StatusOK, out)
}
