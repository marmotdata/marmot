package actions

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
)

// RuleList is the rules for changes that are still to come.
type RuleList struct {
	Rules []*core.StandingRule `json:"rules"`
} // @name ToolActionRuleList

// DenyRequest says what Marmot never does.
type DenyRequest struct {
	PipelineID string `json:"pipeline_id" binding:"required"`
	// Tool is a tool's name, or empty for every tool that changes something.
	Tool string `json:"tool,omitempty"`
	// Target is a target exactly as a change names it, or empty for everything.
	Target string `json:"target,omitempty"`
} // @name DenyToolActionRequest

// listRules returns the rules in force
// @Summary List rules for changes
// @Description List what people said about changes that are still to come: an allow is an approval somebody gave in advance with "Don't ask again", and a deny is something Marmot never does. An admin sees every rule and anyone else those they set or that are for a pipeline whose changes they may approve. One in the list can still ask a person, such as when its tool changed since.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} RuleList
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.CodedError
// @ID listToolActionRules
// @Router /api/v1/action-rules [get]
func (h *Handler) listRules(w http.ResponseWriter, r *http.Request) {
	rules, err := h.service.StandingRules(r.Context(), principal(r))
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, RuleList{Rules: rules})
}

// denyRule says what Marmot never does
// @Summary Never allow a change
// @Description Refuse a tool, or every tool, on one target or on everything a pipeline reaches, whoever approves it. It takes the pipeline's owner or an admin, signed in to Marmot, and stands until somebody lifts it. An allow is never made here: it comes from approving a change.
// @Tags actions
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param rule body DenyRequest true "What is never done"
// @Success 201 {object} core.StandingRule
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID denyToolAction
// @Router /api/v1/action-rules [post]
func (h *Handler) denyRule(w http.ResponseWriter, r *http.Request) {
	var req DenyRequest
	if !common.DecodeStrict(w, r, maxBody, &req, false) {
		return
	}
	if !isUUID(req.PipelineID) {
		invalid(w, "pipeline_id must be a pipeline's ID")
		return
	}
	rule, err := h.service.Deny(r.Context(), personOf(r), req.PipelineID, req.Tool, req.Target)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusCreated, rule)
}

// withdrawRule ends a rule
// @Summary Withdraw a rule for changes
// @Description End a rule at once. Whoever set it can, and so can anyone who may manage tools. An allow can also be ended by anyone who may approve changes to its pipeline. Only a person signed in to Marmot can.
// @Tags actions
// @Security BearerAuth
// @Param id path string true "Rule ID"
// @Success 204 "The rule is withdrawn"
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID withdrawToolActionRule
// @Router /api/v1/action-rules/{id} [delete]
func (h *Handler) withdrawRule(w http.ResponseWriter, r *http.Request) {
	if err := h.service.Withdraw(r.Context(), personOf(r), r.PathValue("id")); err != nil {
		respond(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
