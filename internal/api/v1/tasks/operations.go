package tasks

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	core "github.com/marmotdata/marmot/internal/core/tasks"
)

const (
	tasksPage = 50
	runsPage  = 25
	maxPage   = 100
)

// TaskList is a page of agents.
type TaskList struct {
	Tasks []*TaskAnswer `json:"tasks"`
	Total int           `json:"total"`
	// Attention, Running and Paused count the agents that match every filter but state: those that need someone, those with a run waiting or under way and those that are switched off.
	Attention int `json:"attention"`
	Running   int `json:"running"`
	Paused    int `json:"paused"`
	Limit     int `json:"limit"`
	Offset    int `json:"offset"`
} // @name TaskList

// RunList is a page of runs.
type RunList struct {
	Runs  []*RunAnswer `json:"runs"`
	Total int          `json:"total"`
	// Counts is how many of the agent's runs are of each kind, whatever the kind filter. Only on one agent's runs.
	Counts *core.RunCounts `json:"counts,omitempty"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
} // @name TaskRunList

// ChangeList is a page of the changes an agent asked for.
type ChangeList struct {
	Proposals []*actionsAPI.Action `json:"proposals"`
	Total     int                  `json:"total"`
	// Counts is how many match the other filters, by status, whatever the status filter. Only with counts=true.
	Counts map[string]int `json:"counts,omitempty"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
} // @name TaskProposalList

// RenameRequest is an agent's new name.
type RenameRequest struct {
	Name string `json:"name"`
} // @name RenameTaskRequest

// ReasonRequest is why something was paused.
type ReasonRequest struct {
	Reason string `json:"reason,omitempty"`
} // @name TaskReasonRequest

// flag reads a query parameter that is true or false, and answers the request itself when it is neither.
func flag(w http.ResponseWriter, r *http.Request, name string) (value, set, ok bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return false, false, true
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		invalid(w, name+" must be true or false")
		return false, false, false
	}
	return b, true, true
}

// capabilities says what agents can do here
// @Summary What agents can do on this instance
// @Description Whether agents can run and, when they cannot, why: no_model, no_default, model_unavailable or disabled. Also the events that can start one, the limits one may set, and what the person asking may do.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} CapabilitiesAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID getTaskCapabilities
// @Router /api/v1/tasks/capabilities [get]
func (h *Handler) capabilities(w http.ResponseWriter, r *http.Request) {
	if h.service == nil {
		off := common.Option{Code: codeDisabled, Reason: "Agents are switched off on this instance"}
		common.RespondJSON(w, http.StatusOK, CapabilitiesAnswer{
			Capabilities: core.Capabilities{Reason: core.ReasonDisabled, Events: core.Events, AlertProviders: core.AlertProviders},
			Can:          CapabilityOptions{Create: off, Draft: off, ManageAlertSources: off},
		})
		return
	}
	admin := error(core.ErrAlertSourceAdminOnly)
	if p := principal(r); p != nil && p.IsAdmin() {
		admin = nil
	}
	byHand := mayManage(r, true)
	common.RespondJSON(w, http.StatusOK, CapabilitiesAnswer{
		Capabilities: h.service.Capabilities(r.Context()),
		Can: CapabilityOptions{
			Create:             option(first(byHand, h.service.MayCreate(r.Context(), actor(r)))),
			Draft:              option(first(mayManage(r, false), h.service.MayCreate(r.Context(), actor(r)), h.service.MayDraft(r.Context()))),
			ManageAlertSources: option(first(byHand, admin)),
		},
	})
}

// overview says what is happening with someone's agents
// @Summary What is happening with your agents
// @Description The changes agents asked for that wait for the person asking, their own agents' runs in progress, those that run next, and how much of the instance's limits is used. Approve or reject a change at /api/v1/actions.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} core.Overview
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID getTaskOverview
// @Router /api/v1/tasks/overview [get]
func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var approver auth.Principal
	if p != nil && p.Type() == auth.PrincipalTypeUser && p.HasPermission(toolResource, toolUse) && p.HasPermission(toolResource, toolApprove) {
		approver = p
	}
	o, err := h.service.Overview(r.Context(), core.OwnerOf(actor(r)), p, approver)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, o)
}

