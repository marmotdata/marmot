package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// leavesOutRestricted are the plugins that leave out what only some of a source's people may see. Each has a TestRecordWhatIsRestrictedLater.
var leavesOutRestricted = []string{"asana", "atlassian", "azuredevops", "bookstack", "clickup", "coda", "discourse", "dropbox", "figma", "freshdesk", "gitbook", "github", "gitlab", "googledrive", "guru", "intercom", "linear", "looker", "mediawiki", "monday", "outline", "pagerduty", "sharepoint", "trello", "wikijs", "zendesk"}

// nothingEmptied are those whose restricted things sit in nothing the plugin sends, or in what it only sends with something in it.
var nothingEmptied = map[string]bool{"coda": true, "github": true, "linear": true}

// namesUnread are those that name what a run could not read, so one of their cases must have an unread part. Google Drive names none while it leaves something out, and with BookStack what it did not read goes then too.
var namesUnread = map[string]bool{"atlassian": true, "dropbox": true, "gitbook": true, "github": true, "gitlab": true, "linear": true, "looker": true, "mediawiki": true, "monday": true, "outline": true, "sharepoint": true}

// recordedSource answers with what a plugin's own test recorded.
type recordedSource struct{ result *plugin.DiscoveryResult }

func (s *recordedSource) Validate(raw plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return raw, nil
}

func (s *recordedSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return s.result, nil
}

// MARMOT_TEST_PLUGINS names the plugins to build and run, or all of them, as make verify-plugin does for its own.
func TestWhatIsRestrictedLaterLeavesTheCatalog(t *testing.T) {
	chosen := strings.Split(os.Getenv("MARMOT_TEST_PLUGINS"), ",")
	root, err := filepath.Abs("../../../plugins")
	require.NoError(t, err)
	for _, name := range leavesOutRestricted {
		test := filepath.Join(root, name, name, "restricted_later_test.go")
		require.FileExists(t, test)
		if chosen[0] != "all" && !slices.Contains(chosen, name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			if os.Getenv("MARMOT_TEST_POSTGRES_DSN") == "" {
				t.Skip("MARMOT_TEST_POSTGRES_DSN not set")
			}
			dir := t.TempDir()
			cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-run", "^TestRecordWhatIsRestrictedLater$", "./"+name) //nolint:gosec // G204: the names above
			cmd.Dir = filepath.Join(root, name)
			cmd.Env = append(os.Environ(), "GOWORK=off", "MARMOT_RECORD_RUNS="+dir)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			files, err := filepath.Glob(filepath.Join(dir, "*.json"))
			require.NoError(t, err)
			require.NotEmpty(t, files)
			emptied, unread := false, false
			for _, file := range files {
				t.Run(strings.TrimSuffix(filepath.Base(file), ".json"), func(t *testing.T) {
					e, u := leavesTheCatalog(t, file, map[string]any{}, 1)
					emptied, unread = emptied || e, unread || u
					t.Run("with two pipelines that have a filter", func(t *testing.T) {
						leavesTheCatalog(t, file, map[string]any{"filter": map[string]any{"include": []any{".+"}}}, 2)
					})
				})
			}
			assert.NotEqual(t, nothingEmptied[name], emptied, "one of the cases must restrict the last thing in what holds it")
			assert.Equal(t, namesUnread[name], unread, "one of the cases must leave another part unread")
		})
	}
}

