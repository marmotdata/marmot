package team

import (
	"context"
	"fmt"
	"strings"

	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// maxNamed is how many of the owners a source names are looked up for one asset.
const maxNamed = 10

// OwnersNamed finds the people and teams that owners named by a source stand for, by the name given, such as @acme/data from CODEOWNERS or an address from dbt. A name nobody has, or several have, is left out, and one of somebody whose account is closed gives an owner without a name, marked Closed: it only reads, so nobody is made an owner, told of it or created.
func (s *Service) OwnersNamed(ctx context.Context, names []string) (map[string]*Owner, error) {
	out := map[string]*Owner{}
	for _, name := range names[:min(len(names), maxNamed)] {
		found, err := s.repo.OwnersNamed(ctx, readHandle(name))
		if err != nil {
			return nil, err
		}
		if len(found) == 1 {
			out[name] = found[0]
		}
	}
	return out, nil
}

// handle is a name split by what it can stand for. Empty parts match nothing.
type handle struct {
	// login is a GitHub login, which is no Marmot username: two people may go by the same one.
	login string
	email string
	// name is a team's or a person's, group a single sign-on group's and slug a team's as a host writes it, which only fits a team without a group of its own: the group says which organisation's team it is.
	name, group, slug string
}

func readHandle(name string) handle {
	name = strings.ToLower(strings.TrimSpace(name))
	bare, at := strings.CutPrefix(name, "@")
	_, team, inside := strings.Cut(bare, "/")
	switch {
	case at && inside:
		return handle{group: bare, slug: mrn.Slug(team[strings.LastIndex(team, "/")+1:])}
	case at:
		return handle{login: bare}
	case strings.Contains(name, "@"):
		return handle{email: name}
	}
	return handle{name: name, group: name}
}

// OwnersNamed lists the people and teams a handle could stand for, at most two of them. Someone whose account is closed counts, since the name may be theirs, and is given without who they are when alone.
func (r *PostgresRepository) OwnersNamed(ctx context.Context, h handle) ([]*Owner, error) {
	rows, err := r.db.Query(ctx, `
		SELECT 'user', u.id::text, u.name, u.username, NULL::text, u.profile_picture, `+ownership.ClosedSQL+`
		FROM users u
		WHERE $1 <> '' AND EXISTS (SELECT 1 FROM user_identities i WHERE i.user_id = u.id AND i.provider = 'github' AND lower(i.provider_data->>'login') = $1)
			OR $2 <> '' AND (lower(u.username) = $2 OR EXISTS (SELECT 1 FROM user_identities i WHERE i.user_id = u.id AND lower(i.provider_email) = $2))
			OR $3 <> '' AND (lower(u.username) = $3 OR lower(u.name) = $3)
		UNION ALL
		SELECT 'team', t.id::text, t.name, NULL, NULL, NULL, false
		FROM teams t
		WHERE $3 <> '' AND translate(lower(t.name), '-_', '  ') = translate($3, '-_', '  ')
			OR $5 <> '' AND trim(BOTH '-' FROM regexp_replace(lower(t.name), '[^[:alnum:]._]+', '-', 'g')) = $5 AND NOT EXISTS (SELECT 1 FROM sso_team_mappings m WHERE m.team_id = t.id)
			OR $4 <> '' AND EXISTS (SELECT 1 FROM sso_team_mappings m WHERE m.team_id = t.id AND lower(m.sso_group_name) = $4)
		LIMIT 2`, h.login, h.email, h.name, h.group, h.slug)
	if err != nil {
		return nil, fmt.Errorf("looking up a named owner: %w", err)
	}
	defer rows.Close()
	var out []*Owner
	for rows.Next() {
		o := &Owner{}
		if err := rows.Scan(&o.Type, &o.ID, &o.Name, &o.Username, &o.Email, &o.ProfilePicture, &o.Closed); err != nil {
			return nil, fmt.Errorf("reading a named owner: %w", err)
		}
		out = append(out, o)
	}
	if len(out) == 1 && out[0].Closed {
		return []*Owner{{Type: OwnerTypeUser, Closed: true}}, rows.Err()
	}
	return out, rows.Err()
}
