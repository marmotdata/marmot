package guru

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

const engineering = "mrn://asset/collection/guru/" + col1

func mrns(t *testing.T, f *fake, extra map[string]any) (map[string]bool, error) {
	t.Helper()
	r, err := f.source().Discover(t.Context(), f.config(extra))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range r.Assets {
		out[*a.MRN] = true
	}
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "E2E-GROUP")
	return out, nil
}

// texts tells of each text whether it is marked as open. One that isn't says why.
func texts(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, d := range r.Documentation {
		out[d.MRN] = false
	}
	for _, s := range r.Statistics {
		if s.MetricName == "marmot.text.open" {
			require.Contains(t, out, s.AssetMRN)
			out[s.AssetMRN] = true
		}
	}
	for _, a := range r.Assets {
		if opened, ok := out[*a.MRN]; ok {
			reason, closed := a.Metadata["text_closed_reason"]
			assert.Equal(t, opened, !closed, *a.MRN)
			if closed {
				assert.Contains(t, reason, "include_limited")
			}
		}
	}
	return out
}

func TestCollectionsOnlySomeMaySeeAreLeftOut(t *testing.T) {
	for name, tc := range map[string]struct {
		access []any
		gone   bool
	}{
		"nobody":                      {[]any{}, true},
		"half of the workspace":       {[]any{accessJSON("g-half", 10)}, true},
		"a group that is not listed":  {[]any{accessJSON("g-new", 500)}, true},
		"more than half":              {[]any{accessJSON("g-half", 10), accessJSON("g-staff", 11)}, false},
		"everyone":                    {[]any{accessJSON("g-all", 20)}, false},
		"everyone, by the group only": {[]any{map[string]any{"group": groupJSON("g-all", 20)}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.access = map[string][]any{col1: tc.access}
			got, err := mrns(t, f, nil)
			require.NoError(t, err)
			assert.True(t, got["mrn://asset/collection/guru/"+col2])
			assert.Equal(t, !tc.gone, got[engineering])
			for mrn := range got {
				if tc.gone {
					assert.False(t, strings.HasPrefix(mrn, "mrn://asset/folder/") || strings.HasSuffix(mrn, c1) || strings.HasSuffix(mrn, c5), mrn)
				}
			}
			if tc.gone {
				assert.NotContains(t, f.paths(), "GET /api/v1/folders?collection="+col1, "nothing in it is read")
			}
			f.requests = nil
			got, err = mrns(t, f, map[string]any{"include_limited": true})
			require.NoError(t, err)
			assert.True(t, got[engineering])
			assert.NotContains(t, f.paths(), "GET /api/v1/groups")
		})
	}
}

func TestOnlyACollectionSharedWithAllMembersHasOpenTexts(t *testing.T) {
	for name, tc := range map[string]struct {
		access []any
		open   bool
	}{
		"All Members":                     {[]any{accessJSON("g-half", 10), accessJSON("g-all", 20)}, true},
		"most of the workspace":           {[]any{accessJSON("g-staff", 11)}, false},
		"a group that took over its name": {[]any{map[string]any{"groupId": "g-staff", "groupName": "All Members"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.access = map[string][]any{col1: tc.access}
			for limited, want := range map[bool]bool{false: tc.open, true: true} {
				r, err := f.source().Discover(t.Context(), f.config(map[string]any{"include_limited": limited}))
				require.NoError(t, err)
				assert.Equal(t, want, texts(t, r)["mrn://asset/card/guru/"+c1])
			}
		})
	}
}

func TestTheTextsOfACollectionGuruDoesNotTellAboutStayClosed(t *testing.T) {
	path := func(id string) string { return "/api/v1/collections/" + id + "/groups" }
	run := func(set map[string][]int, extra map[string]any) (*pluginsdk.DiscoveryResult, error) {
		f := newFake(t)
		for p, codes := range set {
			f.fail[p] = codes
		}
		return f.source().Discover(t.Context(), f.config(extra))
	}
	for name, set := range map[string]map[string][]int{
		"one collection":   {path(col1): {403}},
		"every collection": {path(col1): {403}, path(col2): {403}},
		"the groups":       {"/api/v1/groups": {403}},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := run(set, nil)
			require.NoError(t, err)
			coll := map[string]any{}
			for _, a := range r.Assets {
				coll[*a.MRN] = a.Metadata["collection_id"]
			}
			assert.Contains(t, coll, engineering)
			text := texts(t, r)
			require.Contains(t, text, "mrn://asset/card/guru/"+c1)
			for m, opened := range text {
				assert.Equal(t, name == "one collection" && coll[m] != col1, opened, m)
			}
			r, err = run(set, map[string]any{"include_limited": true})
			require.NoError(t, err)
			for m, opened := range texts(t, r) {
				assert.True(t, opened, m)
			}
		})
	}
	_, err := run(map[string][]int{path(col1): {400}}, nil)
	require.Error(t, err, "a fault is no limit")
}

