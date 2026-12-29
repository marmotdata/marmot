package pagerduty

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// newFakeWithSecurity adds a private team, Security, with a policy, schedule, service, business service and incident of its own, and puts it on Payments DB beside two public teams.
func newFakeWithSecurity(t *testing.T) *fake {
	f := newFake(t)
	team := pdRef("PTEAM09", "team_reference", "Security")
	f.teams = append(f.teams, map[string]any{"id": "PTEAM09", "type": "team", "name": "Security", "description": "Hush", "html_url": "https://example.pagerduty.com/teams/PTEAM09", "default_role": "none"})
	f.policies = append(f.policies, map[string]any{"id": "PEP0009", "type": "escalation_policy", "name": "Security on-call", "teams": []any{team}})
	f.schedules = append(f.schedules, map[string]any{"id": "PSCHED9", "type": "schedule", "name": "Security primary", "teams": []any{team}})
	f.services = append(f.services, map[string]any{"id": "PSVC009", "type": "service", "name": "Breach desk", "status": "active", "teams": []any{team},
		"escalation_policy": pdRef("PEP0009", "escalation_policy_reference", "Security on-call"),
		"integrations":      []any{map[string]any{"id": "PINT009", "type": "events_api_v2_inbound_integration", "name": "Breach feed", "summary": "Breach feed"}}})
	f.business = append(f.business, map[string]any{"id": "PBIZ009", "type": "business_service", "name": "Breach response", "team": team})
	f.incidents["PINC009"] = incidentObj("PINC009", 49, "Breach at a customer", "triggered", "PSVC009", "2026-12-20T09:20:00Z")
	f.windows["PMW0009"] = map[string]any{"id": "PMW0009", "start_time": "2026-12-20T09:00:00Z", "end_time": "2026-12-20T11:00:00Z", "services": []any{pdRef("PSVC009", "service_reference", "Breach desk")}}
	// Names of what is private also reach what is public.
	f.services[1]["teams"] = append(f.services[1]["teams"].([]any), team)
	f.services[1]["escalation_policy"] = pdRef("PEP0009", "escalation_policy_reference", "Security on-call")
	f.schedules[0]["escalation_policies"] = append(f.schedules[0]["escalation_policies"].([]any), pdRef("PEP0009", "escalation_policy_reference", "Security on-call"))
	rule := f.policies[0]["escalation_rules"].([]any)[0].(map[string]any)
	rule["targets"] = append(rule["targets"].([]any), pdRef("PSCHED9", "schedule_reference", "Security primary"))
	return f
}

func securityListedAs(f *fake, role any) {
	for _, t := range f.teams {
		if t["id"] == "PTEAM09" {
			if role == nil {
				delete(t, "default_role")
			} else {
				t["default_role"] = role
			}
		}
	}
}

func catalogue(t *testing.T, f *fake, extra map[string]any) (*pluginsdk.DiscoveryResult, string) {
	t.Helper()
	config := pluginsdk.RawConfig{"token": testKey}
	for k, v := range extra {
		config[k] = v
	}
	result, err := (&Source{baseURL: f.srv.URL}).Discover(t.Context(), config)
	require.NoError(t, err)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	return result, string(raw)
}

func assetNames(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range r.Assets {
		out = append(out, *a.Name)
	}
	slices.Sort(out)
	return out
}

