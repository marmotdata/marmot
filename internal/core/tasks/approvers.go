package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// Who approves. A binding may name the people and teams who may approve its changes; with none named it is the pipeline's owner and the administrators. The actions service decides who that is each time it matters. Owning the task gives nobody a say, and approverpool.go says whom its owner may name.

// maxApprovers bounds the people and teams one binding may name.
const maxApprovers = 20

// queryer is a pool or a transaction.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// normaliseApprovers checks the shape of a binding's approvers and drops repeats and anything read only.
func normaliseApprovers(field string, in []ApproverRef) ([]ApproverRef, error) {
	if len(in) > maxApprovers {
		return nil, invalid(field, fmt.Sprintf("must have at most %d entries", maxApprovers))
	}
	out := make([]ApproverRef, 0, len(in))
	for i, a := range in {
		f := fmt.Sprintf("%s[%d]", field, i)
		a.Type = strings.TrimSpace(a.Type)
		if a.Type != ApproverUser && a.Type != ApproverTeam {
			return nil, invalid(f+".type", "must be user or team")
		}
		id, err := uuid.Parse(strings.TrimSpace(a.ID))
		if err != nil {
			return nil, invalid(f+".id", "is not a user or team id")
		}
		ref := ApproverRef{Type: a.Type, ID: id.String()}
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out, nil
}

// savedApprovers is what is stored of approvers: type and id only.
func savedApprovers(in []ApproverRef) ([]byte, error) {
	out := make([]ApproverRef, 0, len(in))
	for _, a := range in {
		out = append(out, ApproverRef{Type: a.Type, ID: a.ID})
	}
	return json.Marshal(out)
}

func decodeApprovers(raw []byte) ([]ApproverRef, error) {
	out := []ApproverRef{}
	if len(raw) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decoding approvers: %w", err)
	}
	return out, nil
}

// approverKey is an approver's key in the name lookup.
func approverKey(a ApproverRef) string { return a.Type + ":" + a.ID }

// approverNames looks up the people and teams refs name, keyed by approverKey. A person who is no longer active is left out, as is a team that was deleted.
func approverNames(ctx context.Context, q queryer, refs []ApproverRef) (map[string]ApproverRef, error) {
	out := map[string]ApproverRef{}
	var users, teams []string
	for _, a := range refs {
		switch a.Type {
		case ApproverUser:
			users = append(users, a.ID)
		case ApproverTeam:
			teams = append(teams, a.ID)
		}
	}
	if len(users)+len(teams) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		SELECT 'user', id::text, name, username, COALESCE(profile_picture, '') FROM users
		WHERE id::text = ANY($1) AND active
		UNION ALL
		SELECT 'team', id::text, name, '', '' FROM teams WHERE id::text = ANY($2)`, users, teams)
	if err != nil {
		return nil, fmt.Errorf("reading approvers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a ApproverRef
		if err := rows.Scan(&a.Type, &a.ID, &a.Name, &a.Username, &a.ProfilePicture); err != nil {
			return nil, fmt.Errorf("reading approver: %w", err)
		}
		if a.Name == "" {
			a.Name = a.Username
		}
		out[approverKey(a)] = a
	}
	return out, rows.Err()
}

// fillApproverNames fills in the names of every approver in lists, in one lookup. One that no longer resolves keeps its id, with no name.
func (s *store) fillApproverNames(ctx context.Context, lists ...[]ApproverRef) error {
	var all []ApproverRef
	for _, l := range lists {
		all = append(all, l...)
	}
	names, err := approverNames(ctx, s.db, all)
	if err != nil {
		return err
	}
	for _, l := range lists {
		for i, a := range l {
			if n, ok := names[approverKey(a)]; ok {
				l[i] = n
			}
		}
	}
	return nil
}

// checkApprovers checks that everyone a write binding names to approve exists and may be named by whoever saves the task, fills in their names and asks the actions service whether enough people could approve what the task would ask for. It runs once who the task runs as is known. When that cannot be told, because no runner has reported the tool yet, the task is saved: it is worked out again for every change.
func (s *Service) checkApprovers(ctx context.Context, t *Task) error {
	bs, runAs := t.Actions, t.RunAs
	var by auth.Principal
	for i := range bs {
		b := &bs[i]
		field := fmt.Sprintf("actions[%d]", i)
		if b.Risk == int(pluginsdk.RiskRead) {
			b.Approvers = []ApproverRef{}
			continue
		}
		names, err := approverNames(ctx, s.store.db, b.Approvers)
		if err != nil {
			return err
		}
		for j, a := range b.Approvers {
			n, ok := names[approverKey(a)]
			if !ok {
				what := "person"
				if a.Type == ApproverTeam {
					what = "team"
				}
				return invalid(fmt.Sprintf("%s.approvers[%d]", field, j), fmt.Sprintf("no %s here has id %s", what, a.ID))
			}
			b.Approvers[j] = n
		}
		if len(b.Approvers) > 0 {
			id, err := s.store.pipelineID(ctx, b.Source)
			if err != nil {
				return err
			}
			n, err := s.checkNamed(ctx, s.store.db, t.Owner, id, b.Approvers)
			if err != nil {
				return err
			}
			if len(n.strangers) > 0 {
				ref := n.strangers[0]
				return invalid(fmt.Sprintf("%s.approvers[%d]", field, slices.Index(b.Approvers, ref)), n.strangerMessage(ref, b.Source))
			}
		}
		if s.actions == nil {
			continue
		}
		// One that is switched off is in no runner's policy yet, which says nothing about who may ask for it: the task waits, paused, until someone switches it on
		if off, err := s.switchedOff(ctx, b.Source, b.Action); err != nil {
			return err
		} else if off {
			continue
		}
		if by == nil {
			id, err := s.access.Resolve(ctx, runAs)
			if err != nil {
				return fmt.Errorf("resolving who the task runs as: %w", err)
			}
			by = id.Principal()
		}
		// Asked as if a reason held it back, since any change may meet one: a binding that needs no approval still needs someone who could give it.
		err = s.actions.Reachable(ctx, by, b.Source, b.Action, b.rule("Its run read something sensitive", false))
		var refusal *actions.Refusal
		switch {
		case errors.Is(err, actions.ErrNotAllowed):
			why := strings.TrimPrefix(err.Error(), actions.ErrNotAllowed.Error()+": ")
			return invalid(field+".approvers", fmt.Sprintf("nobody could approve %s: %s", bindingTitle(b), why))
		case errors.As(err, &refusal) && refusal.Denied:
			return invalid(field, fmt.Sprintf("%s could not ask for %s: %s", runAs.Name, bindingTitle(b), strings.TrimSuffix(refusal.Message, ".")))
		}
	}
	return nil
}

// rule is what the binding asks of an approval, with why a change that could have run without one waits.
func (b *ActionBinding) rule(because string, read bool) actions.Rule {
	return actions.Rule{Approvals: b.Approvals, Because: because, BecauseRead: read, Approvers: approverRefs(b.Approvers)}
}

// approverRefs is refs as the actions service names people and teams.
func approverRefs(refs []ApproverRef) []actions.ApproverRef {
	var out []actions.ApproverRef
	for _, a := range refs {
		out = append(out, actions.ApproverRef{Type: a.Type, ID: a.ID})
	}
	return out
}

func bindingTitle(b *ActionBinding) string { return cmp.Or(b.Title, b.Action) }
