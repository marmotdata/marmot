package tasks

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
)

// Who a task may name. Its approvers may be narrowed to fewer of the people who may approve for the pipeline anyway by whoever saves it, but anyone else counts only on the word of someone who may approve there themselves: otherwise a person could name themselves and approve changes to a pipeline that is not theirs. That word is the task's owner's, who is always whoever saved it last, and it is asked again for every change, so it ends when they or the pipeline move on. A service account approves nothing, so it cannot give it.

// named is what a task's owner may make of the approvers it names for one pipeline.
type named struct {
	// kept are the refs that count, with a team that only partly does given as those of its members who do.
	kept []ApproverRef
	// strangers are the refs that bring in someone who may not approve for the pipeline, when the owner may not either.
	strangers []ApproverRef
	// pool is who may approve there without being named, by username.
	pool []string
}

// checkNamed works out which of refs count for a pipeline in a task owner saved, reading through q.
func (s *Service) checkNamed(ctx context.Context, q actions.Queryer, owner *TaskOwner, pipelineID string, refs []ApproverRef) (*named, error) {
	out := &named{kept: refs}
	if len(refs) == 0 {
		return out, nil
	}
	members, err := s.people.Members(ctx, q, pipelineID, nil)
	if err != nil {
		return nil, err
	}
	pool := map[string]bool{}
	for _, m := range members {
		if m.Active {
			pool[m.ID] = true
			out.pool = append(out.pool, m.Username)
		}
	}
	if owner != nil && owner.Type == RunAsUser && pool[owner.ID] {
		return out, nil
	}
	teams, err := teamPeople(ctx, q, refs)
	if err != nil {
		return nil, err
	}
	out.kept = nil
	keep := func(ref ApproverRef) {
		if !slices.ContainsFunc(out.kept, func(k ApproverRef) bool { return k.Type == ref.Type && k.ID == ref.ID }) {
			out.kept = append(out.kept, ref)
		}
	}
	for _, ref := range refs {
		people := []string{ref.ID}
		if ref.Type == ApproverTeam {
			people = teams[ref.ID]
		}
		var in []string
		for _, id := range people {
			if pool[id] {
				in = append(in, id)
			}
		}
		switch {
		case len(in) < len(people):
			out.strangers = append(out.strangers, ref)
			for _, id := range in {
				keep(ApproverRef{Type: ApproverUser, ID: id})
			}
		case len(in) > 0:
			keep(ref)
		}
	}
	return out, nil
}

// teamPeople are the active members of each team refs name.
func teamPeople(ctx context.Context, q actions.Queryer, refs []ApproverRef) (map[string][]string, error) {
	var teams []string
	for _, r := range refs {
		if r.Type == ApproverTeam {
			teams = append(teams, r.ID)
		}
	}
	out := map[string][]string{}
	if len(teams) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT tm.team_id::text, tm.user_id::text FROM team_members tm JOIN users u ON u.id = tm.user_id
		WHERE tm.team_id::text = ANY($1) AND u.active ORDER BY 1, 2`, teams)
	if err != nil {
		return nil, fmt.Errorf("reading who is in a team: %w", err)
	}
	var team, person string
	if _, err := pgx.ForEachRow(rows, []any{&team, &person}, func() error {
		out[team] = append(out[team], person)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading who is in a team: %w", err)
	}
	return out, nil
}

// pipelineID is the id of the pipeline with a name, or empty when there is none.
func (s *store) pipelineID(ctx context.Context, name string) (string, error) {
	var id string
	if err := s.db.QueryRow(ctx, `SELECT COALESCE((SELECT id::text FROM ingestion_schedules WHERE name = $1), '')`, name).Scan(&id); err != nil {
		return "", fmt.Errorf("reading pipeline %s: %w", name, err)
	}
	return id, nil
}

// strangerMessage says why ref cannot be named and who could name them.
func (n *named) strangerMessage(ref ApproverRef, pipeline string) string {
	who := ref.Name + " may not"
	if ref.Type == ApproverTeam {
		who = "not everyone in " + ref.Name + " may"
	}
	can := "nobody here may yet, so give the pipeline an owner first"
	if len(n.pool) > 0 {
		can = orList(n.pool) + " can name them, in an agent they save themselves"
	}
	return fmt.Sprintf("%s approve changes to %s, and only someone who may can let others: %s", who, pipeline, can)
}

// orList names the first few of names.
func orList(names []string) string {
	const most = 3
	if len(names) > most {
		names = append(slices.Clone(names[:most]), "someone else who may")
	}
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// dropStrangers takes out of a draft the approvers the person drafting may not name, with a note, since a save would refuse them. A check that fails is left to the save's own.
func (s *Service) dropStrangers(ctx context.Context, actor Actor, d *Draft) error {
	for i := range d.Writes {
		b := &d.Writes[i].Binding
		if len(b.Approvers) == 0 {
			continue
		}
		id, err := s.store.pipelineID(ctx, b.Source)
		if err != nil {
			return err
		}
		n, err := s.checkNamed(ctx, s.store.db, actor.owner(), id, b.Approvers)
		if err != nil {
			return err
		}
		for _, ref := range n.strangers {
			b.Approvers = slices.DeleteFunc(b.Approvers, func(a ApproverRef) bool { return a.Type == ref.Type && a.ID == ref.ID })
			note := sanitizeLine(truncate(capitalize(n.strangerMessage(ref, b.Source))+".", draftNoteRunes))
			if len(d.Dropped) < maxBindings {
				d.Dropped = append(d.Dropped, note)
			}
			d.issues = append(d.issues, draftIssue{Code: "approver_not_allowed", Note: note, noted: true})
		}
	}
	return nil
}
