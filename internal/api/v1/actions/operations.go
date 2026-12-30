package actions

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
)

const (
	defaultPage = 25
	maxPage     = 100
)

// ActionList is a page of changes.
type ActionList struct {
	Actions []*Action `json:"actions"`
	Total   int       `json:"total"`
	Limit   int       `json:"limit"`
	Offset  int       `json:"offset"`
} // @name ToolActionList

// EventList is what happened to a change, oldest first.
type EventList struct {
	Events []core.Event `json:"events"`
} // @name ToolActionEventList

// AssetToolList is the tools that suit an asset.
type AssetToolList struct {
	Tools []core.Tool `json:"tools"`
	// ManagedBy is what the catalog says manages the asset, which may undo a change made to it directly.
	ManagedBy []core.Evidence `json:"managed_by"`
} // @name AssetToolList

// ApproveRequest approves the plan someone was shown.
type ApproveRequest struct {
	// Version is the version of the plan the person was shown, from the change. If it has been planned again since, the answer is plan_changed.
	Version string `json:"version"`
	// Typed is what the person typed when can.approve needs confirm_name: the change's confirm_name, exactly.
	Typed string `json:"typed,omitempty"`
	// Reason is why, in the person's own words. It is needed when can.approve needs reason, and kept with the approval.
	Reason string `json:"reason,omitempty"`
	// DontAskAgain also lets Marmot make this kind of change to this target by itself for 30 days, in the name of whoever approves. Send it only when can.dont_ask_again allows it: otherwise the answer is not_in_advance and nothing is approved.
	DontAskAgain bool `json:"dont_ask_again,omitempty"`
} // @name ApproveToolActionRequest

// RejectRequest turns a change down.
type RejectRequest struct {
	Reason string `json:"reason,omitempty"`
} // @name RejectToolActionRequest

// list returns the changes someone may see
// @Summary List changes
// @Description List the changes asked for through plugin tools, newest first. An admin sees every change and anyone else those they asked for or may approve. Each says in can what the person asking may do about it now. The runner's signed receipts are left out: get one change to read them.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param status query string false "Only these statuses, separated by commas: pending, approving, executing, succeeded, failed, stale, rejected, expired, refused or undone"
// @Param pipeline query string false "Only changes to the pipeline with this ID"
// @Param waiting query bool false "Only changes the person asking may approve now. One on hold, such as while its agent is paused or its runner is away, is left out. Those that name them come first, then those that name a team of theirs, and of each the ones that run out soonest"
// @Param follow_up query bool false "Only changes somebody still has to follow up on, by making the same change where the target is defined"
// @Param search query string false "Only changes with this in their summary or target"
// @Param limit query int false "At most this many, up to 100" default(25)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} ActionList
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.CodedError
// @ID listToolActions
// @Router /api/v1/actions [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := core.Filter{Search: q.Get("search"), Limit: common.ParseLimit(q.Get("limit"), defaultPage, maxPage), Offset: common.ParseOffset(q.Get("offset"))}
	for _, s := range strings.Split(q.Get("status"), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if !slices.Contains(core.Statuses, s) {
			invalid(w, "status must be one of "+strings.Join(core.Statuses, ", "))
			return
		}
		f.Status = append(f.Status, s)
	}
	if v := q.Get("waiting"); v != "" {
		waiting, err := strconv.ParseBool(v)
		if err != nil {
			invalid(w, "waiting must be true or false")
			return
		}
		f.Ready = waiting
	}
	if v := q.Get("follow_up"); v != "" {
		var err error
		if f.FollowUp, err = strconv.ParseBool(v); err != nil {
			invalid(w, "follow_up must be true or false")
			return
		}
	}
	if f.PipelineID = q.Get("pipeline"); f.PipelineID != "" && !isUUID(f.PipelineID) {
		invalid(w, "pipeline must be a pipeline's ID")
		return
	}

	ps, total, err := h.service.List(r.Context(), principal(r), f)
	if err != nil {
		respond(w, r, err)
		return
	}
	out, err := h.present(r, ps...)
	if err != nil {
		respond(w, r, err)
		return
	}
	for _, a := range out {
		a.PlanReceipt, a.ExecuteReceipt = nil, nil
	}
	common.RespondJSON(w, http.StatusOK, ActionList{Actions: out, Total: total, Limit: f.Limit, Offset: f.Offset})
}

