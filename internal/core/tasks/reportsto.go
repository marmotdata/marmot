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

// checkReportsTo holds who a task reports to, as actor asked for it, to who is there: one active person, one team or one channel a team set up. Nil leaves it to the task's owner. kept is who the task reports to already, which an edit may always leave as it is. A person, team or channel that does not exist and one actor may not choose get the same answer.
func (s *Service) checkReportsTo(ctx context.Context, actor Actor, to, kept *ReportsTo) (*ReportsTo, error) {
	if to == nil {
		return nil, nil
	}
	const field = "reports_to"
	if to.Type != ApproverUser && to.Type != ApproverTeam && to.Type != ReportsToChannel {
		return nil, invalid(field+".type", "must be user, team or channel")
	}
	id, err := uuid.Parse(to.ID)
	if err != nil {
		return nil, invalid(field+".id", "is not the id of a user, a team or a team's channel")
	}
	out := &ReportsTo{Type: to.Type, ID: id.String()}
	query, what := `SELECT COALESCE(NULLIF(name, ''), username), '', '' FROM users WHERE id = $1 AND active AND username <> 'anonymous'`, "person"
	same := kept != nil && kept.Type == out.Type && kept.ID == out.ID
	switch to.Type {
	case ApproverTeam:
		query, what = `SELECT name, '', '' FROM teams WHERE id = $1`, "team"
	case ReportsToChannel:
		query, what = `SELECT channel_name, provider, connection_id || ' ' || channel_id FROM chat_destinations WHERE id = $1`, "channel"
	}
	missing := invalid(field, "no such "+what)
	if !same {
		may := maySee(actor.Principal, out)
		if to.Type == ReportsToChannel {
			if may, err = s.mayReportTo(ctx, actor.Principal, id); err != nil {
				return nil, err
			}
		}
		if !may {
			return nil, missing
		}
	}
	err = s.store.db.QueryRow(ctx, query, id).Scan(&out.Name, &out.Provider, &out.place)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing
	}
	if err != nil {
		return nil, fmt.Errorf("reading who a task reports to: %w", err)
	}
	return out, nil
}

// mayReportTo reports whether p may have a task report to a channel: one in use, that whoever may manage its team's channels has set up, in a team p is in. An administrator may choose any.
func (s *Service) mayReportTo(ctx context.Context, p auth.Principal, channel uuid.UUID) (bool, error) {
	if p == nil {
		return false, nil
	}
	userID := ""
	if p.Type() == auth.PrincipalTypeUser {
		userID = p.ID()
	}
	var may bool
	err := s.store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM chat_destinations d WHERE d.id = $1 AND d.enabled
		AND ($2 OR EXISTS (SELECT 1 FROM team_members m WHERE m.team_id = d.team_id AND m.user_id::text = $3)))`, channel, p.IsAdmin(), userID).Scan(&may)
	if err != nil {
		return false, fmt.Errorf("reading who may report to a channel: %w", err)
	}
	return may, nil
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