func TestDiscoverLeavesOutPrivateTeams(t *testing.T) {
	public, _ := catalogue(t, newFake(t), nil)
	for name, change := range map[string]func(*fake){
		"private":                     func(*fake) {},
		"a role not known here":       func(f *fake) { securityListedAs(f, "observer") },
		"private once read by itself": func(f *fake) { securityListedAs(f, nil); f.roles = map[string]any{"PTEAM09": "none"} },
		"the only role, once every team is read": func(f *fake) {
			for _, team := range f.teams {
				delete(team, "default_role")
			}
			f.roles = map[string]any{"PTEAM09": "none"}
		},
		"a team the key may not read":    func(f *fake) { securityListedAs(f, nil); f.fail["/teams/PTEAM09"] = http.StatusForbidden },
		"a team that is not in the list": func(f *fake) { f.teams = f.teams[:2] },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeWithSecurity(t)
			change(f)
			result, raw := catalogue(t, f, nil)
			assert.Equal(t, assetNames(public), assetNames(result))
			assert.Equal(t, edges(public), edges(result))
			for _, word := range []string{"Security", "Breach", "PSVC009", "PEP0009", "PSCHED9"} {
				assert.NotContains(t, raw, word)
			}
			assert.Empty(t, f.reqs(http.MethodGet, "/service_dependencies/technical_services/PSVC009"))
		})
	}
	t.Run("teams not catalogued", func(t *testing.T) {
		_, raw := catalogue(t, newFakeWithSecurity(t), map[string]any{"include_teams": false})
		assert.NotContains(t, raw, "Security")
		assert.NotContains(t, raw, "Breach")
	})
}

func TestDiscoverKeepsWhatPagerDutyDoesNotTellApart(t *testing.T) {
	f := newFakeWithSecurity(t)
	for _, team := range f.teams {
		delete(team, "default_role")
	}
	result, _ := catalogue(t, f, nil)
	assert.Contains(t, assetNames(result), "Breach desk")
	assert.Len(t, f.reqs(http.MethodGet, "/teams/"), len(f.teams), "a role may yet come with the last team")

	f = newFakeWithSecurity(t)
	securityListedAs(f, nil)
	f.roles = map[string]any{"PTEAM09": "manager"}
	result, _ = catalogue(t, f, nil)
	assert.Contains(t, assetNames(result), "Breach desk")

	// PagerDuty documents a public team as the default of a role that is not sent.
	f = newFakeWithSecurity(t)
	f.teams[0]["default_role"] = "manager"
	securityListedAs(f, nil)
	result, _ = catalogue(t, f, nil)
	assert.Contains(t, assetNames(result), "Breach desk")
}

func TestDiscoverWithoutTheTeamsPermission(t *testing.T) {
	config := pluginsdk.RawConfig{"token": testKey, "include_teams": false}
	f := newFake(t)
	f.fail["/teams"] = http.StatusForbidden
	_, err := (&Source{baseURL: f.srv.URL}).Discover(t.Context(), config)
	require.ErrorContains(t, err, "a key that may read teams")
	// An empty list beside things that belong to teams doesn't make those private either.
	f.teams = nil
	delete(f.fail, "/teams")
	_, err = (&Source{baseURL: f.srv.URL}).Discover(t.Context(), config)
	require.ErrorContains(t, err, "a key that may read teams")
	f.fail["/teams"] = http.StatusForbidden

	for _, objects := range [][]map[string]any{f.policies, f.schedules, f.services} {
		for _, o := range objects {
			o["teams"] = []any{}
		}
	}
	f.business = nil
	result, err := (&Source{baseURL: f.srv.URL}).Discover(t.Context(), config)
	require.NoError(t, err)
	assert.Contains(t, assetNames(result), "Checkout API")
}

