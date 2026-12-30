package pipelinetools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type who struct {
	auth.Principal
	may []string
}

func (who) IsAdmin() bool { return false }

func (w who) HasPermission(resource, action string) bool {
	for _, p := range w.may {
		if p == resource+":"+action {
			return true
		}
	}
	return false
}

var (
	viewer  = who{may: []string{"ingestion:view"}}
	manager = who{may: []string{"ingestion:view", "ingestion:manage", "tool:manage", "access:manage"}}
	narrow  = who{}
)

func TestEachReasonIsOneSentenceAndOneThingToDo(t *testing.T) {
	refuse := func(s runs.Schedule) error { _, _, err := Eligible(&s); return err }
	// Where someone who may put it right is sent
	pages := map[string]string{"off": "/runs/7?tab=tools", "one off": "/runs/7?tab=tools", "queries off": "/pipelines/7/edit", "a switch": "/pipelines/7/edit", "a sign-in": "/pipelines/7/edit"}
	for name, tc := range map[string]struct {
		why              Why
		person, may, key string
	}{
		"missing": {Why{Cause: CauseMissing}, `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`, "", ""},
		"off": {Why{Cause: CauseOff, ID: "7", Reads: []string{"Read logs"}}, `Tools are switched off for pipeline "x", which could read: Read logs. An administrator can switch them on in its Tools tab.`,
			`Tools are switched off for pipeline "x", which could read: Read logs. You can switch them on in its Tools tab.`, `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`},
		"one off":               {Why{Cause: CauseToolOff, ID: "7", Tool: "logs"}, `"logs" is switched off for pipeline "x". An administrator can switch it on in its Tools tab.`, `"logs" is switched off for pipeline "x". You can switch it on in its Tools tab.`, ""},
		"no tool":               {Why{Cause: CauseNoTool, Tool: "logz"}, `Pipeline "x" has no tool "logz". Check its name.`, "", ""},
		"starting":              {Why{Cause: CauseStarting}, `The tools of pipeline "x" are still starting. Try again in a moment.`, "", ""},
		"elsewhere":             {Why{Cause: CauseAway}, `The runner that serves pipeline "x" from outside Marmot is not connected. Whoever runs it can start it.`, "", `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`},
		"community":             {Why{Cause: CauseNotEligible, Err: refuse(runs.Schedule{PluginID: "alice/thing"})}, `Tools cannot be switched on for pipeline "x": the tools of community plugins do not run on the local runner. No setting changes that.`, "", `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`},
		"queries off":           {Why{Cause: CauseQueriesOff}, `Queries are switched off for pipeline "x". An administrator can switch them on in its settings.`, `Queries are switched off for pipeline "x". You can switch them on in its settings.`, `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`},
		"a switch":              {Why{Cause: CauseEmptyList, Tool: "t", ReadGap: plugin.ReadGap{Switch: "Read tickets"}}, `"t" reads nothing yet for pipeline "x", since "Read tickets" is off. An administrator can switch it on in the pipeline's settings.`, `"t" reads nothing yet for pipeline "x", since "Read tickets" is off. You can switch it on in the pipeline's settings.`, `"t" reads nothing yet for pipeline "x". An administrator can add what it may read in the pipeline's settings.`},
		"queries off elsewhere": {Why{Cause: CauseQueriesOff, Served: true}, `Pipeline "x" is served from outside Marmot, and its runner did not report that it answers queries. If its plugin supports them, whoever runs it can update the runner and start it again.`, "", `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`},
		"a sign-in":             {Why{Cause: CauseSignIn, Err: errors.New("Invalid API key.")}, `The system behind pipeline "x" did not accept the account it signs in with. An administrator can check the sign-in in the pipeline's settings.`, "Invalid API key. You can check the sign-in in the pipeline's settings.", `The system behind pipeline "x" did not accept the account it signs in with. An administrator can check the sign-in.`},
		"a sign-in elsewhere":   {Why{Cause: CauseSignIn, Served: true, Err: errors.New("Invalid API key")}, `The system behind pipeline "x" did not accept the account it signs in with. Whoever runs the pipeline's plugin can check the sign-in where it runs.`, "Invalid API key. Whoever runs the pipeline's plugin can check the sign-in where it runs.", `The system behind pipeline "x" did not accept the account it signs in with. An administrator can check the sign-in.`},
		"none served":           {Why{Cause: CauseNoneServed, Err: errors.New("does not allow tools to run")}, `The runner for pipeline "x" does not allow tools to run. Whoever runs it can put that right.`, "", `There is no pipeline "x" that you can use. Check its name, or ask an administrator.`},
	} {
		tc.why.Pipeline, tc.why.ID = "x", "7"
		if tc.may == "" {
			tc.may = tc.person
		}
		if tc.key == "" {
			tc.key = tc.person
		}
		assert.Equal(t, tc.person, tc.why.Error(), name)
		assert.Equal(t, tc.person, tc.why.For(viewer).Error(), name)
		assert.Equal(t, tc.may, tc.why.For(manager).Error(), name)
		assert.Equal(t, tc.key, tc.why.For(narrow).Error(), name)
		assert.Equal(t, tc.key, ToldTo(&tc.why, nil).Error(), name)
		page, label := tc.why.For(manager).Page()
		assert.Equal(t, pages[name], page, name)
		assert.Equal(t, page != "", label != "", name)
		for _, by := range []who{viewer, narrow} {
			page, _ = tc.why.For(by).Page()
			assert.Empty(t, page, name)
		}
		assert.NotContains(t, tc.why.For(manager).Error(), "tools.", name)
	}
	editor := who{may: []string{"ingestion:view", "ingestion:manage", "tool:manage"}}
	assert.Contains(t, (&Why{Cause: CauseQueriesOff, Pipeline: "x"}).For(editor).Error(), "An administrator can", "who edits pipelines may not decide which answer queries")
	hidden := (&Why{Cause: CauseNotEligible, Pipeline: "x", ID: "7", Err: ErrNotEligible}).For(narrow)
	assert.NotErrorIs(t, hidden, ErrNotEligible, "that it exists is not in the error either")
	assert.Empty(t, hidden.ID)
	other := errors.New("no database")
	assert.Equal(t, other, ToldTo(other, narrow))
}

