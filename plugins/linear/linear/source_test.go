package linear

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testAPIKey     = "lin_api_test-key-never-logged"
	testOAuthToken = "lin_oauth_test-token"
)

// fakeLinear answers the GraphQL queries discovery sends, from a fixed
// workspace of two teams.
type fakeLinear struct {
	t   *testing.T
	srv *httptest.Server

	mu    sync.Mutex
	auths []string
	// queries records each query's operation and variables.
	queries []map[string]any
	// limited answers the next n queries 429.
	limited int
	// opsVisibility is the visibility of the team Operations.
	opsVisibility any
	// engVisibility is that of the team Engineering, public when unset.
	engVisibility any
	// noTeams lists no team and no project.
	noTeams bool
	// noEngineering lists neither the team Engineering nor its project.
	noEngineering bool
	// opsShares puts the issue of Operations in Engineering's project.
	opsShares bool
}

func newFake(t *testing.T) *fakeLinear {
	f := &fakeLinear{t: t, opsVisibility: "public"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func issueNode(id, ident, title, stateType, teamID string, project map[string]any) map[string]any {
	n := map[string]any{
		"id": id, "identifier": ident, "title": title, "description": "Details of " + ident,
		"url": "https://linear.app/acme/issue/" + ident, "priorityLabel": "High", "estimate": 3,
		"createdAt": "2026-11-01T00:00:00.000Z", "updatedAt": "2026-11-20T00:00:00.000Z",
		"state":    map[string]any{"name": stateType, "type": stateType},
		"assignee": map[string]any{"name": "Alice Smith", "displayName": "alice"},
		"creator":  map[string]any{"name": "", "displayName": "bob"},
		"labels":   map[string]any{"nodes": []any{map[string]any{"name": "bug"}, map[string]any{"name": "bug"}}},
		"project":  project, "cycle": map[string]any{"number": 7},
		"_team": teamID,
	}
	return n
}

var fakeIssues = []map[string]any{
	issueNode("i1", "ENG-1", "Flaky deploys", "started", "t-eng", map[string]any{"id": "p-1", "name": "Platform"}),
	issueNode("i2", "ENG-2", "Write runbook", "unstarted", "t-eng", nil),
	issueNode("i3", "ENG-3", "Old thing", "completed", "t-eng", nil),
	issueNode("i4", "OPS-1", "Rotate keys", "started", "t-ops", nil),
}

func (f *fakeLinear) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	require.NoError(f.t, json.NewDecoder(r.Body).Decode(&req))
	f.mu.Lock()
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.queries = append(f.queries, map[string]any{"query": req.Query, "vars": req.Variables})
	limited := f.limited > 0
	if limited {
		f.limited--
	}
	f.mu.Unlock()

	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	auth := r.Header.Get("Authorization")
	if auth != testAPIKey && auth != "Bearer "+testOAuthToken {
		write(http.StatusBadRequest, map[string]any{"errors": []any{map[string]any{"message": "Authentication required, not authenticated", "extensions": map[string]any{"code": "AUTHENTICATION_ERROR"}}}})
		return
	}
	if limited {
		w.Header().Set("Retry-After", "1")
		write(http.StatusTooManyRequests, map[string]any{"errors": []any{map[string]any{"message": "Rate limit exceeded", "extensions": map[string]any{"code": "RATELIMITED"}}}})
		return
	}
	page := func(nodes []map[string]any) map[string]any {
		// One node per page, so every listing is paged through.
		start := 0
		if a, ok := req.Variables["after"].(string); ok {
			start, _ = strconv.Atoi(a)
		}
		if start >= len(nodes) {
			return map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}}
		}
		return map[string]any{
			"nodes":    nodes[start : start+1],
			"pageInfo": map[string]any{"hasNextPage": start+1 < len(nodes), "endCursor": strconv.Itoa(start + 1)},
		}
	}
	q := req.Query
	if f.noTeams && (strings.HasPrefix(q, "query Teams") || strings.Contains(q, "projects(first")) {
		write(200, map[string]any{"data": map[string]any{"teams": page(nil), "projects": page(nil)}})
		return
	}
	unlisted := func(n map[string]any) bool { return f.noEngineering && (n["id"] == "t-eng" || n["id"] == "p-1") }
	switch {
	case strings.Contains(q, "organization"):
		write(200, map[string]any{"data": map[string]any{"organization": map[string]any{"name": "Acme", "urlKey": "acme"}}})
	case strings.HasPrefix(q, "query Teams"):
		write(200, map[string]any{"data": map[string]any{"teams": page(slices.DeleteFunc([]map[string]any{
			{"id": "t-eng", "key": "ENG", "name": "Engineering", "description": "Builds things", "visibility": cmp.Or(f.engVisibility, "public"), "cyclesEnabled": true, "createdAt": "2025-01-01T00:00:00.000Z"},
			{"id": "t-ops", "key": "OPS", "name": "Operations", "visibility": f.opsVisibility, "cyclesEnabled": false},
		}, unlisted))}})
	case strings.Contains(q, "projects(first"):
		write(200, map[string]any{"data": map[string]any{"projects": page(slices.DeleteFunc([]map[string]any{
			{"id": "p-1", "slugId": "platform-abc", "name": "Platform", "description": "Shared platform", "content": "# Platform\n\nThe plan.",
				"url": "https://linear.app/acme/project/platform-abc", "progress": 0.5, "startDate": "2026-10-01", "targetDate": nil,
				"status": map[string]any{"name": "In Progress", "type": "started"}, "lead": map[string]any{"name": "Carol King"},
				"teams": map[string]any{"nodes": []any{map[string]any{"id": "t-eng", "key": "ENG"}}}},
			{"id": "p-2", "slugId": "ops-only", "name": "Ops only", "url": "https://linear.app/acme/project/ops-only",
				"status": map[string]any{"name": "Planned", "type": "planned"},
				"teams":  map[string]any{"nodes": []any{map[string]any{"id": "t-ops", "key": "OPS"}}}},
		}, unlisted))}})
	case strings.Contains(q, "issues(first"):
		team := req.Variables["team"]
		open := strings.Contains(q, `nin: ["completed", "canceled"]`)
		var nodes []map[string]any
		for _, n := range fakeIssues {
			st := n["state"].(map[string]any)["type"]
			if f.opsShares && n["_team"] == "t-ops" {
				n = maps.Clone(n)
				n["project"] = fakeIssues[0]["project"]
			}
			if n["_team"] == team && (!open || st != "completed" && st != "canceled") {
				nodes = append(nodes, n)
			}
		}
		write(200, map[string]any{"data": map[string]any{"issues": page(nodes)}})
	case strings.Contains(q, "cycles(first"):
		write(200, map[string]any{"data": map[string]any{"team": map[string]any{"cycles": page([]map[string]any{
			{"id": "c7", "number": 7, "name": nil, "startsAt": "2026-11-24T00:00:00.000Z", "endsAt": "2026-12-08T00:00:00.000Z", "isActive": true, "progress": 0.2},
		})}}})
	default:
		write(400, map[string]any{"errors": []any{map[string]any{"message": "unknown query"}}})
	}
}