// list returns the agents of this instance
// @Summary List agents
// @Description List every agent Marmot runs. Everyone who may see agents sees them all, with what each does and how its last run went. What a run found is included only for those who may read it: latest_result is then the last run that found something, with the start of its result.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param search query string false "Only agents with this in their name or description"
// @Param mine query bool false "Only agents the person asking owns or last saved, and those that run as them"
// @Param trigger query string false "once, schedule, event or manual"
// @Param model query string false "Only agents that name this model connection, to run on, to decide on changes or to fall back to"
// @Param repeating query bool false "true for agents that run on their own, false for those that run once or when asked"
// @Param state query string false "active, paused, running (a run waiting or under way) or attention (the last run failed, or Marmot paused it)"
// @Param sort query string false "name, recent (latest run first) or attention (what needs someone first)" default(name)
// @Param limit query int false "At most this many, up to 100" default(50)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} TaskList
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID listTasks
// @Router /api/v1/tasks [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := core.ListFilter{
		Search: q.Get("search"), Trigger: q.Get("trigger"), Model: q.Get("model"), State: q.Get("state"), Sort: q.Get("sort"), Viewer: principal(r),
		Limit: common.ParseLimit(q.Get("limit"), tasksPage, maxPage), Offset: common.ParseOffset(q.Get("offset")),
	}
	repeating, set, ok := flag(w, r, "repeating")
	if !ok {
		return
	}
	if set {
		f.Repeating = &repeating
	}
	mine, _, ok := flag(w, r, "mine")
	if !ok {
		return
	}
	for name, v := range map[string]string{"search": f.Search, "model": f.Model} {
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			invalid(w, name+" must be text")
			return
		}
	}
	out := TaskList{Tasks: []*TaskAnswer{}, Limit: f.Limit, Offset: f.Offset}
	if mine {
		if f.Owner = core.OwnerOf(actor(r)); f.Owner == nil {
			common.RespondJSON(w, http.StatusOK, out)
			return
		}
	}
	list, total, counts, err := h.service.ListCounted(r.Context(), f)
	if err != nil {
		respond(w, r, err)
		return
	}
	if out.Tasks, err = h.present(r, list...); err != nil {
		respond(w, r, err)
		return
	}
	out.Total, out.Attention, out.Running, out.Paused = total, counts.Attention, counts.Running, counts.Paused
	common.RespondJSON(w, http.StatusOK, out)
}

// create saves a new agent
// @Summary Create an agent
// @Description Save a new agent. It belongs to whoever saves it and runs as them, or as the service account they name: an administrator may name any and anyone else one they created. Without a name it is named after its instructions. One that uses a tool or an event that is switched off is saved paused, and needs_switching_on lists what to switch on. The assistant cannot save an agent: it drafts one, and a person saves it.
// @Tags tasks
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param task body core.Input true "The agent"
// @Success 201 {object} TaskAnswer
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID createTask
// @Router /api/v1/tasks [post]
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var in core.Input
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	t, err := h.service.Create(r.Context(), actor(r), in)
	h.answer(w, r, http.StatusCreated, t, err)
}

// get returns one agent
// @Summary Get an agent
// @Description Get an agent with its last run and what the person asking may do about it now. latest_result, the last run that found something with its whole result, is included only for those who may read it. takeover is there when saving it would take it over from someone else.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 200 {object} TaskAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID getTask
// @Router /api/v1/tasks/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	t, err := h.service.GetWithResult(r.Context(), r.PathValue("id"), principal(r))
	h.answer(w, r, http.StatusOK, t, err)
}

// update replaces an agent's definition
// @Summary Save an agent
// @Description Replace everything about an agent. Only its owner and administrators can. It then belongs to whoever saved it and runs as them or as the service account they name, so an administrator who saves someone else's agent takes it over: takeover in the agent says so beforehand, and its runs that have not started are dropped. Leaving out enabled keeps it on or paused as it was. What else is left out is removed.
// @Tags tasks
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Param task body core.Input true "The agent"
// @Success 200 {object} TaskAnswer
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID updateTask
// @Router /api/v1/tasks/{id} [put]
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	var in core.Input
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	t, err := h.service.Update(r.Context(), actor(r), r.PathValue("id"), in)
	h.answer(w, r, http.StatusOK, t, err)
}

