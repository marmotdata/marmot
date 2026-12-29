package pagerduty

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/rs/zerolog/log"
)

// publicTeam is the default role of a team whose objects everyone in the account can see. A private team's is "none".
const publicTeam = "manager"

// errTeamsUnread is why a run that needs to know which teams are private cannot go on.
var errTeamsUnread = errors.New("telling a private team's objects apart needs a key that may read teams")

// teamAccess says which teams are public. An object is hidden when it belongs to teams and none of them is public.
type teamAccess struct {
	public map[string]bool
	// untold is set when PagerDuty gives no team's role, so nothing can be told apart.
	untold bool
}

// readTeams lists the account's teams and tells the public ones. A team listed without its role is read on its own when wanted, which spares a tool the teams it does not ask about.
func readTeams(ctx context.Context, c *client, wanted func(id string) bool) ([]team, *teamAccess, error) {
	teams, err := listAll[team](ctx, c, "/teams", "teams", nil)
	if err != nil {
		return nil, nil, fmt.Errorf("listing PagerDuty teams: %w", err)
	}
	access := &teamAccess{public: map[string]bool{}}
	told := slices.ContainsFunc(teams, func(t team) bool { return t.DefaultRole != "" })
	for _, t := range teams {
		role := t.DefaultRole
		if role == "" && wanted(t.ID) {
			var out struct {
				Team team `json:"team"`
			}
			if err := c.get(ctx, "/teams/"+url.PathEscape(t.ID), nil, &out); err != nil && !refused(err) {
				return nil, nil, fmt.Errorf("reading PagerDuty team %s: %w", t.ID, err)
			} else if err == nil && out.Team.DefaultRole == "" && !told {
				// Neither the list nor the team itself carries a role, so no other team will either.
				access.untold = true
				return teams, access, nil
			}
			role = out.Team.DefaultRole
			told = told || role != ""
		}
		access.public[t.ID] = role == publicTeam
	}
	return teams, access, nil
}

// refused reports whether PagerDuty has nothing by an ID that the key may read.
func refused(err error) bool {
	s := statusOf(err)
	return s == http.StatusNotFound || s == http.StatusForbidden
}

func (a *teamAccess) hidden(teams []ref) bool {
	return !a.untold && len(teams) > 0 && !slices.ContainsFunc(teams, func(t ref) bool { return a.public[t.ID] })
}

// restrict drops what belongs only to private teams from what a run read, and the names of what it dropped from the rest.
func (a *teamAccess) restrict(r *account) {
	if a.untold {
		if len(r.teams) > 0 {
			log.Warn().Msg("PagerDuty does not say which teams are private, so nothing is left out; use a key that sees only what everyone may")
		}
		return
	}
	gone := map[string]bool{}
	for _, t := range r.teams {
		if !a.public[t.ID] {
			gone[t.ID] = true
		}
	}
	r.teams = slices.DeleteFunc(r.teams, func(t team) bool { return gone[t.ID] })
	r.policies = keepOpen(a, r.policies, gone, func(p *escalationPolicy) (string, *[]ref) { return p.ID, &p.Teams })
	r.schedules = keepOpen(a, r.schedules, gone, func(s *schedule) (string, *[]ref) { return s.ID, &s.Teams })
	r.services = keepOpen(a, r.services, gone, func(s *service) (string, *[]ref) { return s.ID, &s.Teams })
	r.business = slices.DeleteFunc(r.business, func(b businessService) bool {
		if b.Team == nil || b.Team.ID == "" || !a.hidden([]ref{*b.Team}) {
			return false
		}
		gone[b.ID] = true
		return true
	})
	if len(gone) == 0 {
		return
	}
	log.Warn().Int("left_out", len(gone)).Msg("Left out PagerDuty's private teams and what belongs only to them")

	isGone := func(o ref) bool { return gone[o.ID] }
	for i := range r.policies {
		for j := range r.policies[i].EscalationRules {
			rule := &r.policies[i].EscalationRules[j]
			rule.Targets = slices.DeleteFunc(rule.Targets, isGone)
		}
	}
	for i := range r.schedules {
		r.schedules[i].EscalationPolicies = slices.DeleteFunc(r.schedules[i].EscalationPolicies, isGone)
	}
	for i := range r.services {
		if p := r.services[i].EscalationPolicy; p != nil && gone[p.ID] {
			r.services[i].EscalationPolicy = nil
		}
	}
}

// keepOpen returns the objects not hidden, each without the private teams it also belongs to, and notes the IDs of the others in gone.
func keepOpen[T any](a *teamAccess, items []T, gone map[string]bool, of func(*T) (string, *[]ref)) []T {
	var kept []T
	for i := range items {
		id, teams := of(&items[i])
		if a.hidden(*teams) {
			gone[id] = true
			continue
		}
		*teams = slices.DeleteFunc(*teams, func(t ref) bool { return !a.public[t.ID] })
		kept = append(kept, items[i])
	}
	return kept
}

// inTeams reports whether anything the run read belongs to a team.
func (r *account) inTeams() bool {
	return slices.ContainsFunc(r.policies, func(p escalationPolicy) bool { return len(p.Teams) > 0 }) ||
		slices.ContainsFunc(r.schedules, func(s schedule) bool { return len(s.Teams) > 0 }) ||
		slices.ContainsFunc(r.services, func(s service) bool { return len(s.Teams) > 0 }) ||
		slices.ContainsFunc(r.business, func(b businessService) bool { return b.Team != nil && b.Team.ID != "" })
}
