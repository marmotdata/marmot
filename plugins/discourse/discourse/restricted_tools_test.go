package discourse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// sameRefusal checks that what discovery leaves out is refused in the words for something that is not there.
func sameRefusal(t *testing.T, hidden, absent error, hiddenID, absentID string) {
	t.Helper()
	require.Error(t, hidden)
	require.Error(t, absent)
	assert.ErrorContains(t, hidden, "the connection may lack a permission")
	assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
	assert.Equal(t, codes.NotFound, code(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(hidden.Error(), hiddenID, "X"))
}

func TestToolsAnswerForHiddenTopicsAsForNone(t *testing.T) {
	for name, hide := range map[string]func(*fake) (int64, string){
		"restricted category":  func(*fake) (int64, string) { return 15, "15" },
		"not sent":             func(f *fake) (int64, string) { delete(f.categories[2], "read_restricted"); return 15, "15" },
		"below a restricted":   func(f *fake) (int64, string) { f.categories[1]["parent_category_id"] = 3; return 11, "11" },
		"unlisted":             func(*fake) (int64, string) { return 16, "16" },
		"private message":      func(*fake) (int64, string) { return 17, "17" },
		"a category not known": func(f *fake) (int64, string) { f.topic(10).category = 77; return 10, "10" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			id, text := hide(f)
			for tool, params := range map[string]map[string]any{toolReplyToTopic: {"text": "x"}, toolSetTopicTags: {"tags": "x"}} {
				plan := func(id int64) error {
					params["topic_id"] = id
					_, err := (&Source{noSleep: true}).PlanTool(t.Context(), f.toolConfig(), toolReq(tool, params))
					return err
				}
				sameRefusal(t, plan(id), plan(99999), text, "99999")
			}
		})
	}
}

func TestToolsAnswerForARestrictedCategoryAsForNone(t *testing.T) {
	f := newFake(t)
	for tool, params := range map[string]map[string]any{toolSearchTopics: {"query": "wiki"}, toolCreateTopic: {"title": "t", "text": "x"}} {
		run := func(category string) error {
			params["category"] = category
			s := &Source{noSleep: true}
			if tool == toolSearchTopics {
				_, err := s.ExecuteTool(t.Context(), f.toolConfig(), toolReq(tool, params))
				return err
			}
			_, err := s.PlanTool(t.Context(), f.toolConfig(), toolReq(tool, params))
			return err
		}
		sameRefusal(t, run("staff"), run("nope"), "staff", "nope")
	}

	named := f.config(map[string]any{"tools": map[string]any{"categories": []any{"staff"}}})
	res, err := (&Source{noSleep: true}).ExecuteTool(t.Context(), named, toolReq(toolSearchTopics, map[string]any{"query": "wiki"}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), "Staff wiki", "the tools' own settings name the category")
}

