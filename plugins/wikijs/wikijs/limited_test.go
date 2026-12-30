package wikijs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func (f *fake) pageMRN(id int64) string {
	return fmt.Sprintf(`mrn://asset/page/wikijs/"%s".%d`, f.host(), id)
}

// texts tells of each text whether it is marked as open. One that isn't says why.
func texts(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, d := range r.Documentation {
		out[d.MRN] = false
	}
	for _, s := range r.Statistics {
		require.Equal(t, "marmot.text.open", s.MetricName)
		require.Contains(t, out, s.AssetMRN)
		out[s.AssetMRN] = true
	}
	assets := assetsByMRN(r)
	for m, opened := range out {
		_, reason := assets[m].Metadata["text_closed_reason"]
		assert.Equal(t, opened, !reason, m)
	}
	return out
}

func TestPagesOnlySomeMaySeeAreLeftOut(t *testing.T) {
	const home, runbooks, deploy, french = 1, 2, 3, 6
	whole := rule("START", "", false)
	staff := func(rules ...map[string]any) []fakeGroup {
		return []fakeGroup{{id: 1, users: 2, perms: []string{"manage:system"}}, {id: 2, users: 1}, readers(3, 20, append([]map[string]any{whole}, rules...)...)}
	}
	for name, tc := range map[string]struct {
		groups []fakeGroup
		gone   []int64
	}{
		"nothing": {groups: wikiGroups()},
		"a path":  {groups: staff(rule("START", "engineering/runbooks", true)), gone: []int64{runbooks, deploy}},
		"a path with one page in it open": {groups: staff(rule("START", "engineering", true), rule("EXACT", "engineering/runbooks/deploy", false)),
			gone: []int64{runbooks}},
		"one page":                 {groups: staff(rule("EXACT", "engineering/runbooks", true)), gone: []int64{runbooks}},
		"an ending":                {groups: staff(rule("END", "deploy", true)), gone: []int64{deploy}},
		"a pattern":                {groups: staff(rule("REGEX", "^eng.*books$", true)), gone: []int64{runbooks}},
		"a pattern not known here": {groups: staff(rule("REGEX", "(?!home)", false)), gone: []int64{home, runbooks, deploy, french}},
		"a match not known here":   {groups: staff(rule("SOMEDAY", "x", false)), gone: []int64{home, runbooks, deploy, french}},
		"a tag":                    {groups: staff(rule("TAG", "ops", true)), gone: []int64{runbooks}},
		"a locale":                 {groups: staff(rule("START", "", true, "fr")), gone: []int64{french}},
		"a denial and a grant alike": {groups: staff(rule("EXACT", "home", true), rule("EXACT", "home", false)),
			gone: []int64{home}},
		"a denial for something else than reading": {groups: staff(map[string]any{"match": "START", "path": "home", "deny": true, "roles": []string{"write:pages"}, "locales": []string{}})},
		"a page of one team": {groups: append(staff(rule("START", "engineering", true)), readers(5, 5, rule("START", "engineering", false))),
			gone: []int64{runbooks, deploy}},
		"a page guests see": {groups: append([]fakeGroup{{id: 2, users: 1, perms: []string{"read:pages"}, rules: []map[string]any{rule("EXACT", "home", false)}}}, staff(rule("START", "", true))[2:]...),
			gone: []int64{runbooks, deploy, french}},
		"most people see it, path by path": {groups: []fakeGroup{readers(3, 20, rule("START", "engineering", false)), readers(5, 3, whole)},
			gone: []int64{home, french}},
		"a small group that sees little": {groups: append(staff(), readers(5, 5, rule("EXACT", "home", false)))},
		"a group without the right to read pages": {groups: []fakeGroup{{id: 3, users: 20, rules: []map[string]any{whole}}, readers(5, 3, whole)},
			gone: []int64{home, runbooks, deploy, french}},
		"a login's own group sees more than the others": {groups: []fakeGroup{readers(3, 20, rule("EXACT", "home", false)), readers(5, 1, whole)},
			gone: []int64{runbooks, deploy, french}},
		"teams that each see their own part": {groups: []fakeGroup{readers(3, 30, rule("START", "engineering", false)), readers(5, 25, rule("START", "sales", false)), readers(6, 25, rule("START", "people", false)), readers(7, 1, whole)},
			gone: []int64{home, runbooks, deploy, french}},
		"no one but administrators": {groups: []fakeGroup{{id: 1, users: 2, perms: []string{"manage:system"}}, {id: 2, users: 1}, readers(4, 0, whole)}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.groups = tc.groups
			res := discover(t, f, nil)
			got := assetsByMRN(res)
			for _, id := range []int64{home, runbooks, deploy, french} {
				gone := false
				for _, g := range tc.gone {
					gone = gone || g == id
				}
				assert.Equal(t, !gone, got[f.pageMRN(id)].MRN != nil, "page %d", id)
			}
			for _, e := range res.Lineage {
				assert.Contains(t, got, e.Source)
				assert.Contains(t, got, e.Target)
			}
			for m, opened := range texts(t, res) {
				assert.Contains(t, got, m)
				assert.Equal(t, name == "a page guests see", opened, "%s: only guests stand for everybody", m)
			}
		})
	}
}