func TestToolsAnswerForAPrivateTeamAsForNone(t *testing.T) {
	const absent = "PNONE99"
	for name, role := range map[string]any{"private": "none", "not known here": "observer"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeWithSecurity(t)
			securityListedAs(f, role)
			s := newToolSource(f)
			run := func(tool, param, id string) error {
				req := toolReq(tool, map[string]any{param: id})
				if tool == toolListOpenIncidents || tool == toolGetIncident {
					_, err := s.ExecuteTool(t.Context(), toolConfig("PSVC001"), req)
					return err
				}
				_, err := s.PlanTool(t.Context(), toolConfig("PSVC001"), req)
				return err
			}
			for _, tc := range [][3]string{
				{toolGetIncident, "incident_id", "PINC009"},
				{toolListOpenIncidents, "service_id", "PSVC009"},
				{toolAcknowledge, "incident_id", "PINC009"},
				{toolResolve, "incident_id", "PINC009"},
				{toolEndMaintenance, "window_id", "PMW0009"},
			} {
				none, hidden := run(tc[0], tc[1], absent), run(tc[0], tc[1], tc[2])
				require.Error(t, none)
				require.Error(t, hidden)
				assert.Equal(t, codes.NotFound, codeOf(hidden), tc[0])
				assert.Equal(t, strings.ReplaceAll(none.Error(), absent, tc[2]), hidden.Error())
				assert.ErrorContains(t, hidden, "the connection may lack a permission")
			}
			assert.Empty(t, f.reqs(http.MethodGet, "/incidents/PINC009/"), "no notes or timeline are read")
			// What a public team may see too is read, and a write outside the scope is still told so.
			for _, id := range []string{"PSVC001", "PSVC002"} {
				require.NoError(t, run(toolListOpenIncidents, "service_id", id))
			}
			require.NoError(t, run(toolGetIncident, "incident_id", "PINC002"))
			assert.Equal(t, codes.PermissionDenied, codeOf(run(toolAcknowledge, "incident_id", "PINC002")))
		})
	}
}

func TestToolsReadAPrivateServiceTheConfigNames(t *testing.T) {
	f := newFakeWithSecurity(t)
	s := newToolSource(f)
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolGetIncident, map[string]any{"incident_id": "PINC009"}),
		toolReq(toolListOpenIncidents, map[string]any{"service_id": "PSVC009"}),
	} {
		res, err := s.ExecuteTool(t.Context(), toolConfig("PSVC009"), req)
		require.NoError(t, err)
		assert.Contains(t, string(res.Output), "Breach at a customer")
	}
	assert.Empty(t, f.reqs(http.MethodGet, "/teams"))
}

func TestAReadPagerDutyRefusesIsAnsweredForAsForNone(t *testing.T) {
	for _, path := range []string{"/incidents/PINC001", "/services/PSVC001", "/teams", "/incidents/PINC001/notes", "/incidents/PINC001/log_entries"} {
		f := newFake(t)
		f.fail[path] = http.StatusForbidden
		_, err := newToolSource(f).ExecuteTool(t.Context(), toolConfig(), toolReq(toolGetIncident, map[string]any{"incident_id": "PINC001"}))
		assert.Equal(t, codes.NotFound, codeOf(err), path)
		assert.EqualError(t, err, "rpc error: code = NotFound desc = incident PINC001: not there to be read through Marmot. If you can open it in PagerDuty, the connection may lack a permission: it needs a key that may read incidents, services and teams. Marmot also leaves out what only some people may see", path)
	}
}

func TestDiscoverDropsNamesOfKindsItDidNotRead(t *testing.T) {
	for _, off := range [][]string{{"include_schedules"}, {"include_escalation_policies"}, {"include_schedules", "include_escalation_policies"}} {
		extra := map[string]any{}
		for _, o := range off {
			extra[o] = false
		}
		_, raw := catalogue(t, newFakeWithSecurity(t), extra)
		assert.NotContains(t, raw, "Security")
		assert.NotContains(t, raw, "PEP0009")
	}
	_, raw := catalogue(t, newFake(t), map[string]any{"include_escalation_policies": false})
	assert.Contains(t, raw, "Payments on-call", "without a private team a service keeps the name of its policy")
}

func TestDiscoverReadsTeamsAFewAtATime(t *testing.T) {
	f := newFake(t)
	for i := range 30 {
		f.teams = append(f.teams, map[string]any{"id": fmt.Sprintf("PMANY%d", i), "type": "team", "name": "Many"})
	}
	var mu sync.Mutex
	now, most := 0, 0
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		next.ServeHTTP(w, r)
		mu.Lock()
		now--
		mu.Unlock()
	})
	catalogue(t, f, map[string]any{"include_dependencies": false})
	assert.Greater(t, most, 1)
	assert.LessOrEqual(t, most, 4)
}