func TestToolsAnswerForALimitedCollectionAsForNone(t *testing.T) {
	const absent = "c7777777-0000-0000-0000-000000000000"
	f := newFake(t)
	f.access = map[string][]any{col1: {accessJSON("g-half", 10)}}
	read := func(id string) error {
		_, err := f.source().ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolReadCard, map[string]any{"card_id": id}))
		return err
	}
	search := func(config pluginsdk.RawConfig) string {
		res, err := f.source().ExecuteTool(t.Context(), config, toolReq(toolSearchCards, map[string]any{"query": "deploy"}))
		require.NoError(t, err)
		assert.Empty(t, res.Warnings)
		return string(res.Output)
	}
	none := read(absent)
	// c4 is archived too, which is not said.
	for _, id := range []string{c1, c4} {
		err := read(id)
		require.Error(t, err)
		assert.Equal(t, codes.NotFound, codeOf(err))
		assert.Equal(t, strings.ReplaceAll(none.Error(), absent, id), err.Error())
	}
	assert.JSONEq(t, `{"matches":[]}`, search(f.toolConfig()))

	config := f.toolConfig()
	config["include_limited"] = true
	assert.Contains(t, search(config), c1)

	f.fail["/api/v1/collections/"+col1+"/groups"] = []int{403}
	assert.NoError(t, read(c1), "a token that is not told goes on reading as it did")
	f.access = nil
	assert.NoError(t, read(c1))
}

func TestWatchLeavesOutACollectionLimitedLater(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	polls := 0
	f.before = func(path string) {
		if !strings.HasSuffix(path, "/cards/verificationmgr") {
			return
		}
		switch polls++; polls {
		case 2:
			f.access = map[string][]any{col1: {accessJSON("g-half", 10)}}
			f.unverified = []any{unverified(c1, col1, "EXPIRED", ""), unverified(c9, col2, "EXPIRED", "")}
		case 4:
			cancel()
		}
	}
	var got []string
	s := f.source()
	s.watchInterval = time.Millisecond
	require.NoError(t, s.Watch(ctx, f.config(nil), triggerNeedsVerification, map[string]any{"collections": []string{col1, col2}}, func(e pluginsdk.TriggerEvent) error {
		got = append(got, e.Target.Name)
		return nil
	}))
	assert.Equal(t, []string{c9}, got)

	// A token that is not told goes on watching as it did.
	f = newFake(t)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	f.before = func(path string) {
		if strings.HasSuffix(path, "/cards/verificationmgr") {
			f.fail["/api/v1/groups"] = []int{403}
			if polls++; polls == 6 {
				f.unverified = []any{unverified(c1, col1, "EXPIRED", "")}
			}
		}
	}
	got = nil
	s = f.source()
	s.watchInterval = time.Millisecond
	require.NoError(t, s.Watch(ctx, f.config(nil), triggerNeedsVerification, map[string]any{"collections": []string{col1}}, func(e pluginsdk.TriggerEvent) error {
		got = append(got, e.Target.Name)
		stop()
		return nil
	}))
	assert.Equal(t, []string{c1}, got)
}
