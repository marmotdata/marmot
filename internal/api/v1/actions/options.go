package actions

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
)

// Action is a change with what the person looking may do about it now.
type Action struct {
	*core.Proposal
	Can Options `json:"can"`
	// Cancelled is set for a rejected change that whoever asked for it took back themselves, rather than one someone else declined. For an undo that is whoever asked for the undo.
	Cancelled bool `json:"cancelled"`
} // @name ToolAction

// Options is what the person looking may do about a change. Replan plans it again against the target as it is now. They advise: the route works everything out again and may still refuse.
type Options struct {
	Approve common.Option `json:"approve"`
	Reject  common.Option `json:"reject"`
	Replan  common.Option `json:"replan"`
	Undo    common.Option `json:"undo"`
} // @name ToolActionOptions

// present adds to changes what whoever sent r may do about them.
func (h *Handler) present(r *http.Request, ps ...*core.Proposal) ([]*Action, error) {
	return h.Present(r.Context(), signIn(r), ps...)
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
	cancelled, err := h.cancelled(ctx, ps)
	if err != nil {
		return nil, err
	}
	out := make([]*Action, 0, len(ps))
	for _, p := range ps {
		o := can[p.ID]
		// A list does not know with what someone signed in, so only this says whether they may.
		p.CanApprove = o.Approve.Allowed
		out = append(out, &Action{Proposal: p, Cancelled: cancelled[p.ID], Can: Options{
			Approve: option(o.Approve), Reject: option(o.Reject), Replan: option(o.Replan), Undo: option(o.Undo),
		}})
	}
	return out, nil
}

func option(o core.Option) common.Option {
	return common.Option{Allowed: o.Allowed, Code: o.Code, Reason: common.Sentence(o.Reason), Needs: o.Needs}
}

// cancelled finds which rejected changes their own asker rejected. A decision is recorded under a name, as is whoever asked, so someone renamed in between counts as someone else.
func (h *Handler) cancelled(ctx context.Context, ps []*core.Proposal) (map[string]bool, error) {
	ids := []string{}
	for _, p := range ps {
		if p.Status == core.StatusRejected {
			ids = append(ids, p.ID)
		}
	}
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := h.db.Query(ctx, `
		SELECT p.id::text FROM task_action_proposals p LEFT JOIN users u ON u.id::text = p.undo_asked_by
		WHERE p.id = ANY($1::uuid[]) AND p.status = 'rejected'
			AND p.decided_by = CASE WHEN p.undo_asked_by = '' THEN p.actor ELSE 'user:' || replace(u.username, ':', '%3A') END`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading who took changes back: %w", err)
	}
	var id string
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error { out[id] = true; return nil }); err != nil {
		return nil, fmt.Errorf("reading who took changes back: %w", err)
	}
	return out, nil
}
