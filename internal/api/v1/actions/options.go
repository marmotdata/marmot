package actions

import (
	"context"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
)

// Action is a change with what the person looking may do about it now.
type Action struct {
	*core.Proposal
	Can Options `json:"can"`
	// Card is what to know before deciding, left out of a list.
	Card *core.Card `json:"card,omitempty"`
} // @name ToolAction

// Options is what the person looking may do about a change. Replan plans it again against the target as it is now. They advise: the route works everything out again and may still refuse.
type Options struct {
	Approve common.Option `json:"approve"`
	Reject  common.Option `json:"reject"`
	Replan  common.Option `json:"replan"`
	Undo    common.Option `json:"undo"`
	// FollowUp says that the same change was made where the target is defined.
	FollowUp common.Option `json:"follow_up"`
	// DontAskAgain approves it and does not ask again about this tool on this target for 30 days: send dont_ask_again with the approval. Says is what the person agrees to, to show with it, and is empty when it is not allowed.
	DontAskAgain common.Option `json:"dont_ask_again"`
	Says         string        `json:"dont_ask_again_says,omitempty"`
} // @name ToolActionOptions

// present adds to changes what whoever sent r may do about them.
func (h *Handler) present(r *http.Request, ps ...*core.Proposal) ([]*Action, error) {
	return h.Present(r.Context(), SignIn(r), ps...)
}

// Present adds to changes what whoever signed in with in may do about them, for what shows them other than over this API. It decides nothing.
func (h *Handler) Present(ctx context.Context, in core.SignIn, ps ...*core.Proposal) ([]*Action, error) {
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	can, err := h.service.Can(ctx, in, ids...)
	if err != nil {
		return nil, err
	}
	out := make([]*Action, 0, len(ps))
	for _, p := range ps {
		o := can[p.ID]
		// A list does not know with what someone signed in, so only this says whether they may.
		p.CanApprove = o.Approve.Allowed
		out = append(out, &Action{Proposal: p, Can: Options{
			Approve: option(o.Approve), Reject: option(o.Reject), Replan: option(o.Replan), Undo: option(o.Undo), FollowUp: option(o.FollowUp),
			DontAskAgain: option(o.DontAskAgain), Says: o.Says,
		}})
	}
	return out, nil
}

func option(o core.Option) common.Option {
	return common.Option{Allowed: o.Allowed, Code: o.Code, Reason: common.Sentence(o.Reason), Needs: o.Needs}
}