// leavesTheCatalog puts two recorded runs of each of some pipelines through the scheduler and reports whether the change emptied something that is still sent and whether it named an unread part.
func leavesTheCatalog(t *testing.T, file string, config map[string]any, pipelines int) (emptied, unread bool) {
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var recorded struct {
		Meta          pluginsdk.Meta
		Before, After *plugin.DiscoveryResult
		// Still is what a run finds after the change when it reads everything. Only a plugin that names unread parts records it.
		Still *plugin.DiscoveryResult
		// Lost says that the login lost its rights instead, so nothing may go but what the run names as closed and what only that held.
		Lost bool
	}
	require.NoError(t, json.Unmarshal(raw, &recorded))
	if recorded.Still == nil {
		recorded.Still = recorded.After
	}

	e := newNotReadEnv(t)
	ctx := t.Context()
	svc := NewScheduleService(NewSchedulePostgresRepository(e.pool))
	source := &recordedSource{result: recorded.Before}
	// The database of its own has no plugins, so the test's name for one never meets the real one.
	recorded.Meta.ID = "test-recorded-" + recorded.Meta.ID
	plugin.GetRegistry().Replace(recorded.Meta, source)
	plugin.GetLoadState().MarkReady()
	s := NewScheduler(svc, e.service, nil, plugin.GetRegistry(), nil, &SchedulerConfig{DB: e.pool, SchedulerInterval: 50 * time.Millisecond, PollInterval: 20 * time.Millisecond})
	require.NoError(t, s.Start(context.WithoutCancel(ctx)))
	defer s.Stop()
	ids := make([]string, pipelines)
	for i := range ids {
		p, err := svc.CreateSchedule(ctx, fmt.Sprintf("recorded %d", i), recorded.Meta.ID, config, "0 2 * * *", true, false, false, nil)
		require.NoError(t, err)
		ids[i] = p.ID
	}
	run := func(n int) {
		for _, id := range ids {
			require.NoError(t, svc.UpdateScheduleNextRun(ctx, id, time.Now().Add(-time.Second)))
			require.Eventually(t, func() bool {
				all, _, err := svc.ListJobRuns(ctx, &id, nil, 10, 0)
				if err != nil || len(all) < n {
					return false
				}
				for _, r := range all {
					if r.Status != JobStatusSucceeded {
						require.NotEqual(t, JobStatusFailed, r.Status, "%v", r.ErrorMessage)
						return false
					}
				}
				return true
			}, 20*time.Second, 20*time.Millisecond)
		}
	}

	described := func(r *plugin.DiscoveryResult) map[string]string {
		out := map[string]string{}
		for _, a := range r.Assets {
			if !a.AttachOnly {
				out[*a.MRN] = a.Type
			}
		}
		return out
	}
	holds := func(r *plugin.DiscoveryResult) map[string]bool {
		out := map[string]bool{}
		for _, l := range r.Lineage {
			out[l.Source] = out[l.Source] || l.Type == "CONTAINS"
		}
		return out
	}
	was, still := described(recorded.Before), described(recorded.Still)
	closed := 0
	if recorded.Lost {
		require.Empty(t, described(recorded.After))
		still = maps.Clone(was)
		for _, a := range recorded.After.Assets {
			delete(still, *a.MRN)
		}
		for more := true; more; {
			more = false
			for m := range still {
				in, open := false, false
				for _, l := range recorded.Before.Lineage {
					if l.Type == "CONTAINS" && l.Target == m {
						_, stays := still[l.Source]
						in, open = true, open || stays
					}
				}
				if in && !open {
					delete(still, m)
					more = true
				}
			}
		}
		closed = len(was) - len(still)
	}
	held, holding := holds(recorded.Before), holds(recorded.Still)
	run(1)
	for m := range was {
		require.True(t, e.has(t, m), m)
	}
	// People wrote on everything, which holds nothing back.
	_, err = e.pool.Exec(ctx, `
		INSERT INTO users (id, username, name) VALUES ('00000000-0000-0000-0000-000000000001', 'ana', 'Ana') ON CONFLICT DO NOTHING;
		UPDATE assets SET user_description = 'zebrawords'; INSERT INTO asset_owners (asset_id, user_id) SELECT id, '00000000-0000-0000-0000-000000000001' FROM assets`)
	require.NoError(t, err)
	written := func() []string {
		return stringsOf(t, e.pool, `SELECT a.id || ' ' || a.mrn || ' ' || a.user_description FROM assets a JOIN asset_owners o ON o.asset_id = a.id ORDER BY a.mrn`)
	}
	before := written()
	source.result = recorded.After
	run(2)
	left := 0
	for m, kind := range was {
		if _, stays := still[m]; stays {
			assert.True(t, e.has(t, m), "%s %s is as open as before", kind, m)
			continue
		}
		left++
		assert.False(t, e.has(t, m), "%s %s is restricted now", kind, m)
	}
	if recorded.Lost {
		require.Equal(t, closed, left)
		require.NotEmpty(t, still)
	} else {
		require.NotZero(t, left, "the change restricted nothing")
	}
	for m := range still {
		if held[m] && !holding[m] && !recorded.Lost {
			emptied = true
		}
	}
	source.result = recorded.Before
	run(3)
	assert.Equal(t, before, written(), "what is open again comes back whole")
	return emptied, len(recorded.After.NotRead) > 0
}
