package pagerduty

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
)

// publicTeam is the default role of a team whose objects everyone in the account can see. A private team's is "none".
const publicTeam = "manager"

// teamReaders is how many teams are read at once.
const teamReaders = 4

// errTeamsUnread is why a run that needs to know which teams are private cannot go on.
var errTeamsUnread = errors.New("telling a private team's objects apart needs a key that may read teams")

// teamAccess says which teams are public. An object is hidden when it belongs to teams and none of them is public.
type teamAccess struct {
	public map[string]bool
	// untold is set when PagerDuty gives no team's role, so nothing can be told apart.
	untold bool
}

// listTeams lists the account's teams.
func listTeams(ctx context.Context, c *client) ([]team, error) {
	teams, err := listAll[team](ctx, c, "/teams", "teams", nil)
	if err != nil {
		return nil, fmt.Errorf("listing PagerDuty teams: %w", err)
	}
	return teams, nil
}

// readAccess tells the public teams. A team listed without its role is read on its own when wanted, which spares a tool the teams it does not ask about.
func readAccess(ctx context.Context, c *client, teams []team, wanted func(id string) bool) (*teamAccess, error) {
	var unsaid []int
	told := false
	for i, t := range teams {
		if t.DefaultRole != "" {
			told = true
		} else if wanted(t.ID) {
			unsaid = append(unsaid, i)
		}
	}
	roles, errs := make([]string, len(unsaid)), make([]error, len(unsaid))
	var wg sync.WaitGroup
	slots := make(chan struct{}, teamReaders)
	for n, i := range unsaid {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			var out struct {
				Team team `json:"team"`
			}
			errs[n] = c.get(ctx, "/teams/"+url.PathEscape(teams[i].ID), nil, &out)
			roles[n] = out.Team.DefaultRole
		}()
	}
	wg.Wait()
	access := &teamAccess{public: map[string]bool{}}
	for _, t := range teams {
		access.public[t.ID] = t.DefaultRole == publicTeam
	}
	read := false
	for n, i := range unsaid {
		if err := errs[n]; err != nil {
			if !refused(err) {
				return nil, fmt.Errorf("reading PagerDuty team %s: %w", teams[i].ID, err)
			}
			continue
		}
		read = true
		told = told || roles[n] != ""
		// PagerDuty documents a public team as the default.
		access.public[teams[i].ID] = roles[n] == publicTeam || roles[n] == ""
	}
	access.untold = read && !told
	return access, nil
}

// refused reports whether PagerDuty has nothing by an ID that the key may read, or the account's plan has no such thing.
func refused(err error) bool {
	s := statusOf(err)
	return s == http.StatusNotFound || s == http.StatusForbidden || s == http.StatusPaymentRequired
}

func (a *teamAccess) hidden(teams []ref) bool {
	return !a.untold && len(teams) > 0 && !slices.ContainsFunc(teams, func(t ref) bool { return a.public[t.ID] })
}

// restrict drops what belongs only to private teams from what a run read, and the names of what it dropped from the rest.
func (a *teamAccess) restrict(r *account, config *Config) {
	if a.untold {
		if len(r.teams) > 0 {
			log.Warn().Msg("PagerDuty does not say which teams are private, so nothing is left out; use a key that sees only what everyone may")
		}
		return
	}
	gone := map[string]bool{}
	leave := func(assetType, id string) {
		gone[id] = true
		r.left = append(r.left, leftOut{config.AssetMRN(assetType, provider, id), assetType})
	}
	for _, t := range r.teams {
		if !a.public[t.ID] {
			leave(teamType, t.ID)
		}
	}
	r.teams = slices.DeleteFunc(r.teams, func(t team) bool { return gone[t.ID] })
	r.policies = keepOpen(a, r.policies, func(p *escalationPolicy) { leave(policyType, p.ID) }, func(p *escalationPolicy) *[]ref { return &p.Teams })
	r.schedules = keepOpen(a, r.schedules, func(s *schedule) { leave(scheduleType, s.ID) }, func(s *schedule) *[]ref { return &s.Teams })
	r.services = keepOpen(a, r.services, func(s *service) {
		leave(serviceType, s.ID)
		// An integration feeds its service and is in nothing.
		for _, in := range s.Integrations {
			r.left = append(r.left, leftOut{config.AssetMRN(integrationType, provider, s.ID, in.ID), integrationType})
		}
	}, func(s *service) *[]ref { return &s.Teams })
	r.business = slices.DeleteFunc(r.business, func(b businessService) bool {
		if b.Team == nil || b.Team.ID == "" || !a.hidden([]ref{*b.Team}) {
			return false
		}
		leave(businessServiceType, b.ID)
		return true
	})
	if len(gone) == 0 {
		return
	}
	log.Warn().Int("left_out", len(gone)).Msg("Left out PagerDuty's private teams and what belongs only to them")

	// Of a kind that was not read, nothing says which belong to a private team.
	isGone := func(o ref) bool {
		return gone[o.ID] || !config.IncludeSchedules && strings.HasPrefix(o.Type, "schedule") || !config.IncludeEscalationPolicies && strings.HasPrefix(o.Type, "escalation_policy")
	}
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
		if p := r.services[i].EscalationPolicy; p != nil && isGone(*p) {
			r.services[i].EscalationPolicy = nil
		}
	}
}

// keepOpen returns the objects not hidden, each without the private teams it also belongs to, and hands the others to leave.
func keepOpen[T any](a *teamAccess, items []T, leave func(*T), of func(*T) *[]ref) []T {
	var kept []T
	for i := range items {
		teams := of(&items[i])
		if a.hidden(*teams) {
			leave(&items[i])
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
