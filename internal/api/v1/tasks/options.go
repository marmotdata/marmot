package tasks

import (
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	core "github.com/marmotdata/marmot/internal/core/tasks"
)

// TaskAnswer is an agent with what the person looking may do about it now.
type TaskAnswer struct {
	*core.Task
	Can Options `json:"can"`
	// Takeover is there when saving the agent would take it over from someone else, and says who would own it and who it would run as. Tell the person before they save.
	Takeover *core.Takeover `json:"takeover,omitempty"`
} // @name TaskWithOptions

// Options is what the person looking may do about an agent. They advise: each route works everything out again and may still refuse.
type Options struct {
	// Change is saving, renaming, pausing and deleting it, stopping its runs, discarding held events and pausing or resuming its actions.
	Change common.Option `json:"change"`
	// Run is running it now, on its held events too.
	Run common.Option `json:"run"`
	// Resume is whether it may be switched on. It says nothing about whether it is on already: enabled does.
	Resume common.Option `json:"resume"`
	// ReadResults is reading what its runs found and did. A run says so for itself in can.read_result.
	ReadResults common.Option `json:"read_results"`
} // @name TaskOptions

// RunAnswer is a run with what the person looking may do about it now.
type RunAnswer struct {
	*core.Run
	Can RunOptions `json:"can"`
} // @name TaskRunWithOptions

// RunOptions is what the person looking may do about a run.
type RunOptions struct {
	Cancel common.Option `json:"cancel"`
	// ReadResult is reading its result, its steps and what started it, which are left out where it is not allowed.
	ReadResult common.Option `json:"read_result"`
} // @name TaskRunOptions

// CapabilitiesAnswer is what agents can do on this instance, and what the person looking may do with them.
type CapabilitiesAnswer struct {
	core.Capabilities
	Can CapabilityOptions `json:"can"`
} // @name TaskCapabilitiesWithOptions

// CapabilityOptions is what the person looking may do that is not about one agent.
type CapabilityOptions struct {
	Create common.Option `json:"create"`
	// Draft is drafting one from a sentence, which takes a model for chat.
	Draft common.Option `json:"draft"`
	// ManageAlertSources is setting up what may send to a webhook.
	ManageAlertSources common.Option `json:"manage_alert_sources"`
} // @name TaskCapabilityOptions

// option words why something cannot be done, or allows it when why is nil.
func option(why error) common.Option {
	if why == nil {
		return common.Option{Allowed: true}
	}
	_, out, known := classify(why)
	if !known {
		log.Warn().Err(why).Msg("Working out what someone may do about an agent failed")
		out.Error = "Marmot could not check whether this can be done. Try again"
	}
	return common.Option{Code: out.Code, Reason: common.Sentence(out.Error)}
}

// mayManage is what every route that changes something asks before it looks at the agent. byHand is for those the assistant may not use.
func mayManage(r *http.Request, byHand bool) error {
	switch p := principal(r); {
	case p == nil || !p.HasPermission(resource, actionManage):
		return errMayNotEdit
	case byHand && origin.IsAssistant(r.Context()):
		return errAssistant
	}
	return nil
}

func first(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// present adds to agents what whoever sent r may do about them.
func (h *Handler) present(r *http.Request, list ...*core.Task) ([]*TaskAnswer, error) {
	rights, err := h.service.Rights(r.Context(), actor(r), list...)
	if err != nil {
		return nil, err
	}
	manage := mayManage(r, true)
	out := make([]*TaskAnswer, 0, len(list))
	for i, t := range list {
		a := &TaskAnswer{Task: t, Can: Options{
			Change:      option(first(manage, rights[i].Change)),
			Run:         option(first(manage, rights[i].Run)),
			Resume:      option(first(manage, rights[i].Resume)),
			ReadResults: option(rights[i].Read),
		}}
		if a.Can.Change.Allowed {
			if a.Takeover, err = h.service.Takeover(r.Context(), actor(r), t); err != nil {
				return nil, err
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// presentRuns is present for runs.
func (h *Handler) presentRuns(r *http.Request, list ...*core.Run) ([]*RunAnswer, error) {
	rights, err := h.service.RunRights(r.Context(), actor(r), list...)
	if err != nil {
		return nil, err
	}
	manage := mayManage(r, false)
	out := make([]*RunAnswer, 0, len(list))
	for i, run := range list {
		out = append(out, &RunAnswer{Run: run, Can: RunOptions{Cancel: option(first(manage, rights[i].Cancel)), ReadResult: option(rights[i].Read)}})
	}
	return out, nil
}

// answer sends an agent, or why there is none.
func (h *Handler) answer(w http.ResponseWriter, r *http.Request, status int, t *core.Task, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	out, err := h.present(r, t)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, status, out[0])
}

func (h *Handler) answerRun(w http.ResponseWriter, r *http.Request, status int, run *core.Run, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	out, err := h.presentRuns(r, run)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, status, out[0])
}