// get returns one change
// @Summary Get a change
// @Description Get a change with its plan, approvals and outcome, and what the person asking may do about it now. A change that is not for the person asking is answered as one that does not exist.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Change ID"
// @Success 200 {object} Action
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID getToolAction
// @Router /api/v1/actions/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	p, err := h.service.Get(r.Context(), principal(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, p, err)
}

func (h *Handler) answer(w http.ResponseWriter, r *http.Request, status int, p *core.Proposal, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	out, err := h.present(r, p)
	if err != nil {
		respond(w, r, err)
		return
	}
	if out[0].Card, err = h.service.Card(r.Context(), principal(r), p); err != nil {
		// A decision that was carried out is never answered as if it had failed
		log.Warn().Err(err).Str("proposal_id", p.ID).Msg("The card of a change could not be built")
	}
	common.RespondJSON(w, status, out[0])
}

// events returns what happened to a change
// @Summary List what happened to a change
// @Description List a change's entries in the action log, oldest first: when it was asked for, approved, refused and run, and by whom.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Change ID"
// @Success 200 {object} EventList
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listToolActionEvents
// @Router /api/v1/actions/{id}/events [get]
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	events, err := h.service.Events(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		respond(w, r, err)
		return
	}
	if events == nil {
		events = []core.Event{}
	}
	common.RespondJSON(w, http.StatusOK, EventList{Events: events})
}

// approve approves a change as it was shown
// @Summary Approve a change
// @Description Approve a change as it was shown. The last approval it needs runs it, and the answer then says how it ended, which can take up to two minutes: a 200 means the approval counted and not that the change worked. Only a person signed in to Marmot can approve, so an API key, a service account, a connected app and the assistant are refused with not_signed_in.
// @Tags actions
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Change ID"
// @Param approval body ApproveRequest true "The plan that was shown"
// @Success 200 {object} Action
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 422 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID approveToolAction
// @Router /api/v1/actions/{id}/approve [post]
func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	var req ApproveRequest
	if !common.DecodeStrict(w, r, maxBody, &req, false) {
		return
	}
	if req.Version == "" {
		invalid(w, "version is needed: send the one of the plan that was shown")
		return
	}
	p, err := h.service.ApproveWith(r.Context(), personOf(r), r.PathValue("id"), req.Version, core.ApproveOptions{Typed: req.Typed, Reason: req.Reason, DontAskAgain: req.DontAskAgain})
	h.answer(w, r, http.StatusOK, p, err)
}

// reject turns a change down
// @Summary Reject a change
// @Description Close a change without running it, however many people have approved it. Whoever may approve it can, and so can whoever asked for it, who needs no permission to. Send it again with a reason to say why afterwards, once. Only a person signed in to Marmot can.
// @Tags actions
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Change ID"
// @Param rejection body RejectRequest false "Why"
// @Success 200 {object} Action
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID rejectToolAction
// @Router /api/v1/actions/{id}/reject [post]
func (h *Handler) reject(w http.ResponseWriter, r *http.Request) {
	var req RejectRequest
	if !common.DecodeStrict(w, r, maxBody, &req, true) {
		return
	}
	p, err := h.service.Reject(r.Context(), personOf(r), r.PathValue("id"), req.Reason)
	h.answer(w, r, http.StatusOK, p, err)
}