func (f *fakeLinear) discover(t *testing.T, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	raw := pluginsdk.RawConfig{"token": testAPIKey}
	for k, v := range extra {
		raw[k] = v
	}
	s := &Source{endpoint: f.srv.URL}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	result, err := s.Discover(context.Background(), raw)
	require.NoError(t, err)
	return result
}

func byName(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.Name] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -> "+e.Target)
	}
	return out
}

func names(m map[string]pluginsdk.Asset) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestDiscoverWorkspace(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"tags": []string{"linear"}})

	assets := byName(result)
	assert.ElementsMatch(t, []string{
		"Engineering", "Operations", "Platform", "Ops only",
		"ENG-1", "ENG-2", "OPS-1",
	}, names(assets), "completed issues and cycles are left out by default")

	eng := assets["Engineering"]
	assert.Equal(t, "Team", eng.Type)
	assert.Equal(t, "mrn://asset/team/linear/eng", *eng.MRN)
	assert.Equal(t, "https://linear.app/acme/team/ENG", eng.ExternalLinks[0].URL)

	platform := assets["Platform"]
	assert.Equal(t, "Project", platform.Type)
	assert.Equal(t, "Carol King", platform.Metadata["owner"])
	assert.Equal(t, "Shared platform", *platform.Description)
	assert.Equal(t, "started", platform.Metadata["status_type"])

	issue := assets["ENG-1"]
	assert.Equal(t, "Issue", issue.Type)
	assert.Equal(t, "Flaky deploys", *issue.Description)
	assert.Equal(t, "Alice Smith", issue.Metadata["owner"])
	assert.Equal(t, "bob", issue.Metadata["creator"], "display name when the name is empty")
	assert.Equal(t, "Platform", issue.Metadata["project"])
	assert.Equal(t, []string{"linear", "bug"}, issue.Tags, "labels become tags, once")

	assert.ElementsMatch(t, []string{
		"mrn://asset/team/linear/eng -> mrn://asset/project/linear/platform-abc",
		"mrn://asset/team/linear/ops -> mrn://asset/project/linear/ops-only",
		"mrn://asset/project/linear/platform-abc -> mrn://asset/issue/linear/eng.eng-1",
		"mrn://asset/team/linear/eng -> mrn://asset/issue/linear/eng.eng-2",
		"mrn://asset/team/linear/ops -> mrn://asset/issue/linear/ops.ops-1",
	}, edges(result))

	docs := map[string]string{}
	for _, d := range result.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, "# Platform\n\nThe plan.", docs["mrn://asset/project/linear/platform-abc"])
	assert.Equal(t, "Details of ENG-1", docs["mrn://asset/issue/linear/eng.eng-1"])

	for _, a := range f.auths {
		assert.Equal(t, testAPIKey, a, "an API key is sent without Bearer")
	}
}