func TestTeamsBesideAGroupOfEveryoneLimitNoPage(t *testing.T) {
	const home, deploy = 1, 3
	f := newFake(t)
	// Everyone is in the first group, and most are in a team's as well.
	f.groups = wikiGroups(readers(5, 12, rule("START", "engineering", false)), readers(6, 10, rule("START", "sales", false)))
	res := discover(t, f, nil)
	got, opened := assetsByMRN(res), texts(t, res)
	require.NotNil(t, got[f.pageMRN(home)].MRN, "a page everyone may see stays")
	assert.False(t, opened[f.pageMRN(home)])
	assert.Contains(t, got[f.pageMRN(home)].Metadata["text_closed_reason"], "include_limited")
	assert.False(t, opened[f.pageMRN(deploy)], "most is not everybody")
}

func TestIncludeLimitedTakesInEveryPageAndAsksForNoGroup(t *testing.T) {
	f := newFake(t)
	f.groups = []fakeGroup{readers(3, 20)}
	assert.Contains(t, assetsByMRN(discover(t, f, map[string]any{"include_limited": true})), f.pageMRN(2))
	for _, q := range f.queries {
		assert.NotContains(t, q, "groups")
	}
}

func TestWhereWikiJSDoesNotTellARunGoesOnWithTextsClosed(t *testing.T) {
	f := newFake(t)
	f.groups = []fakeGroup{readers(3, 20, rule("START", "", false), rule("START", "engineering/runbooks", true))}
	f.groupsError = map[string]any{"message": "Forbidden"}
	res := discover(t, f, nil)
	assert.Contains(t, assetsByMRN(res), f.pageMRN(2))
	assert.Contains(t, assetsByMRN(res)[f.pageMRN(2)].Metadata["text_closed_reason"], "include_limited")
	require.NotEmpty(t, texts(t, res))
	for m, opened := range texts(t, res) {
		assert.False(t, opened, m)
	}
	// A key that sees only what everyone may says so.
	for m, opened := range texts(t, discover(t, f, map[string]any{"include_limited": true})) {
		assert.True(t, opened, m)
	}
	s := &Source{noSleep: true}
	_, err := s.ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"locale": "en", "path": "engineering/runbooks"}))
	require.NoError(t, err, "a key that can't tell goes on reading as it did")

	f.groupsError = map[string]any{"message": "connection terminated"}
	_, err = s.Discover(t.Context(), f.config(nil))
	require.Error(t, err, "an outage is not a limit")
}

func TestToolsAnswerForALimitedPageAsForNone(t *testing.T) {
	f := newFake(t)
	s := &Source{noSleep: true}
	f.groups = []fakeGroup{readers(3, 20, rule("START", "", false), rule("START", "engineering/runbooks", true))}
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolReadPage, map[string]any{"locale": "en", "path": "engineering/runbooks"}),
		toolReq(toolUpdatePage, map[string]any{"locale": "en", "path": "engineering/runbooks", "content": "x"}),
	} {
		ask := func(path string) error {
			req.Params["path"] = path
			_, err := s.ExecuteTool(t.Context(), f.toolConfig(), req)
			return err
		}
		hidden, absent := ask("engineering/runbooks"), ask("engineering/runbooks/nope")
		assert.Equal(t, codes.NotFound, codeOf(hidden))
		assert.Equal(t, strings.ReplaceAll(absent.Error(), "engineering/runbooks/nope", "X"), strings.ReplaceAll(hidden.Error(), "engineering/runbooks", "X"))
	}
	res, err := s.ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "run"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"pages":[]}`, string(res.Output))

	cfg := f.toolConfig()
	cfg["include_limited"] = true
	_, err = s.ExecuteTool(t.Context(), cfg, toolReq(toolReadPage, map[string]any{"locale": "en", "path": "engineering/runbooks"}))
	assert.NoError(t, err)
}

func TestPageUpdatedLeavesOutLimitedPages(t *testing.T) {
	f := newFake(t)
	f.groups = []fakeGroup{readers(3, 20, rule("START", "", false), rule("EXACT", "engineering/runbooks", true))}
	f.touch(f.pages[2])
	f.touch(f.pages[3])
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []string
	err := (&Source{watchInterval: time.Millisecond}).Watch(ctx, f.config(nil), triggerPageUpdated, map[string]any{"paths": []string{"engineering"}}, func(ev pluginsdk.TriggerEvent) error {
		got = append(got, ev.Target.Name)
		cancel()
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"3"}, got)
}