// delete removes an agent
// @Summary Delete an agent
// @Description Delete an agent, its runs and the asset that stands for it in the catalog. The changes it asked for stay on record. Only its owner and administrators can.
// @Tags tasks
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID deleteTask
// @Router /api/v1/tasks/{id} [delete]
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.service.Delete(r.Context(), actor(r), r.PathValue("id")); err != nil {
		respond(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rename changes an agent's name and nothing else
// @Summary Rename an agent
// @Description Change an agent's name and nothing else. Unlike saving it, this changes neither whose it is nor who it runs as. Only its owner and administrators can.
// @Tags tasks
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Param name body RenameRequest true "The new name"
// @Success 200 {object} TaskAnswer
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID renameTask
// @Router /api/v1/tasks/{id}/rename [post]
func (h *Handler) rename(w http.ResponseWriter, r *http.Request) {
	var in RenameRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	t, err := h.service.Rename(r.Context(), actor(r), r.PathValue("id"), in.Name)
	h.answer(w, r, http.StatusOK, t, err)
}

// pause stops an agent from running
// @Summary Pause an agent
// @Description Stop an agent from running. Its runs that have not started are dropped and one under way stops before it does anything more, though a change already sent is finished and recorded. Changes it asked for cannot be approved until it is resumed. Only its owner and administrators can.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 200 {object} TaskAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID pauseTask
// @Router /api/v1/tasks/{id}/pause [post]
func (h *Handler) pause(w http.ResponseWriter, r *http.Request) {
	t, err := h.service.Pause(r.Context(), actor(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, t, err)
}

// resume lets a paused agent run again
// @Summary Resume an agent
// @Description Let a paused agent run again. Only its owner and administrators can, and only when it runs as them or as a service account they may use. An agent that uses a tool or an event that is still switched off is refused with needs_switching_on.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 200 {object} TaskAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID resumeTask
// @Router /api/v1/tasks/{id}/resume [post]
func (h *Handler) resume(w http.ResponseWriter, r *http.Request) {
	t, err := h.service.Resume(r.Context(), actor(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, t, err)
}

// pauseActions stops an agent from using its tools
// @Summary Pause an agent's actions
// @Description Stop an agent from using its tools. It still runs and answers, and the changes it already asked for cannot be approved until its actions are resumed. Only its owner and administrators can.
// @Tags tasks
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Param reason body ReasonRequest false "Why"
// @Success 200 {object} TaskAnswer
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID pauseTaskActions
// @Router /api/v1/tasks/{id}/actions/pause [post]
func (h *Handler) pauseActions(w http.ResponseWriter, r *http.Request) {
	var in ReasonRequest
	if !common.DecodeStrict(w, r, maxBody, &in, true) {
		return
	}
	t, err := h.service.PauseTaskActions(r.Context(), actor(r), r.PathValue("id"), in.Reason)
	h.answer(w, r, http.StatusOK, t, err)
}

// resumeActions lets an agent use its tools again
// @Summary Resume an agent's actions
// @Description Let an agent use its tools again, also after Marmot paused them because a change did not help. Only its owner and administrators can.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 200 {object} TaskAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID resumeTaskActions
// @Router /api/v1/tasks/{id}/actions/resume [post]
func (h *Handler) resumeActions(w http.ResponseWriter, r *http.Request) {
	t, err := h.service.ResumeTaskActions(r.Context(), actor(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, t, err)
}

// runHeldEvents runs an agent once on the events a flood held
// @Summary Run an agent on its held events
// @Description Run an agent once on every event that was held because too many arrived at once. Who can is the same as for running it now.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 202 {object} RunAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID runTaskHeldEvents
// @Router /api/v1/tasks/{id}/held-events/run [post]
func (h *Handler) runHeldEvents(w http.ResponseWriter, r *http.Request) {
	run, err := h.service.RunHeldEvents(r.Context(), actor(r), r.PathValue("id"))
	h.answerRun(w, r, http.StatusAccepted, run, err)
}

// discardHeldEvents drops the events a flood held
// @Summary Discard an agent's held events
// @Description Drop the events that were held because too many arrived at once, without running the agent on them. Only its owner and administrators can.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 200 {object} TaskAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID discardTaskHeldEvents
// @Router /api/v1/tasks/{id}/held-events/discard [post]
func (h *Handler) discardHeldEvents(w http.ResponseWriter, r *http.Request) {
	t, err := h.service.DiscardHeldEvents(r.Context(), actor(r), r.PathValue("id"))
	h.answer(w, r, http.StatusOK, t, err)
}

// listRuns returns an agent's runs
// @Summary List an agent's runs
// @Description List an agent's runs, newest first. Each has the start of its result for those who may read it.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Param kind query string false "problems (failed or partly done) or changes (asked for a change)"
// @Param limit query int false "At most this many, up to 100" default(25)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} RunList
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID listTaskRuns
// @Router /api/v1/tasks/{id}/runs [get]
func (h *Handler) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := core.RunFilter{Kind: q.Get("kind"), Limit: common.ParseLimit(q.Get("limit"), runsPage, maxPage), Offset: common.ParseOffset(q.Get("offset"))}
	runs, total, counts, err := h.service.ListRuns(r.Context(), r.PathValue("id"), f, principal(r))
	h.answerRuns(w, r, RunList{Total: total, Counts: &counts, Limit: f.Limit, Offset: f.Offset}, runs, err)
}

func (h *Handler) answerRuns(w http.ResponseWriter, r *http.Request, out RunList, runs []*core.Run, err error) {
	if err == nil {
		out.Runs, err = h.presentRuns(r, runs...)
	}
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// runNow starts a run
// @Summary Run an agent now
// @Description Queue a run, or return the one already asked for that has not started. Only its owner and administrators can, and only when it runs as them or as a service account they may use, since a run reads with that access. A paused agent is refused with paused. An agent that events start runs on the newest one it had, which trigger_detail of the run holds, and is refused with no_event_yet when there has been none. can.run says so beforehand.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Agent ID"
// @Success 202 {object} RunAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID runTask
// @Router /api/v1/tasks/{id}/runs [post]
func (h *Handler) runNow(w http.ResponseWriter, r *http.Request) {
	run, err := h.service.RunNow(r.Context(), actor(r), r.PathValue("id"))
	h.answerRun(w, r, http.StatusAccepted, run, err)
}

// listResults returns the latest finished runs of every agent
// @Summary List what agents found
// @Description List the finished runs of every agent, latest first, without those that were stopped. Each has the start of its result for those who may read it.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param mine query bool false "Only runs of agents the person asking owns or last saved, and of those that run as them"
// @Param attention query bool false "Only the latest finished run of each agent, where it failed"
// @Param limit query int false "At most this many, up to 100" default(25)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} RunList
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID listTaskResults
// @Router /api/v1/task-runs [get]
func (h *Handler) listResults(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	attention, _, ok := flag(w, r, "attention")
	if !ok {
		return
	}
	mine, _, ok := flag(w, r, "mine")
	if !ok {
		return
	}
	f := core.ResultFilter{Attention: attention, Limit: common.ParseLimit(q.Get("limit"), runsPage, maxPage), Offset: common.ParseOffset(q.Get("offset"))}
	out := RunList{Runs: []*RunAnswer{}, Limit: f.Limit, Offset: f.Offset}
	if mine {
		if f.Owner = core.OwnerOf(actor(r)); f.Owner == nil {
			common.RespondJSON(w, http.StatusOK, out)
			return
		}
	}
	runs, total, err := h.service.ListResults(r.Context(), f, principal(r))
	out.Total = total
	h.answerRuns(w, r, out, runs, err)
}

// getRun returns one run
// @Summary Get a run
// @Description Get a run of an agent. Its result, the record of what it did and what started it are included only for those who may read them, which can.read_result says.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Run ID"
// @Success 200 {object} RunAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID getTaskRun
// @Router /api/v1/task-runs/{id} [get]
func (h *Handler) getRun(w http.ResponseWriter, r *http.Request) {
	run, err := h.service.GetRun(r.Context(), r.PathValue("id"), principal(r))
	h.answerRun(w, r, http.StatusOK, run, err)
}

// cancelRun stops a run
// @Summary Stop a run
// @Description Drop a run that has not started, or ask one under way to stop. Only the agent's owner and administrators can.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Run ID"
// @Success 200 {object} RunAnswer
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID cancelTaskRun
// @Router /api/v1/task-runs/{id}/cancel [post]
func (h *Handler) cancelRun(w http.ResponseWriter, r *http.Request) {
	run, err := h.service.CancelRun(r.Context(), actor(r), r.PathValue("id"))
	h.answerRun(w, r, http.StatusOK, run, err)
}

// draft has the model propose an agent
// @Summary Draft an agent from a description
// @Description Have the model for chat propose a whole agent from the person's own words: its instructions, when it runs, the tools it would use with a reason for each, and what it took for granted. What the person could not give an agent is left out and listed in dropped. Nothing is saved but the draft, which only they can read and which lapses after a day. Create the agent with it, edited or not, sending its id as draft_id. Refused with no_model when no model is connected, no_default when none is chosen for chat, secret_refused when the description looks like it holds a credential, and not_a_request when it asks for no agent, such as a question. It fails with model_failed when the model does not answer, and says why. It can take up to two minutes.
// @Tags tasks
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param draft body core.DraftInput true "What the agent should do"
// @Success 200 {object} core.Draft
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 413 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID draftTask
// @Router /api/v1/tasks/draft [post]
func (h *Handler) draft(w http.ResponseWriter, r *http.Request) {
	var in core.DraftInput
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	// The assistant writes from all its conversation holds, which is not told here, so its words cannot be traced
	if !origin.IsAssistant(r.Context()) {
		in.From = sensitivity.Origin{Kind: sensitivity.Person}
	}
	d, err := h.service.Draft(r.Context(), actor(r), in)
	answerDraft(w, r, d, err)
}

func answerDraft(w http.ResponseWriter, r *http.Request, d *core.Draft, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, d)
}

// getDraft returns a draft that waits to be saved
// @Summary Get a draft
// @Description Get a draft the person asking had made and has not saved or taken yet. Someone else's is answered as one that does not exist, and so is one that lapsed.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Draft ID"
// @Success 200 {object} core.Draft
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID getTaskDraft
// @Router /api/v1/task-drafts/{id} [get]
func (h *Handler) getDraft(w http.ResponseWriter, r *http.Request) {
	d, err := h.service.GetDraft(r.Context(), actor(r), r.PathValue("id"))
	answerDraft(w, r, d, err)
}

// takeDraft returns a draft and removes it
// @Summary Take a draft
// @Description Get a draft and remove it, so that however often it is accepted it is used once. It saves no agent: create one with it. Creating an agent with a draft_id removes that draft too, so a form that shows a draft for editing has no need of this.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param id path string true "Draft ID"
// @Success 200 {object} core.Draft
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID takeTaskDraft
// @Router /api/v1/task-drafts/{id}/take [post]
func (h *Handler) takeDraft(w http.ResponseWriter, r *http.Request) {
	d, err := h.service.TakeDraft(r.Context(), actor(r), r.PathValue("id"))
	answerDraft(w, r, d, err)
}

// listChanges returns the changes one agent asked for
// @Summary List the changes an agent asked for
// @Description List the changes one agent asked for, newest first. Those who may read what the agent found see them all, and anyone else those they asked for or may approve. Read one and decide it at /api/v1/actions.
// @Tags tasks
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param task_id query string true "Agent ID"
// @Param run_id query string false "Only the changes this run of it asked for, and the undoing of them"
// @Param status query string false "Only these statuses, separated by commas: pending, approving, executing, succeeded, failed, stale, rejected, expired, refused or undone"
// @Param search query string false "Only changes with this in their summary or target"
// @Param counts query bool false "Add how many match the other filters, by status"
// @Param limit query int false "At most this many, up to 100" default(25)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} ChangeList
// @Failure 400 {object} Refusal
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 501 {object} common.CodedError
// @ID listTaskProposals
// @Router /api/v1/task-proposals [get]
func (h *Handler) listChanges(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := actions.Filter{Search: q.Get("search"), Limit: common.ParseLimit(q.Get("limit"), runsPage, maxPage), Offset: common.ParseOffset(q.Get("offset"))}
	for _, s := range strings.Split(q.Get("status"), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if !slices.Contains(actions.Statuses, s) {
			invalid(w, "status must be one of "+strings.Join(actions.Statuses, ", "))
			return
		}
		f.Status = append(f.Status, s)
	}
	counts, _, ok := flag(w, r, "counts")
	if !ok {
		return
	}
	id := q.Get("task_id")
	if uuid.Validate(id) != nil {
		invalid(w, "task_id is needed, and must be an agent's ID: every change is at /api/v1/actions")
		return
	}
	t, readable, err := h.service.Readable(r.Context(), principal(r), id)
	if err != nil {
		respond(w, r, err)
		return
	}
	f.TaskID, f.RunID = t.ID, q.Get("run_id")
	out := ChangeList{Proposals: []*actionsAPI.Action{}, Limit: f.Limit, Offset: f.Offset}
	if counts {
		out.Counts = map[string]int{}
	}
	if h.changes == nil {
		common.RespondJSON(w, http.StatusOK, out)
		return
	}
	var list []*actions.Proposal
	if readable {
		list, out.Total, err = h.changes.ListForTask(r.Context(), t.ID, f)
	} else {
		list, out.Total, err = h.changes.List(r.Context(), principal(r), f)
	}
	if err == nil && counts {
		if readable {
			out.Counts, err = h.changes.CountsForTask(r.Context(), t.ID, f)
		} else {
			out.Counts, err = h.changes.Counts(r.Context(), principal(r), f)
		}
	}
	if err == nil {
		out.Proposals, err = h.presenter.Present(r.Context(), actionsAPI.SignIn(r), list...)
	}
	if err != nil {
		respond(w, r, err)
		return
	}
	for _, p := range out.Proposals {
		// The runner's signed receipts are long: a change's own page has them.
		p.PlanReceipt, p.ExecuteReceipt = nil, nil
	}
	common.RespondJSON(w, http.StatusOK, out)
}