func TestDiscoverFiltersTeamsAndAddsCycles(t *testing.T) {
	f := newFake(t)
	result := f.discover(t, map[string]any{"teams": []string{"eng"}, "include_cycles": true, "include_closed_issues": true, "include_descriptions": false})

	assets := byName(result)
	assert.ElementsMatch(t, []string{
		"Engineering", "Platform", "ENG-1", "ENG-2", "ENG-3", "ENG cycle 7",
	}, names(assets), "a project of only other teams is left out")
	cy := assets["ENG cycle 7"]
	assert.Equal(t, "Cycle", cy.Type)
	assert.Equal(t, true, cy.Metadata["active"])
	assert.Contains(t, edges(result), "mrn://asset/team/linear/eng -> mrn://asset/cycle/linear/eng.7")
	assert.Empty(t, result.Documentation)
}

func TestOAuthTokenUsesBearer(t *testing.T) {
	f := newFake(t)
	f.limited = 1
	s := &Source{endpoint: f.srv.URL}
	_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": testOAuthToken, "connection": "conn_abc", "include_issues": false})
	require.NoError(t, err, "a rate-limited query is retried")
	for _, a := range f.auths {
		assert.Equal(t, "Bearer "+testOAuthToken, a)
	}
}

func TestErrors(t *testing.T) {
	f := newFake(t)
	s := &Source{endpoint: f.srv.URL}
	_, err := s.Discover(context.Background(), pluginsdk.RawConfig{"token": "lin_api_wrong-secret"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "AUTHENTICATION_ERROR")
	assert.NotContains(t, err.Error(), "wrong-secret")

	_, err = s.Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn_abc"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)

	_, err = s.Validate(pluginsdk.RawConfig{"token": testAPIKey, "teams": []string{"not a key"}})
	assert.ErrorContains(t, err, "not a Linear team key")
}

func TestConfigSpec(t *testing.T) {
	fields := map[string]pluginsdk.ConfigField{}
	for _, f := range Meta().ConfigSpec {
		fields[f.Name] = f
	}
	assert.True(t, fields["connection"].Hidden)
	require.NotNil(t, fields["token"].ShowWhen)
	assert.Equal(t, pluginsdk.ShowWhenUnset, fields["token"].ShowWhen.Operator)
	assert.Equal(t, "What to include", fields["include_issues"].Group)
	assert.Equal(t, "Advanced", fields["max_issues_per_team"].Group)
}
