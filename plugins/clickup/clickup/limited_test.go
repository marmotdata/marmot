package clickup

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// found tells the folders and lists a run found, by ID, with whether the text of each is marked as open.
func found(t *testing.T, f *fake, extra map[string]any) map[string]string {
	t.Helper()
	config := pluginsdk.RawConfig{"token": testToken}
	for k, v := range extra {
		config[k] = v
	}
	res, err := f.source().Discover(t.Context(), config)
	require.NoError(t, err)
	state := map[string]string{}
	for _, d := range res.Documentation {
		state[d.MRN] = "closed"
	}
	for _, s := range res.Statistics {
		if s.MetricName == "marmot.text.open" {
			state[s.AssetMRN] = "open"
		}
	}
	out := map[string]string{}
	for _, a := range res.Assets {
		out[(*a.MRN)[strings.LastIndex(*a.MRN, "/")+1:]] = state[*a.MRN]
		reason, closed := a.Metadata["text_closed_reason"]
		assert.Equal(t, state[*a.MRN] == "closed", closed, *a.MRN)
		if closed {
			assert.Nil(t, a.Description, "the description is the start of the text")
			assert.Contains(t, reason, "include_limited")
		}
	}
	return out
}

func TestWhatIsPrivateIsLeftOut(t *testing.T) {
	const incidents, datasets = "4001", "4003"
	// The one line of 4003 is its description alone.
	all := map[string]string{"9001": "", "90010": "", "90011": "", "300": "", "301": "", "302": "", "4001": "open", "4002": "", "4003": "", "4004": "", "4005": ""}
	private := func(space int) func(*fake) { return func(f *fake) { f.spaces["9001"][space]["private"] = true } }
	private0 := func(id string) func(*fake) { return func(f *fake) { f.private[id] = true } }
	for name, tc := range map[string]struct {
		change func(*fake)
		extra  map[string]any
		gone   []string
		closed []string
	}{
		"nothing is private":               {change: func(*fake) {}},
		"a list":                           {change: private0(incidents), gone: []string{incidents}},
		"a list without a description":     {change: private0("4002"), gone: []string{"4002"}},
		"a folder with a folder in it":     {change: private0("300"), gone: []string{"300", "302", "4001", "4004"}},
		"a space":                          {change: private(1), gone: []string{"90011", "4005"}},
		"a private space that is named":    {change: private(0), extra: map[string]any{"spaces": []any{"90010", "90011"}}, closed: []string{incidents, datasets}},
		"a private list in a named space":  {change: func(f *fake) { private(0)(f); f.private[datasets] = true }, extra: map[string]any{"spaces": []any{"90010", "90011"}}, gone: []string{datasets}, closed: []string{incidents}},
		"all of it with include_limited":   {change: func(f *fake) { private(1)(f); f.private[incidents], f.private["301"] = true, true }, extra: map[string]any{"include_limited": true}},
		"a list ClickUp says nothing of":   {change: func(f *fake) { f.untold[incidents] = true }, closed: []string{incidents}},
		"a folder it says nothing of":      {change: func(f *fake) { f.untold["300"] = true }, closed: []string{incidents}},
		"nothing told but include_limited": {change: func(f *fake) { f.untold[incidents], f.untold["300"], f.untold[datasets] = true, true, true }, extra: map[string]any{"include_limited": true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			tc.change(f)
			want := map[string]string{}
			for id, state := range all {
				want[id] = state
			}
			for _, id := range tc.gone {
				delete(want, id)
			}
			for _, id := range tc.closed {
				want[id] = "closed"
			}
			assert.Equal(t, want, found(t, f, tc.extra))
		})
	}
}

func TestEachFolderAndListIsAskedAboutOnce(t *testing.T) {
	f := newFake(t)
	found(t, f, nil)
	asked := 0
	for _, p := range f.paths() {
		if strings.HasSuffix(p, "/acls") {
			asked++
		}
	}
	assert.Equal(t, 8, asked, "three folders and five lists")
}

func TestAnOutageWhileAskingFailsTheRun(t *testing.T) {
	f := newFake(t)
	f.fail["/api/v3/workspaces/9001/list/4001/acls"] = http.StatusInternalServerError
	_, err := f.source().Discover(t.Context(), pluginsdk.RawConfig{"token": testToken})
	require.ErrorContains(t, err, "who may see ClickUp list 4001")
}

func TestToolsTriggerAndPreviewAnswerForAPrivateListAsForNone(t *testing.T) {
	create := req(toolCreateTask, map[string]any{"list_id": "4001", "name": "Investigate load"}, "")
	change := req(toolChangeStatus, map[string]any{"task_id": "abc123", "status": "complete"}, "")
	for name, tc := range map[string]struct {
		change  func(*fake)
		extra   map[string]any
		visible bool
	}{
		"open":               {change: func(*fake) {}, visible: true},
		"a private list":     {change: func(f *fake) { f.private["4001"] = true }},
		"a private folder":   {change: func(f *fake) { f.private["300"] = true }},
		"a private space":    {change: func(f *fake) { f.spaces["9001"][0]["private"] = true }},
		"a named space":      {change: func(f *fake) { f.spaces["9001"][0]["private"] = true }, extra: map[string]any{"spaces": []any{"90010"}}, visible: true},
		"include_limited":    {change: func(f *fake) { f.private["4001"] = true }, extra: map[string]any{"include_limited": true}, visible: true},
		"ClickUp won't tell": {change: func(f *fake) { f.untold["4001"], f.untold["300"] = true, true }, visible: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			tc.change(f)
			config := toolConfig("4001")
			config["enable_preview"] = true
			for k, v := range tc.extra {
				config[k] = v
			}
			s, ctx := f.source(), context.Background()
			_, planned := s.PlanTool(ctx, config, create)
			_, changed := s.PlanTool(ctx, config, change)
			_, _, previewed := s.FetchSampleData(ctx, config, listAsset("4001"))
			now := time.UnixMilli(f.clockMillis)
			w, _ := watchFor(t, f, triggerTaskCreated, map[string]any{"lists": []any{"4001"}}, &now)
			var err error
			w.config, err = loadConfig(config)
			require.NoError(t, err)
			for what, err := range map[string]error{"create": planned, "change": changed, "preview": previewed, "poll": w.pollOnce(ctx)} {
				if tc.visible {
					assert.NoError(t, err, what)
				} else {
					assert.Equal(t, "NotFound", codeOf(err), what)
				}
			}
		})
	}
}

func TestAWorkingTokenThatMayNotAskKeepsEveryList(t *testing.T) {
	old := log.Logger
	t.Cleanup(func() { log.Logger = old })
	var out bytes.Buffer
	log.Logger = zerolog.New(&out)
	f := newFake(t)
	for _, id := range []string{"300", "301", "302", "4001", "4002", "4003", "4004", "4005"} {
		f.untold[id] = true
	}
	assert.Len(t, found(t, f, nil), 11)
	assert.Contains(t, out.String(), `"folders":3,"lists":5,"message":"ClickUp does not tell this token`)
}

func TestAskingWaitsForTheRateLimit(t *testing.T) {
	f := newFake(t)
	f.private["4005"] = true
	f.limitedACLs, f.resetAt = 1, strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10)
	s := f.source()
	waited := time.Duration(0)
	s.sleep = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	res, err := s.Discover(t.Context(), pluginsdk.RawConfig{"token": testToken})
	require.NoError(t, err)
	assert.Positive(t, waited)
	for _, a := range res.Assets {
		assert.NotEqual(t, "4005", a.Metadata["list_id"])
	}
}