// replan plans a change again
// @Summary Plan a change again
// @Description Plan a waiting change, one that was declined or one whose target moved on, against the target as it is now. Its approvals are cleared, since people approved the old plan. A declined one takes someone who may approve it. Only a person signed in to Marmot can.
// @Tags actions
// @Produce json
// @Security BearerAuth
// @Param id path string true "Change ID"
// @Success 200 {object} Action
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID replanToolAction
// @Router /api/v1/actions/{id}/replan [post]
func (h *Handler) replan(w http.ResponseWriter, r *http.Request) {
	p, err := h.service.Replan(r.Context(), personOf(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, p, err)
}

// undo asks for the opposite of a change
// @Summary Undo a change
// @Description Plan the opposite of a change that ran and return it as a new change, which waits for approval like any other. Only a person signed in to Marmot can.
// @Tags actions
// @Produce json
// @Security BearerAuth
// @Param id path string true "ID of the change to undo"
// @Success 201 {object} Action
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID undoToolAction
// @Router /api/v1/actions/{id}/undo [post]
func (h *Handler) undo(w http.ResponseWriter, r *http.Request) {
	p, err := h.service.Undo(r.Context(), personOf(r), r.PathValue("id"))
	h.answer(w, r, http.StatusCreated, p, err)
}

// followedUp says a change was followed up on
// @Summary Say a change was followed up on
// @Description Say that the same change was made where its target is defined, or need not be. It is for a change whose follow_up is open, which is one that ran round what manages its target. Whoever asked for the change or may approve it can say so, signed in to Marmot.
// @Tags actions
// @Produce json
// @Security BearerAuth
// @Param id path string true "Change ID"
// @Success 200 {object} Action
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID followUpToolAction
// @Router /api/v1/actions/{id}/followed-up [post]
func (h *Handler) followedUp(w http.ResponseWriter, r *http.Request) {
	p, err := h.service.FollowedUp(r.Context(), personOf(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, p, err)
}

// assetTools returns the tools that suit an asset
// @Summary List the tools for an asset
// @Description List the plugin tools that can act on an asset: those switched on for the pipelines that catalog it and made for its type, and what the catalog says manages it. This reads what is available and asks for nothing.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Asset ID"
// @Success 200 {object} AssetToolList
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID listAssetTools
// @Router /api/v1/assets/tools/{id} [get]
func (h *Handler) assetTools(w http.ResponseWriter, r *http.Request) {
	tools, err := h.service.ForAsset(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		respond(w, r, err)
		return
	}
	managed, err := h.service.ManagedBy(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, AssetToolList{Tools: tools, ManagedBy: managed})
}

// SettingsRequest pauses every change or lets them run again.
type SettingsRequest struct {
	Paused *bool  `json:"paused" binding:"required"`
	Reason string `json:"reason,omitempty"`
} // @name ToolActionSettingsRequest

// getSettings returns the switches for every change
// @Summary Get the settings of changes
// @Description Get whether changes through tools are paused, by whom and why, and whether anything here can run them.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} core.Settings
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.CodedError
// @ID getToolActionSettings
// @Router /api/v1/actions/settings [get]
func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request) {
	set, err := h.service.Settings(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, set)
}

// putSettings pauses changes or resumes them
// @Summary Stop or resume agents and changes
// @Description Stop every agent and every change through tools, or let them go on. Agents under way are cancelled within seconds and none starts. A change its runner already has is called off, and if it may have happened all the same it ends as outcome_unknown. Waiting changes keep waiting and cannot be approved meanwhile, and an agent whose time came starts once when agents go on. Anything that may manage tools can pause, an API key included. Only a person signed in to Marmot can resume.
// @Tags actions
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param settings body SettingsRequest true "Whether to pause and why"
// @Success 200 {object} core.Settings
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID setToolActionSettings
// @Router /api/v1/actions/settings [put]
func (h *Handler) putSettings(w http.ResponseWriter, r *http.Request) {
	var req SettingsRequest
	if !common.DecodeStrict(w, r, maxBody, &req, false) {
		return
	}
	if req.Paused == nil {
		invalid(w, "paused is needed: true or false")
		return
	}
	var (
		set *core.Settings
		err error
	)
	if *req.Paused {
		set, err = h.service.Pause(r.Context(), principal(r), req.Reason)
	} else {
		var who core.Person
		if who, err = h.person(r); err == nil {
			set, err = h.service.Resume(r.Context(), who, req.Reason)
		}
	}
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, set)
}

// verifyLog checks the action log end to end
// @Summary Check the action log
// @Description Check that every entry of the action log follows from the one before it and that every change stands where its last entry left it. Give entries and head as an earlier check returned them, kept somewhere other than Marmot's database, to also find a log that was rebuilt or cut short since.
// @Tags actions
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param entries query int false "How many entries an earlier check found"
// @Param head query string false "The head it returned"
// @Success 200 {object} core.LogVerification
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 500 {object} common.CodedError
// @ID verifyToolActionLog
// @Router /api/v1/actions/log/verify [get]
func (h *Handler) verifyLog(w http.ResponseWriter, r *http.Request) {
	entries, head := r.URL.Query().Get("entries"), r.URL.Query().Get("head")
	noted := core.LogHead{Head: head}
	if entries != "" || head != "" {
		n, err := strconv.ParseInt(entries, 10, 64)
		if err != nil || n < 1 || head == "" {
			invalid(w, "entries and head go together, as an earlier check returned them")
			return
		}
		noted.Entries = n
	}
	v, err := h.service.VerifyLog(r.Context(), noted)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, v)
}
