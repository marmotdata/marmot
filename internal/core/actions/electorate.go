package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// electorate is who may approve a change now.
type electorate struct {
	// all are the people who may, and those who could if their accounts were active or they were named. The ones the change waits on have counts set.
	all []Member
	// named are the people and teams it waits on, empty for whoever may approve on the pipeline anyway.
	named []ApproverRef
}

// electorate works out who p waits on. Those it names count while its guard says so. For an undo they count only when they may approve on the pipeline without being named, whatever the guard says: whoever named them did so for the change and not for this. When that leaves fewer than p needs, everyone who may approve without being named is asked, so it does not wait on people who cannot answer.
//
// It is asked again each time rather than saved, through the transaction that decides, so a right someone loses is lost at once.
func (s *Service) electorate(ctx context.Context, q Queryer, p *Proposal) (*electorate, error) {
	return electorateOf(ctx, q, p, func(named []ApproverRef) ([]Member, error) {
		return s.deps.People.Members(ctx, q, p.PipelineID, named)
	}, s.guard)
}

func electorateOf(ctx context.Context, q Queryer, p *Proposal, members func([]ApproverRef) ([]Member, error), guard func(*Proposal) (Guard, error)) (*electorate, error) {
	anyone := func() (*electorate, error) {
		all, err := members(nil)
		for i := range all {
			all[i].counts = true
		}
		return &electorate{all: all, named: []ApproverRef{}}, err
	}
	if len(p.Approvers) == 0 {
		return anyone()
	}
	given, err := members(p.Approvers)
	if err != nil {
		return nil, err
	}
	kept := []ApproverRef(nil)
	if p.UndoOf == "" {
		// Without a guard nothing here is approved or run, and turning it down is for those who may approve anyway.
		if g, err := guard(p); err == nil {
			if kept, err = g.Approvers(ctx, q, alike(p)); err != nil {
				return nil, fmt.Errorf("working out who may still approve a change: %w", err)
			}
		}
		if slices.EqualFunc(kept, p.Approvers, func(a, b ApproverRef) bool { return a.Type == b.Type && a.ID == b.ID }) {
			for i := range given {
				given[i].counts = given[i].Named
			}
			return &electorate{all: given, named: p.Approvers}, nil
		}
	}
	out := &electorate{named: kept}
	if out.all, err = members(kept); err != nil {
		return nil, err
	}
	n, lost := 0, false
	for _, m := range given {
		if _, ok := find(out.all, m.ID); m.Named && !ok {
			lost = true
		}
	}
	for i, m := range out.all {
		was, ok := find(given, m.ID)
		if out.all[i].counts = ok && was.Named && (m.Named || p.UndoOf != ""); out.all[i].counts && m.Active && !p.actsAs(m) {
			n++
		}
	}
	if n < max(p.approvalsFloor, 1) {
		return anyone()
	}
	if p.UndoOf != "" {
		out.named = p.Approvers
		if lost {
			out.named = nil
			for _, m := range out.all {
				if m.counts {
					out.named = append(out.named, ApproverRef{Type: ApproverUser, ID: m.ID})
				}
			}
		}
	}
	return out, nil
}

// actsAs reports whether m is who a task acts as in a destructive change, who is never one of the people it needs.
func (p *Proposal) actsAs(m Member) bool {
	return p.Risk >= int(pluginsdk.RiskDestructive) && p.OriginKind() == OriginTaskRun && p.RunAs.Type == ApproverUser && p.RunAs.ID == m.ID
}

// alike is everything of a change its electorate depends on.
func alike(p *Proposal) *Proposal {
	kind, _, _ := strings.Cut(p.Origin, ":")
	out := &Proposal{Origin: kind + ":any", TaskID: p.TaskID, PipelineID: p.PipelineID, Source: p.Source, Action: p.Action, Risk: p.Risk, ApprovalsRequired: p.approvalsFloor,
		RunAs: RunAs{Type: p.RunAs.Type, ID: p.RunAs.ID}, Approvers: p.Approvers, approvalsFloor: p.approvalsFloor}
	if p.UndoOf != "" {
		out.UndoOf = "yes"
	}
	return out
}

// namedFor returns the changes that name approvers and wait, or waited, on a person. Which of those named still count is for a guard to say, so it cannot be asked of the database.
func (s *Service) namedFor(ctx context.Context, userID string, f Filter) ([]string, error) {
	rows, err := s.db.Query(ctx, `
		SELECT array_agg(p.id::text), split_part(p.origin, ':', 1) || ':any', COALESCE(p.task_id::text, ''), COALESCE(p.pipeline_id::text, ''), p.source, p.action, p.risk, p.approvals_required,
			p.run_as_type, p.run_as_id, p.approvers, CASE WHEN p.undo_of IS NULL THEN '' ELSE 'yes' END
		FROM task_action_proposals p
		WHERE jsonb_array_length(p.approvers) > 0 AND ($1 = '' OR p.id::text = $1) AND ($2 = '' OR p.task_id::text = $2) AND ($4 = '' OR p.pipeline_id::text = $4) AND (NOT $3 OR (p.status IN ('pending', 'approving') AND p.expires_at > NOW()))
		GROUP BY 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12`, f.id, f.TaskID, f.Waiting, f.PipelineID)
	if err != nil {
		return nil, fmt.Errorf("reading who changes wait on: %w", err)
	}
	type group struct {
		ids []string
		p   *Proposal
	}
	groups, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (group, error) {
		g := group{p: &Proposal{}}
		var approvers []byte
		if err := r.Scan(&g.ids, &g.p.Origin, &g.p.TaskID, &g.p.PipelineID, &g.p.Source, &g.p.Action, &g.p.Risk, &g.p.approvalsFloor, &g.p.RunAs.Type, &g.p.RunAs.ID, &approvers, &g.p.UndoOf); err != nil {
			return g, err
		}
		g.p.ApprovalsRequired = g.p.approvalsFloor
		return g, json.Unmarshal(approvers, &g.p.Approvers)
	})
	if err != nil {
		return nil, fmt.Errorf("reading who changes wait on: %w", err)
	}
	asked := make([]*Proposal, 0, len(groups))
	for _, g := range groups {
		asked = append(asked, g.p)
	}
	facts, out := s.listFacts(ctx, asked), []string{}
	for _, g := range groups {
		voters, err := facts.electorate(ctx, g.p)
		if err != nil {
			return nil, err
		}
		if m, ok := find(active(voters.all), userID); ok && m.counts {
			out = append(out, g.ids...)
		}
	}
	return out, nil
}
