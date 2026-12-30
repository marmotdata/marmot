package mediawiki

import (
	"net/url"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

var signedIn = map[string]any{"username": "Bot@marmot", "bot_password": fakeBotPassword}

func and(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range []map[string]any{a, b} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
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

func TestPagesOnlySomeMayReadAreLeftOut(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	f.limited = map[string]bool{"Orders": true}
	r := discover(t, f, signedIn)
	got := assetsByMRN(r)
	assert.NotContains(t, got, pageMRNFor("4"))
	assert.NotContains(t, got, catMRNFor("pipelines"), "only the limited page is in it")
	assert.Contains(t, got, pageMRNFor("1"))
	assert.Contains(t, got, pageMRNFor("2"))
	assert.Contains(t, got, catMRNFor("operations"))
	for _, e := range edges(r) {
		assert.NotContains(t, e, pageMRNFor("4"))
	}
	for m, opened := range texts(t, r) {
		assert.NotEqual(t, pageMRNFor("4"), m)
		assert.True(t, opened, m)
	}

	r = discover(t, f, and(signedIn, map[string]any{"include_limited": true}))
	assert.Contains(t, assetsByMRN(r), pageMRNFor("4"))
}

func TestWhereNothingIsLimitedNothingIsLeftOut(t *testing.T) {
	want := func() []string {
		f := newFake(t)
		seedWiki(f)
		return edges(discover(t, f, nil))
	}()
	for name, set := range map[string]func(*fake){
		"a public wiki":  func(*fake) {},
		"a private wiki": func(f *fake) { f.readers = []string{"user"} },
		"a private wiki with extensions that limit no reader": func(f *fake) {
			f.readers = []string{"user"}
			f.hooks = map[string][]string{
				"getUserPermissionsErrors":          {`MediaWiki\Extension\Gadgets\Hooks::onGetUserPermissionsErrors`, `\MediaWiki\Extension\OATHAuth\Hook\HookHandler::onGetUserPermissionsErrors`},
				"GetUserPermissionsErrorsExpensive": {`MediaWiki\Extension\TitleBlacklist\Hooks::onGetUserPermissionsErrorsExpensive`},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			seedWiki(f)
			set(f)
			assert.Equal(t, want, edges(discover(t, f, signedIn)))
		})
	}
}

func TestAPrivateWikiThatDoesNotTellKeepsItsTextsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*fake)
		says string
	}{
		"an extension on who may read": {func(f *fake) {
			f.hooks = map[string][]string{"getUserPermissionsErrors": {`MediaWiki\Extension\Lockdown\Hooks::onGetUserPermissionsErrors`}}
		}, "Lockdown"},
		"an extension named like a known one": {func(f *fake) {
			f.hooks = map[string][]string{"userCan": {`MediaWiki\Extension\GadgetsLock\Hooks::onUserCan`}}
		}, "GadgetsLock"},
		"a setting of the wiki's own": {func(f *fake) { f.hooks = map[string][]string{"userCan": {"Closure"}} }, "Closure"},
		"an old version":              {func(f *fake) { f.generator = "MediaWiki 1.39.11" }, "1.40"},
		"one group alone":             {func(f *fake) { f.readers = []string{"bot"} }, "groups"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			seedWiki(f)
			f.readers = []string{"user"}
			tc.set(f)
			r := discover(t, f, signedIn)
			reason := assetsByMRN(r)[pageMRNFor("4")].Metadata["text_closed_reason"]
			assert.Contains(t, reason, tc.says)
			assert.Contains(t, reason, "include_limited")
			for m, opened := range texts(t, r) {
				assert.False(t, opened, m)
			}
			for m, a := range assetsByMRN(r) {
				assert.Nil(t, a.Description, "%s: the description is the start of a page's text", m)
			}
			_, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": "Orders"}))
			require.NoError(t, err, "an account that can't tell goes on reading as it did")
			for m, opened := range texts(t, discover(t, f, and(signedIn, map[string]any{"include_limited": true}))) {
				assert.True(t, opened, m)
			}
		})
	}
}

