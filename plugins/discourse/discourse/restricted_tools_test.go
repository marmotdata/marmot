package discourse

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

// sameRefusal checks that what discovery leaves out is refused in the words for something that is not there.
func sameRefusal(t *testing.T, hidden, absent error, hiddenID, absentID string) {
	t.Helper()
	require.Error(t, hidden)
	require.Error(t, absent)
	assert.ErrorContains(t, hidden, "the connection may lack a permission")
	assert.Equal(t, codes.NotFound, code(hidden))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(hidden.Error(), hiddenID, "X"))
	assert.ErrorContains(t, hidden, "Marmot also leaves out what only some people may see")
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