func TestAConnectionThatGivesNoTokenSaysWhyAndWhatToDo(t *testing.T) {
	none := `There is no repository "a" that tools may read for pipeline "x". Check its name, or ask whoever connected GitHub to add it.`
	for name, tc := range map[string]struct {
		refused           githubconnect.Error
		person, may, page string
	}{
		"somebody has to connect again": {githubconnect.Error{Reason: githubconnect.ReasonConnectAgain},
			`Tools cannot use the GitHub connection of pipeline "x" as it is. An administrator can connect it to GitHub again in its settings.`,
			`Tools cannot use the GitHub connection of pipeline "x" as it is. You can connect it to GitHub again in its settings.`, "/pipelines/7/edit"},
		"whoever connected left": {githubconnect.Error{Reason: githubconnect.ReasonPersonLost, Person: "ana"},
			`Whoever connected pipeline "x" to GitHub can no longer read "a". An administrator can connect it to GitHub again in its settings.`,
			`ana, who connected pipeline "x" to GitHub, can no longer read "a". You can connect it to GitHub again in its settings.`, "/pipelines/7/edit"},
		"not connected": {githubconnect.Error{Reason: githubconnect.ReasonNotConnected}, none, none, "/pipelines/7/edit"},
		"not chosen": {githubconnect.Error{Reason: githubconnect.ReasonNotChosen}, none,
			`The private repository "a" is not one that tools may read for pipeline "x". You can choose it in its Tools tab.`, "/runs/7?tab=tools"},
		"the App lacks": {githubconnect.Error{Reason: githubconnect.ReasonAppLacks, Missing: []string{"checks", "statuses"}},
			`The GitHub App of pipeline "x" may not read checks and commit statuses. An administrator can allow it on GitHub, from Settings > Integrations.`,
			`The GitHub App of pipeline "x" may not read checks and commit statuses. You can allow it on GitHub, from Settings > Integrations.`, "/settings/integrations"},
		"not accepted": {githubconnect.Error{Reason: githubconnect.ReasonNotAccepted, Account: "acme", Missing: []string{"actions"}},
			`The account that pipeline "x" reads has not accepted yet that its GitHub App reads workflow runs. An owner of it can on GitHub, from Settings > Integrations.`,
			`acme has not accepted yet that its GitHub App reads workflow runs. An owner of it can on GitHub, from Settings > Integrations.`, "/settings/integrations"},
		"GitHub's limit": {githubconnect.Error{Reason: githubconnect.ReasonLimited, RetryAfter: 90 * time.Second},
			`GitHub takes no more requests for pipeline "x" for now. Try again in 2 minutes.`, `GitHub takes no more requests for pipeline "x" for now. Try again in 2 minutes.`, ""},
		"a limit of no known length": {githubconnect.Error{Reason: githubconnect.ReasonLimited},
			`GitHub takes no more requests for pipeline "x" for now. Try again in a few minutes.`, `GitHub takes no more requests for pipeline "x" for now. Try again in a few minutes.`, ""},
		"GitHub is down": {githubconnect.Error{Reason: githubconnect.ReasonNoAnswer},
			`GitHub did not answer for pipeline "x". Try again in a moment.`, `GitHub did not answer for pipeline "x". Try again in a moment.`, ""},
		"another kind": {githubconnect.Error{Reason: githubconnect.ReasonUnsupported},
			`Tools cannot use the GitHub connection of pipeline "x". An administrator can use an access token in its settings instead.`,
			`Tools cannot use the GitHub connection of pipeline "x". You can use an access token in its settings instead.`, "/pipelines/7/edit"},
	} {
		var why *Why
		require.ErrorAs(t, NoToken(&tc.refused, Why{Pipeline: "x", ID: "7", Tool: "read_file", Repo: "a"}), &why, name)
		assert.Equal(t, tc.person, why.Error(), name)
		assert.Equal(t, tc.may, why.For(manager).Error(), name)
		page, label := why.For(manager).Page()
		assert.Equal(t, tc.page, page, name)
		assert.Equal(t, page != "", label != "", name)
		for _, by := range []auth.Principal{viewer, narrow, nil} {
			assert.Equal(t, tc.person, why.For(by).Error(), name)
			page, _ = why.For(by).Page()
			assert.Empty(t, page, name)
		}
	}
	other := &githubconnect.Error{Message: "GitHub answered for something other than this repository"}
	assert.Equal(t, error(other), NoToken(other, Why{}), "one with no reason has words of its own")

	about := Why{Pipeline: "x", ID: "7", Tool: "read_pull_request", Repo: "a"}
	assert.Nil(t, WithLess(nil, about))
	lacks := WithLess(&githubconnect.Error{Reason: githubconnect.ReasonAppLacks, Missing: []string{"checks", "statuses"}}, about)
	assert.Equal(t, `This leaves out checks and commit statuses, which the GitHub App of pipeline "x" may not read. You can allow it on GitHub, from Settings > Integrations.`, lacks.For(manager).Error())
	waits := WithLess(&githubconnect.Error{Reason: githubconnect.ReasonNotAccepted, Account: "acme", Missing: []string{"checks"}}, about)
	assert.Equal(t, `This leaves out checks, since acme has not accepted yet that its GitHub App reads them. An owner of it can on GitHub, from Settings > Integrations.`, waits.For(manager).Error())
	assert.NotContains(t, waits.For(narrow).Error(), "acme")
	require.NoError(t, NoToken(nil, Why{}))
}