// The smallest plan has no teams, business services or dependencies.
func TestTheSmallestPlanWithTheRestTurnedOff(t *testing.T) {
	f := newFake(t)
	for _, objects := range [][]map[string]any{f.policies, f.schedules, f.services} {
		for _, o := range objects {
			o["teams"] = []any{}
		}
	}
	for _, path := range []string{"/teams", "/business_services", "/escalation_policies", "/schedules"} {
		f.fail[path] = http.StatusPaymentRequired
	}
	result, _ := catalogue(t, f, map[string]any{
		"include_teams": false, "include_business_services": false, "include_dependencies": false,
		"include_escalation_policies": false, "include_schedules": false, "include_integrations": false,
	})
	assert.Equal(t, []string{"Checkout API", "Payments DB"}, assetNames(result))
	_, err := newToolSource(f).ExecuteTool(t.Context(), toolConfig(), toolReq(toolGetIncident, map[string]any{"incident_id": "PINC001"}))
	assert.NoError(t, err)
}

func TestAnIncidentIsReadWithoutAPolicyThatFails(t *testing.T) {
	f := newFakeWithSecurity(t)
	f.incidents["PINC002"]["escalation_policy"] = pdRef("PEP0001", "escalation_policy_reference", "The policy")
	f.fail["/escalation_policies/PEP0001"] = http.StatusInternalServerError
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolGetIncident, map[string]any{"incident_id": "PINC002"}),
		toolReq(toolListOpenIncidents, map[string]any{"service_id": "PSVC002"}),
	} {
		res, err := newToolSource(f).ExecuteTool(t.Context(), toolConfig("PSVC001"), req)
		require.NoError(t, err)
		assert.Contains(t, string(res.Output), "PINC002")
		assert.NotContains(t, string(res.Output), "The policy")
	}
}

func TestReadsLeaveOutAPrivateTeamsEscalationPolicy(t *testing.T) {
	for policy, stays := range map[string]bool{"PEP0009": false, "PEP0001": true} {
		f := newFakeWithSecurity(t)
		f.incidents["PINC002"]["escalation_policy"] = pdRef(policy, "escalation_policy_reference", "The policy")
		for _, req := range []pluginsdk.ToolRequest{
			toolReq(toolGetIncident, map[string]any{"incident_id": "PINC002"}),
			toolReq(toolListOpenIncidents, map[string]any{"service_id": "PSVC002"}),
		} {
			res, err := newToolSource(f).ExecuteTool(t.Context(), toolConfig("PSVC001"), req)
			require.NoError(t, err)
			assert.Equal(t, stays, strings.Contains(string(res.Output), "The policy"), "%s %s", req.Tool, policy)
		}
	}
}

func TestACallReadsTheTeamsOnce(t *testing.T) {
	f := newFakeWithSecurity(t)
	for _, team := range f.teams {
		delete(team, "default_role")
	}
	f.roles = map[string]any{"PTEAM01": "manager", "PTEAM02": "manager", "PTEAM09": "none"}
	for _, id := range []string{"PEP0002", "PEP0003"} {
		p := maps.Clone(f.policies[0])
		p["id"], p["teams"] = id, []any{pdRef("PTEAM01", "team_reference", "Payments"), pdRef("PTEAM09", "team_reference", "Security")}
		f.policies = append(f.policies, p)
		inc := incidentObj("PINC"+id, 60, "Another", "triggered", "PSVC002", "2026-12-20T09:20:00Z")
		inc["escalation_policy"] = pdRef(id, "escalation_policy_reference", "Policy "+id)
		f.incidents["PINC"+id] = inc
	}
	res, err := newToolSource(f).ExecuteTool(t.Context(), toolConfig("PSVC001"), toolReq(toolListOpenIncidents, map[string]any{"service_id": "PSVC002"}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), "Policy PEP0003")
	assert.Len(t, f.reqs(http.MethodGet, "/teams"), 1+len(uniquePaths(f.reqs(http.MethodGet, "/teams/"))), "one list, and each team at most once")
}

func uniquePaths(reqs []recorded) map[string]bool {
	out := map[string]bool{}
	for _, r := range reqs {
		out[r.Path] = true
	}
	return out
}
