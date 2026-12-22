package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// directoryPermissions are the permissions that let someone look people up by name, any one of them being enough. They are the ones the user and owner searches of the API ask for.
var directoryPermissions = [][2]string{
	{"users", "view"}, {"assets", "manage"}, {"glossary", "manage"}, {"teams", "manage"}, {"ingestion", "manage"},
}

// checkReportsTo holds who a task reports to, as actor asked for it, to who is there: one active person or one team. Nil leaves it to the task's owner. kept is who the task reports to already, which an edit may always leave as it is. A person or team that does not exist and one actor may not look up get the same answer.
func (s *Service) checkReportsTo(ctx context.Context, actor Actor, to, kept *ReportsTo) (*ReportsTo, error) {
	if to == nil {
		return nil, nil
	}
	const field = "reports_to"
	if to.Type != ApproverUser && to.Type != ApproverTeam {
		return nil, invalid(field+".type", "must be user or team")
	}
	id, err := uuid.Parse(to.ID)
	if err != nil {
		return nil, invalid(field+".id", "is not a user or team id")
	}
	out := &ReportsTo{Type: to.Type, ID: id.String()}
	query, what := `SELECT COALESCE(NULLIF(name, ''), username) FROM users WHERE id = $1 AND active AND username <> 'anonymous'`, "person"
	if to.Type == ApproverTeam {
		query, what = `SELECT name FROM teams WHERE id = $1`, "team"
	}
	missing := invalid(field, "no such "+what)
	same := kept != nil && kept.Type == out.Type && kept.ID == out.ID
	if !same && !maySee(actor.Principal, out) {
		return nil, missing
	}
	err = s.store.db.QueryRow(ctx, query, id).Scan(&out.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, fmt.Errorf("reading who a task reports to: %w", err)
	}
	return out, nil
}

// maySee reports whether p may look up the person or team to names. Everyone sees themselves.
func maySee(p auth.Principal, to *ReportsTo) bool {
	switch {
	case p == nil:
		return false
	case p.IsAdmin():
		return true
	case to.Type == ApproverTeam:
		return p.HasPermission("teams", "view")
	case p.Type() == auth.PrincipalTypeUser && p.ID() == to.ID:
		return true
	}
	return slices.ContainsFunc(directoryPermissions, func(d [2]string) bool { return p.HasPermission(d[0], d[1]) })
}
