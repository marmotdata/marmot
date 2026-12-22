package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Who approves. Every write that needs approval names the people and teams who may approve it; nobody else is told of it or may approve it, and they still need tool:approve. A team is resolved to its members when it matters (on notifying and on approving), so joining or leaving a team takes effect at once. The count stays how many distinct people from that set approve.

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

// approverMembers lists the active people refs names, directly or as members of the teams it names, each once.
func approverMembers(ctx context.Context, q queryer, refs []ApproverRef) ([]string, error) {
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
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT u.id::text FROM users u
		WHERE u.active AND (u.id::text = ANY($1)
			OR EXISTS (SELECT 1 FROM team_members tm WHERE tm.user_id = u.id AND tm.team_id::text = ANY($2)))
		ORDER BY u.id`, users, teams)
	if err != nil {
		return nil, fmt.Errorf("reading who may approve: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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

// holdsApprove reports whether the user can act now and may approve changes.
func (s *Service) holdsApprove(ctx context.Context, userID string) bool {
	if s.access == nil {
		return false
	}
	id, err := s.access.Resolve(ctx, RunAs{Type: RunAsUser, ID: userID})
	return err == nil && id.Can("tool", "approve")
}

// checkApprovers holds each write binding's approvers to who is there: every write names someone (a write that runs without approval still falls back to them when its run read sensitive data), everyone it names exists, and enough of them could approve (they hold the permission and, for a destructive write, are not the person the task acts as). It fills in their names. It runs once the task's run-as is known.
func (s *Service) checkApprovers(ctx context.Context, bs []ActionBinding, runAs RunAs) error {
	for i := range bs {
		b := &bs[i]
		field := fmt.Sprintf("actions[%d].approvers", i)
		if b.Risk == int(pluginsdk.RiskRead) {
			b.Approvers = []ApproverRef{}
			continue
		}
		if len(b.Approvers) == 0 {
			return invalid(field, fmt.Sprintf("name who approves %s", bindingTitle(b)))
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
				return invalid(fmt.Sprintf("%s[%d]", field, j), fmt.Sprintf("no %s here has id %s", what, a.ID))
			}
			b.Approvers[j] = n
		}
		members, err := approverMembers(ctx, s.store.db, b.Approvers)
		if err != nil {
			return err
		}
		available := 0
		for _, id := range members {
			if b.Risk >= int(pluginsdk.RiskDestructive) && runAs.Type == RunAsUser && runAs.ID == id {
				continue
			}
			if s.holdsApprove(ctx, id) {
				available++
			}
		}
		if need := max(1, b.Approvals); available < need {
			return invalid(field, fmt.Sprintf("%s needs %d approvals, and only %d of the people named can approve it", bindingTitle(b), need, available))
		}
	}
	return nil
}

func bindingTitle(b *ActionBinding) string { return cmp.Or(b.Title, b.Action) }

// isNamedApprover reports whether the user is one of the people p waits on, directly or through a team.
func isNamedApprover(ctx context.Context, q queryer, p *Proposal, userID string) (bool, error) {
	members, err := approverMembers(ctx, q, p.Approvers)
	if err != nil {
		return false, err
	}
	return slices.Contains(members, userID), nil
}

// namedApproverSQL is true when the user in parameter $n is one of the people proposal p waits on, directly or through a team.
func namedApproverSQL(n int) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM jsonb_array_elements(p.approvers) ap WHERE
		(ap->>'type' = 'user' AND ap->>'id' = $%[1]d)
		OR (ap->>'type' = 'team' AND EXISTS (SELECT 1 FROM team_members tm
			WHERE tm.team_id::text = ap->>'id' AND tm.user_id::text = $%[1]d)))`, n)
}

// WaitingOn names who a proposal waits on, for a message: "DevEx, Alice".
func (p *Proposal) WaitingOn() string {
	names := make([]string, 0, len(p.Approvers))
	for _, a := range p.Approvers {
		names = append(names, cmp.Or(a.Name, a.Username, a.ID))
	}
	return strings.Join(names, ", ")
}
