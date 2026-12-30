package guru

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func TestACardGuruRefusesIsAnsweredForAsForNone(t *testing.T) {
	f := newFake(t)
	read := func(id string) error {
		_, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolReadCard, map[string]any{"card_id": id}))
		return err
	}
	const absent = "c7777777-0000-0000-0000-000000000000"
	none := read(absent)
	f.fail["/api/v1/cards/"+c1+"/extended"] = []int{403}
	err := read(c1)
	assert.Equal(t, codes.NotFound, codeOf(err))
	assert.ErrorContains(t, err, "Marmot also leaves out what only some people may see")
	assert.Equal(t, strings.ReplaceAll(none.Error(), absent, c1), err.Error())
	assert.ErrorContains(t, err, "a token that may read the collection")
}

func TestToolsAnswerForAPrivateCardAsForNone(t *testing.T) {
	const absent = "c7777777-0000-0000-0000-000000000000"
	for name, share := range map[string]any{"private": "PRIVATE", "not sent": nil, "not known here": "GROUP"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			for _, id := range []string{c1, c4, c9} {
				f.cards[id]["shareStatus"] = share
			}
			run := func(tool, id string) error {
				req := toolReq(tool, map[string]any{"card_id": id})
				if tool == toolReadCard {
					_, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), req)
					return err
				}
				if tool == toolProposeCardUpdate {
					req.Params["content"] = "<p>x</p>"
				}
				_, err := f.source().PlanTool(t.Context(), f.toolConfig(), req)
				return err
			}
			for _, tool := range []string{toolReadCard, toolVerifyCard, toolUnverifyCard, toolProposeCardUpdate} {
				none := run(tool, absent)
				// c4 is archived too and c9 is in a collection the tools may not read; neither says so.
				for _, id := range []string{c1, c4, c9} {
					err := run(tool, id)
					require.Error(t, err)
					assert.Equal(t, codes.NotFound, codeOf(err))
					assert.Equal(t, strings.ReplaceAll(none.Error(), absent, id), err.Error())
				}
			}
			res, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchCards, map[string]any{"query": "deploy"}))
			require.NoError(t, err)
			assert.NotContains(t, string(res.Output), "Restore a database")
			assert.Contains(t, string(res.Output), "Deploy")
			assert.Equal(t, "1 matching cards", res.Summary)
		})
	}
}

func TestWatchLeavesOutPrivateCards(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	polls := 0
	f.before = func(path string) {
		if !strings.HasSuffix(path, "/cards/verificationmgr") {
			return
		}
		if polls++; polls > 1 {
			private := unverified(c1, col1, "EXPIRED", "")
			private["shareStatus"] = "PRIVATE"
			f.unverified = []any{private, unverified(c2, col1, "EXPIRED", "")}
		}
	}
	var got []string
	s := f.source()
	s.watchInterval = time.Millisecond
	require.NoError(t, s.Watch(ctx, f.config(nil), triggerNeedsVerification, map[string]any{"collections": []string{col1}}, func(e pluginsdk.TriggerEvent) error {
		got = append(got, e.Target.Name)
		if e.Target.Name == c2 {
			cancel()
		}
		return nil
	}))
	assert.Equal(t, []string{c2}, got)
}

func TestSearchLimitsAgreeWithHiddenHitsFirst(t *testing.T) {
	f := newFake(t)
	f.cards[c1]["shareStatus"] = "PRIVATE"
	for range 5 {
		f.found = append(f.found, f.cards[c1])
	}
	f.found = append(f.found, f.cards[c2])
	search := func(limit int64) *pluginsdk.ToolResult {
		res, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchCards, map[string]any{"query": "deploy", "limit": limit}))
		require.NoError(t, err)
		return res
	}
	assert.Equal(t, search(10), search(1))
	assert.Contains(t, string(search(1).Output), c2)
}

func TestSearchReadsOnPastPrivateCards(t *testing.T) {
	const early = "The search stopped early"
	search := func(f *fake) *pluginsdk.ToolResult {
		res, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchCards, map[string]any{"query": "deploy", "limit": int64(1)}))
		require.NoError(t, err)
		return res
	}
	behind := func(private int) *fake {
		f := newFake(t)
		f.cards[c1]["shareStatus"] = "PRIVATE"
		for range private {
			f.found = append(f.found, f.cards[c1])
		}
		f.found = append(f.found, f.cards[c2])
		return f
	}
	res := search(behind(120))
	assert.Contains(t, string(res.Output), c2)
	assert.Empty(t, res.Warnings)

	res = search(behind(50 * maxSearchPages))
	assert.NotContains(t, string(res.Output), c2)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], early)

	f := behind(60)
	f.nextLink = `<https://evil.example/api/v1/search/query?token=50>; rel="next-page"`
	res = search(f)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], early)
}

func TestSearchLooksUpCardsSentWithoutTheirShareStatus(t *testing.T) {
	f := newFake(t)
	bare := func(id string) map[string]any {
		c := maps.Clone(f.cards[id])
		delete(c, "shareStatus")
		return c
	}
	f.cards[c1]["shareStatus"] = "PRIVATE"
	f.found = []map[string]any{bare(c1), bare(c2)}
	search := func() *pluginsdk.ToolResult {
		res, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchCards, map[string]any{"query": "deploy"}))
		require.NoError(t, err)
		return res
	}
	res := search()
	assert.Contains(t, string(res.Output), c2)
	assert.NotContains(t, string(res.Output), c1)
	assert.Empty(t, res.Warnings)

	delete(f.cards[c1], "shareStatus")
	res = search()
	assert.Contains(t, string(res.Output), c2, "the others are still looked up")
	assert.NotContains(t, string(res.Output), c1)
	delete(f.cards[c2], "shareStatus")
	untold := search()
	assert.Contains(t, string(untold.Output), `"matches":[]`)
	for range maxLookups {
		f.found = append(f.found, bare(c1))
	}
	f.found = f.found[:maxLookups+1]
	res = search()
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "stopped early")
	f.found = []map[string]any{}
	assert.Equal(t, search(), untold, "a match that cannot be checked is answered as no match")
}