func TestWithoutAnAccountNothingIsAskedAboutWhoMayRead(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	discover(t, f, nil)
	discover(t, f, and(signedIn, map[string]any{"include_limited": true}))
	for _, c := range f.calls {
		assert.Empty(t, c.Get("intestactions"))
		assert.NotContains(t, c.Get("siprop"), "usergroups")
	}
}

func TestAnOutageIsNoLimit(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	s := f.source()
	config, err := parseConfig(f.config(signedIn))
	require.NoError(t, err)
	l, err := s.limits(t.Context(), config, s.client(config, "test"))
	require.NoError(t, err)
	f.failWith["query"] = "internal_api_error_DBQueryError"
	_, err = l.limited(t.Context(), []string{"Orders"})
	require.ErrorContains(t, err, "internal_api_error_DBQueryError")
}

func TestACategoryWhoseOwnPageIsLimitedKeepsItsNameAlone(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	f.limited = map[string]bool{"Kategorie:Pipelines": true}
	got := assetsByMRN(discover(t, f, signedIn))
	require.Contains(t, got, catMRNFor("pipelines"))
	assert.Nil(t, got[catMRNFor("pipelines")].Description)
	assert.NotContains(t, got, catMRNFor("data-platform"), "only the limited text names it")
}

func TestToolsAnswerForALimitedPageAsForNone(t *testing.T) {
	f := toolFake(t)
	f.limited = map[string]bool{"Orders": true}
	ask := func(tool, title string) error {
		_, err := f.source().PlanTool(t.Context(), f.toolConfig(), toolReq(tool, map[string]any{"title": title, "text": "x", "category": "New", "revision_id": "1"}))
		if tool == toolReadPage {
			_, err = f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(tool, map[string]any{"title": title}))
		}
		return err
	}
	for _, tool := range []string{toolReadPage, toolEditPage, toolRestoreRevision, toolAddCategory, toolRemoveCategory} {
		hidden, absent := ask(tool, "Orders"), ask(tool, "No such page")
		assert.Equal(t, codes.NotFound, code(hidden), tool)
		assert.Equal(t, strings.ReplaceAll(absent.Error(), "No such page", "Orders"), hidden.Error(), tool)
	}
	r, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchPages, map[string]any{"query": "pipeline"}))
	require.NoError(t, err)
	assert.Empty(t, output(t, r)["matches"])
	_, err = f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": "Help:Style"}))
	assert.NoError(t, err)
}

func TestPageChangedLeavesOutLimitedPages(t *testing.T) {
	f := newFake(t)
	seedWiki(f)
	f.limited = map[string]bool{"Orders": true}
	s := f.source()
	config, err := parseConfig(f.config(signedIn))
	require.NoError(t, err)
	c := s.client(config, "test")
	l, err := s.limits(t.Context(), config, c)
	require.NoError(t, err)
	var got []string
	w := &watch{client: c, site: &site{}, limits: l, namespaces: []int{0}, started: true, emit: func(e pluginsdk.TriggerEvent) error {
		got = append(got, e.Target.Name)
		return nil
	}}
	f.changes = []fakeChange{
		{rcid: 1, page: 4, rev: 120, title: "Orders", user: "Grace", typ: "edit", ts: "2026-12-01T10:00:00Z"},
		{rcid: 2, page: 2, rev: 121, title: "Runbooks", user: "Grace", typ: "edit", ts: "2026-12-01T10:01:00Z"},
	}
	require.NoError(t, w.poll(t.Context()))
	assert.Equal(t, []string{"2"}, got)
}

func TestAPageTheWikiDoesNotAnswerForIsLimited(t *testing.T) {
	f := newFake(t)
	l := &limits{anonymous: newClient(f.endpoint(), "test", credentials{})}
	f.limited = nil
	got, err := l.limited(t.Context(), []string{"Orders", "a|b"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"a|b": true}, got)
	assert.Len(t, f.callsWith("intestactions", "read"), 1)
	assert.Equal(t, url.Values{"titles": {"Orders|a|b"}}["titles"], f.calls[0]["titles"])
}
