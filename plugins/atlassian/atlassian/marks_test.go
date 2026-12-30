package atlassian

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openTexts returns the assets whose texts the run says everybody around them may read, and checks that every other text it sends says why it isn't one.
func openTexts(t *testing.T, result *pluginsdk.DiscoveryResult) []string {
	t.Helper()
	marks, texts := []string{}, []string{}
	for _, s := range result.Statistics {
		if s.MetricName == "marmot.text.open" {
			assert.InDelta(t, 1, s.Value, 0)
			marks = append(marks, s.AssetMRN)
		}
	}
	closed := map[string]bool{}
	for _, a := range result.Assets {
		closed[*a.MRN] = a.Metadata["text_closed_reason"] != nil
	}
	for _, d := range result.Documentation {
		if !closed[d.MRN] {
			texts = append(texts, d.MRN)
		}
	}
	require.ElementsMatch(t, texts, marks, "a text is marked, or its asset says why not")
	return marks
}

const (
	rightsPath = "/wiki/api/v2/spaces/s1/permissions"
	groupPath  = "/wiki/rest/api/group/by-id"
	schemePath = "/rest/api/3/project/ENG/permissionscheme"
)

// rights is what Confluence answers for a space that the principals may do something with.
func rights(operation, target string, principals ...[2]string) map[string]any {
	results := []any{}
	for _, p := range principals {
		results = append(results, map[string]any{"id": "1", "principal": map[string]any{"type": p[0], "id": p[1]}, "operation": map[string]any{"key": operation, "targetType": target}})
	}
	return map[string]any{"results": results, "_links": map[string]any{}}
}

// scheme is what Jira answers for a project with one permission given to a holder.
func scheme(permission string, holder map[string]any) map[string]any {
	return map[string]any{"id": 10000, "name": "Default", "permissions": []any{map[string]any{"id": 1, "permission": permission, "holder": holder}}}
}

// openIDs is openTexts by the last part of the MRNs, as each fake has an address of its own.
func openIDs(t *testing.T, result *pluginsdk.DiscoveryResult) []string {
	t.Helper()
	assert.Len(t, result.Documentation, 5, "the texts are sent either way")
	marks := openTexts(t, result)
	for i, m := range marks {
		marks[i] = m[strings.LastIndex(m, ".")+1:]
	}
	return marks
}

var (
	pagesOfSpace    = []string{"p-home", "p-run", "p-folder"}
	issuesOfProject = []string{"eng-2", "eng-3"}
	anyone          = [2]string{"role", "ANONYMOUS"}
)

// Whoever names a space or project only narrows what is read, and may be one of three people who see it.
func TestNamingASpaceOrProjectOpensNoText(t *testing.T) {
	f := newFake(t)
	assert.Empty(t, openIDs(t, f.discoverUnread(t, map[string]any{"spaces": []string{"ENG"}, "projects": []string{"ENG"}})))
}

func TestATextIsMarkedInASpaceThatEverybodyMayView(t *testing.T) {
	users := map[string]any{"type": "group", "name": "confluence-users-127", "id": "g-1", "usageType": "USERBASE_GROUP"}
	named := func(name string) map[string]any { return map[string]any{"type": "group", "name": name, "id": "g-1"} }
	for name, c := range map[string]struct {
		rights, group any
		open          bool
	}{
		"anyone":                {rights("read", "space", [2]string{"user", "a-1"}, anyone), nil, true},
		"every user":            {rights("read", "space", [2]string{"group", "g-0"}, [2]string{"group", "g-1"}), users, true},
		"every user, old site":  {rights("read", "space", [2]string{"group", "g-1"}), named("confluence-users"), true},
		"another group":         {rights("read", "space", [2]string{"group", "g-1"}), named("confluence-users-finance"), false},
		"a team named so":       {rights("read", "space", [2]string{"group", "g-1"}), map[string]any{"name": "confluence-users-127", "usageType": "TEAM_COLLABORATION"}, false},
		"a group not told of":   {rights("read", "space", [2]string{"group", "g-1"}), http.StatusForbidden, false},
		"one person":            {rights("read", "space", [2]string{"user", "a-1"}), users, false},
		"a role not known here": {rights("read", "space", [2]string{"role", "SOMETHING"}), users, false},
		"only to comment":       {rights("create", "comment", anyone), nil, false},
		"nobody":                {rights("read", "space"), nil, false},
		"a refusal":             {http.StatusForbidden, nil, false},
		"an outage":             {http.StatusInternalServerError, nil, false},
	} {
		f := newFake(t)
		f.answers = map[string]any{rightsPath: c.rights}
		if c.group != nil {
			f.answers[groupPath+"?g-1"] = c.group
		}
		marks := openIDs(t, f.discoverUnread(t, nil))
		if c.open {
			assert.ElementsMatch(t, pagesOfSpace, marks, name)
		} else {
			assert.Empty(t, marks, name)
		}
	}
}

func TestATextIsMarkedInAProjectThatEverybodyMayBrowse(t *testing.T) {
	for name, c := range map[string]struct {
		scheme any
		open   bool
	}{
		"anyone":                  {scheme("BROWSE_PROJECTS", map[string]any{"type": "anyone"}), true},
		"everybody signed in":     {scheme("BROWSE_PROJECTS", map[string]any{"type": "applicationRole"}), true},
		"the users of one app":    {scheme("BROWSE_PROJECTS", map[string]any{"type": "applicationRole", "parameter": "jira-software", "value": "jira-software"}), false},
		"a group":                 {scheme("BROWSE_PROJECTS", map[string]any{"type": "group", "parameter": "everyone", "value": "g-1"}), false},
		"only to create an issue": {scheme("CREATE_ISSUES", map[string]any{"type": "anyone"}), false},
		"a refusal":               {http.StatusForbidden, false},
		"an outage":               {http.StatusInternalServerError, false},
	} {
		f := newFake(t)
		f.answers = map[string]any{schemePath: c.scheme}
		marks := openIDs(t, f.discoverUnread(t, nil))
		if c.open {
			assert.ElementsMatch(t, issuesOfProject, marks, name)
		} else {
			assert.Empty(t, marks, name)
		}
	}
}

func TestAPageThatOnlySomeMayViewStaysOutOfAnOpenSpace(t *testing.T) {
	for _, limit := range []string{"VIEW_RESTRICTED", "SOMETHING_NEW"} {
		for _, config := range []map[string]any{nil, {"include_limited": true}} {
			f := newFake(t)
			f.answers = map[string]any{rightsPath: rights("read", "space", anyone)}
			f.states = map[string]string{"pages/p-run": limit}
			result := f.discoverUnread(t, config)
			for _, m := range openTexts(t, result) {
				assert.NotContains(t, m, "p-run", limit)
			}
			described, _ := sent(result)
			assert.NotContains(t, described, "p-run", limit)
		}
	}
}

func TestIncludeLimitedOpensEveryTextWithoutAsking(t *testing.T) {
	f := newFake(t)
	marks := openIDs(t, f.discoverUnread(t, map[string]any{"include_limited": true}))
	assert.ElementsMatch(t, append(slices.Clone(pagesOfSpace), issuesOfProject...), marks)
	for _, r := range f.requests {
		assert.NotContains(t, r, "permission")
	}
}

// A private project is catalogued when the pipeline names it, whatever its scheme says.
func TestAPrivateProjectIsNotOpen(t *testing.T) {
	b := &builder{config: &Config{}}
	open, err := b.projectOpen(t.Context(), &jiraProject{Key: "ENG", IsPrivate: true})
	require.NoError(t, err)
	assert.False(t, open)
}