func TestExplainFindsWhatIsInTheWay(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string, args ...any) {
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	meta := pluginsdk.Meta{ID: "whyful", Name: "Whyful", SupportsTools: true, Tools: []pluginsdk.ToolSpec{
		{Name: "logs", Title: "Read logs", Reversibility: pluginsdk.ReversibilityReadOnly}, {Name: "scale", Title: "Scale", Risk: 2, Reversibility: pluginsdk.ReversibilityReversible}}}
	require.NoError(t, plugin.GetRegistry().Register(meta, nil))
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore("whyful") })
	exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled) VALUES ('x', 'whyful', '{}', '0 0 * * *', true)`)
	refused, starting := error(nil), false
	ask := func(pipeline, tool string) *Why {
		t.Helper()
		w, err := Explain(t.Context(), db, Asked{Pipeline: pipeline, Tool: tool, Eligible: func(context.Context, string) error { return refused },
			Starting: func(context.Context, string) (bool, bool, error) { return starting, starting, nil }})
		require.NoError(t, err)
		return w
	}
	assert.Equal(t, CauseMissing, ask("y", "logs").Cause)
	assert.Equal(t, CauseOff, ask("x", "logz").Cause, "whether there is such a tool would say that the pipeline is there")
	off := ask("x", "logs")
	assert.Equal(t, CauseOff, off.Cause)
	assert.Equal(t, []string{"Read logs"}, off.Reads, "a write is not something it could read")
	require.ErrorIs(t, off, ErrToolOff)
	exec(`INSERT INTO pipeline_tools (schedule_id, tools) SELECT id, '{scale}' FROM ingestion_schedules`)
	assert.Equal(t, CauseToolOff, ask("x", "logs").Cause)
	assert.Equal(t, CauseNoTool, ask("x", "logz").Cause)
	assert.Equal(t, CauseNotRunning, ask("x", "").Cause)
	starting = true
	assert.Equal(t, CauseStarting, ask("x", "scale").Cause)
	refused = &notEligible{reason: "no"}
	assert.Equal(t, CauseNotEligible, ask("x", "scale").Cause)
	_, err := Explain(t.Context(), db, Asked{Pipeline: "x", Eligible: func(context.Context, string) error { return errors.New("no database") }})
	require.ErrorContains(t, err, "no database")
	refused = nil
	exec(`UPDATE ingestion_schedules SET plugin_id = 'github', config = '{"connection": "grant"}'`)
	change := ask("x", "scale")
	assert.Equal(t, `"scale" makes changes, and the GitHub connection of pipeline "x" only reads. You can use an access token in its settings instead.`, change.For(manager).Error())
	assert.Equal(t, CauseToolOff, ask("x", "logs").Cause)
	exec(`UPDATE ingestion_schedules SET served_by_type = 'user', served_by_id = gen_random_uuid()`)
	assert.Equal(t, CauseAway, ask("x", "scale").Cause)
}

func TestWhyNoQueries(t *testing.T) {
	registry := plugin.GetRegistry()
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "asks", Name: "Asks", SupportsQuery: true}, nil))
	require.NoError(t, registry.Register(pluginsdk.Meta{ID: "asksnot", Name: "Asks Not"}, nil))
	t.Cleanup(func() { registry.RemoveCore("asks"); registry.RemoveCore("asksnot") })
	id := "7"
	for name, tc := range map[string]struct {
		schedule *runs.Schedule
		says     string
		is       error
	}{
		"missing":                 {nil, "There is no pipeline", dataquery.ErrSourceNotFound},
		"off":                     {&runs.Schedule{PluginID: "asks"}, "Queries are switched off", dataquery.ErrSourceNotFound},
		"cannot":                  {&runs.Schedule{PluginID: "asksnot"}, "The Asks Not plugin", dataquery.ErrQueryUnsupported},
		"not installed":           {&runs.Schedule{PluginID: "gone", Queryable: true}, "is not installed", dataquery.ErrQueryUnsupported},
		"off elsewhere":           {&runs.Schedule{PluginID: "asks", ServedByID: &id}, "did not report that it answers queries", dataquery.ErrSourceNotFound},
		"off, unknown elsewhere":  {&runs.Schedule{PluginID: "gone", ServedByID: &id}, "If its plugin supports them", dataquery.ErrSourceNotFound},
		"cannot, says the runner": {&runs.Schedule{PluginID: "gone", ServedByID: &id, PluginAnswersNone: true}, `The gone plugin of pipeline "x" does not answer queries`, dataquery.ErrQueryUnsupported},
		"cannot, elsewhere":       {&runs.Schedule{PluginID: "asksnot", ServedByID: &id}, "does not answer queries", dataquery.ErrQueryUnsupported},
		"nothing, elsewhere":      {&runs.Schedule{PluginID: "gone", ServedByID: &id, Queryable: true}, "", nil},
		"nothing":                 {&runs.Schedule{PluginID: "asks", Queryable: true}, "", nil},
	} {
		w := WhyNoQueries("x", tc.schedule)
		if tc.is == nil {
			assert.Nil(t, w, name)
			continue
		}
		require.ErrorIs(t, w, tc.is, name)
		assert.True(t, strings.Contains(w.Error(), tc.says), "%s: %s", name, w)
	}
}