func TestToolsLeaveOutHiddenTags(t *testing.T) {
	f := newFake(t)
	f.topic(12).tags = []string{"orders", "layoffs"}
	s := &Source{noSleep: true}
	res, err := s.ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": "welcome"}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), "Welcome")
	assert.Contains(t, string(res.Output), "orders")
	assert.NotContains(t, string(res.Output), "layoffs")
	assert.Empty(t, res.Warnings)

	_, err = s.PlanTool(t.Context(), f.toolConfig(), toolReq(toolSetTopicTags, map[string]any{"topic_id": int64(12), "tags": "x"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "layoffs")

	f.noTagGroup = true
	res, err = s.ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": "welcome"}))
	require.NoError(t, err, "a key that is not staff's still searches")
	var out struct {
		Topics []searchHit `json:"topics"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Topics, 1)
	assert.Empty(t, out.Topics[0].Tags)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "staff account's API key")
}

func TestTriggerLeavesOutHiddenTags(t *testing.T) {
	f := newFake(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f.topics = append(f.topics, &fakeTopic{id: 50, title: "New", category: 1, archetype: "regular", visible: true, tags: []string{"orders", "layoffs"}, createdAt: time.Now().UTC().Format(time.RFC3339), author: "ada"})
	var got []pluginsdk.TriggerEvent
	s := &Source{noSleep: true, watchInterval: 10 * time.Millisecond}
	require.NoError(t, s.Watch(ctx, f.config(nil), triggerTopicCreated, map[string]any{"categories": []string{"engineering"}}, func(e pluginsdk.TriggerEvent) error {
		got = append(got, e)
		cancel()
		return nil
	}))
	require.Len(t, got, 1)
	assert.Equal(t, "orders", got[0].Facts["tags"])
}

// asked is the last query that reached Discourse's search.
func (f *fake) asked() string {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if q, ok := strings.CutPrefix(f.calls[i], "GET /search.json?"); ok {
			v, _ := url.ParseQuery(q)
			return v.Get("q")
		}
	}
	return ""
}

func TestNoOperatorReachesDiscourse(t *testing.T) {
	for query, want := range map[string]string{
		"welcome tags:layoffs":         "welcome",
		`welcome "tags:layoffs"`:       `welcome "tags layoffs"`,
		"welcome -tags:layoffs":        "welcome -tags layoffs",
		"welcome ta\u200bgs:layoffs":   "welcome ta\u200bgs layoffs",
		`welcome "#staff"`:             `welcome " staff"`,
		"welcome (@ada":                "welcome ( ada",
		"welcome \u200btags:a#b:c@d:e": "welcome \u200btags a b c d e",
	} {
		f := newFake(t)
		_, err := (&Source{noSleep: true}).ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": query}))
		require.NoError(t, err)
		assert.Equal(t, want, f.asked())
	}
	f := newFake(t)
	_, err := (&Source{noSleep: true}).ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": "\u200b: @"}))
	require.NoError(t, err)
	assert.NotContains(t, f.asked(), ":")
}

func TestASearchLooksAtFirstPostsOnlyWhenTheAccountMaySeeWhispers(t *testing.T) {
	for name, site := range map[string]map[string]any{"may": {"whispers_allowed_groups_names": []string{"staff"}}, "may, no group": {"whispers_allowed_groups_names": []string{}}, "may not": {}} {
		f := newFake(t)
		next := f.srv.Config.Handler
		f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/site.json" {
				next.ServeHTTP(w, r)
				return
			}
			site["categories"] = f.categories
			f.write(w, site)
		})
		_, err := (&Source{noSleep: true}).ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": "welcome"}))
		require.NoError(t, err)
		want := "in:first welcome"
		if name == "may not" {
			want = "welcome"
		}
		assert.Equal(t, want, f.asked(), name)
	}
}

func TestHiddenTagsAreLeftOutWithTagsOff(t *testing.T) {
	f := newFake(t)
	f.topic(12).tags, f.topic(10).tags = []string{"orders", "layoffs"}, []string{"orders", "layoffs"}
	cfg := f.config(map[string]any{"include_tags": false, "tools": map[string]any{"categories": []any{"engineering"}}})
	s := &Source{noSleep: true}
	catalogue := func() string {
		res, err := s.Discover(pluginsdk.AcceptNotRead(t.Context()), cfg)
		require.NoError(t, err)
		raw, err := json.Marshal(res)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "Tag Group")
		return string(raw)
	}
	search := func() string {
		res, err := s.ExecuteTool(t.Context(), cfg, toolReq(toolSearchTopics, map[string]any{"query": "welcome"}))
		require.NoError(t, err)
		assert.Empty(t, res.Warnings)
		return string(res.Output)
	}
	setTags := func() error {
		_, err := s.PlanTool(t.Context(), cfg, toolReq(toolSetTopicTags, map[string]any{"topic_id": int64(12), "tags": "x"}))
		return err
	}
	assert.NotContains(t, catalogue(), "layoffs")
	assert.Contains(t, search(), "orders")
	assert.NotContains(t, search(), "layoffs")
	require.Error(t, setTags())
	assert.NotContains(t, setTags().Error(), "layoffs")

	f.noTagGroup = true
	assert.Contains(t, catalogue(), "layoffs", "an account that is not staff's is shown what Discourse gives it")
	assert.Contains(t, search(), "layoffs")
	assert.NoError(t, setTags())
}

// The tool has no limit of its own to give; hidden topics do not count towards the 20 it returns.
func TestHiddenTopicsTakeNoPlacesInASearch(t *testing.T) {
	f := newFake(t)
	var hidden []*fakeTopic
	for i := range int64(25) {
		hidden = append(hidden, &fakeTopic{id: 200 + i, title: "Welcome to the layoffs", category: 3, archetype: "regular", visible: true})
	}
	f.topics = append(hidden, f.topics...)
	res, err := (&Source{noSleep: true}).ExecuteTool(t.Context(), f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": "welcome"}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), `"topic_id":12`)
	assert.NotContains(t, string(res.Output), "layoffs")
	assert.Contains(t, res.Summary, "Found 1 ")
}
