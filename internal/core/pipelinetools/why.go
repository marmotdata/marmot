package pipelinetools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/consolepages"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Why a pipeline does not run a tool or answer a query. Chat, MCP, the Query page and agents all give the words made here, so a person hears one reason wherever they ask.

var (
	// ErrNoPipeline means there is no pipeline with that id or name.
	ErrNoPipeline = errors.New("pipeline not found")
	// ErrToolOff means nobody switched the tool on, which is all that is in its way.
	ErrToolOff = errors.New("this tool is switched off for this pipeline")
)

// Cause is what stands in the way.
type Cause int

const (
	CauseMissing Cause = iota
	// CauseOff has nothing switched on, CauseToolOff only not the tool that was asked for.
	CauseOff
	CauseToolOff
	CauseNoTool
	CauseNotEligible
	CauseStarting
	CauseNotRunning
	// CauseAway is a pipeline a runner outside Marmot serves, with no such runner there.
	CauseAway
	// CauseNoneServed is a runner that is there and runs no tools, for the reason in Err.
	CauseNoneServed
	// CauseEmptyList is a read that is on and may see nothing until a list in the pipeline's settings has an entry or a setting is on.
	CauseEmptyList
	CauseQueriesOff
	CauseNoQueries
	CauseNoPlugin
	// CauseSignIn is a system that did not accept the pipeline's own sign-in.
	CauseSignIn
	// CauseConnection is a GitHub connection that gives the call no token, for the reason in Connection.
	CauseConnection
)

// Why is one reason and the one thing to do about it. It names an administrator as who can do it until For is told who asks.
type Why struct {
	Cause    Cause
	Pipeline string
	Tool     string
	// ID is the pipeline's id, empty for someone who may not see it.
	ID string
	// ReadGap is what the settings lack for a read, by their labels.
	plugin.ReadGap
	// Reads are the titles of what could be read if tools were on.
	Reads []string
	// Plugin is the plugin's name.
	Plugin string
	// Err is the reason a pipeline cannot have tools, an ErrNotEligible, the one its runner runs none, or what a system said of the sign-in.
	Err error
	// Connection is why a GitHub connection gives no token, and Repo the repository the call named.
	Connection *githubconnect.Error
	Repo       string
	// Less is set when the call was answered all the same, without what Connection says is missing.
	Less bool
	// Served is set for a pipeline whose plugin runs outside Marmot, which holds none of its settings.
	Served bool

	// hidden is set when whoever this is told to may not see pipelines, may when they can put it right, said when they may hear what the system said of a sign-in, which can name the account and address the pipeline uses, or who connected it to GitHub.
	hidden, may, said bool
}

// maxNamed bounds the tools a reason names, to stay one short sentence.
const maxNamed = 4

func (w *Why) Error() string {
	name := fmt.Sprintf("%q", safetext.Truncate(w.Pipeline, 255))
	who := "An administrator can "
	if w.may {
		who = "You can "
	}
	switch w.Cause {
	case CauseOff:
		could := ""
		if len(w.Reads) > 0 {
			could = ", which could read: " + strings.Join(w.Reads, ", ")
		}
		return "Tools are switched off for pipeline " + name + could + ". " + who + "switch them on in its Tools tab."
	case CauseToolOff:
		return fmt.Sprintf("%q is switched off for pipeline %s. %sswitch it on in its Tools tab.", w.Tool, name, who)
	case CauseNoTool:
		return fmt.Sprintf("Pipeline %s has no tool %q. Check its name.", name, w.Tool)
	case CauseNotEligible:
		reason, do := ineligible(w.Err)
		if do == "" {
			return "Tools cannot be switched on for pipeline " + name + ": " + reason + ". No setting changes that."
		}
		return "Tools cannot be switched on for pipeline " + name + ": " + reason + ". " + who + do + "."
	case CauseStarting:
		return "The tools of pipeline " + name + " are still starting. Try again in a moment."
	case CauseNotRunning:
		return "The tools of pipeline " + name + " are not running. " + who + "see what they need in Settings > Plugins."
	case CauseAway:
		return "The runner that serves pipeline " + name + " from outside Marmot is not connected. Whoever runs it can start it."
	case CauseNoneServed:
		return "The runner for pipeline " + name + " " + w.Err.Error() + ". Whoever runs it can put that right."
	case CauseEmptyList:
		reads := fmt.Sprintf("%q reads nothing yet for pipeline %s", w.Tool, name)
		switch {
		case w.List != "" && w.Switch != "":
			return fmt.Sprintf("%s, since %q is empty and %q is off. %schange both in the pipeline's settings.", reads, w.List, w.Switch, who)
		case w.Switch != "":
			return fmt.Sprintf("%s, since %q is off. %sswitch it on in the pipeline's settings.", reads, w.Switch, who)
		case w.List != "":
			return fmt.Sprintf("%s, since %q is empty. %sadd to it in the pipeline's settings.", reads, w.List, who)
		}
		return fmt.Sprintf("%s. %sadd what it may read in the pipeline's settings.", reads, who)
	case CauseQueriesOff:
		if w.Served {
			return "Pipeline " + name + " is served from outside Marmot, and its runner did not report that it answers queries. If its plugin supports them, whoever runs it can update the runner and start it again."
		}
		return "Queries are switched off for pipeline " + name + ". " + who + "switch them on in its settings."
	case CauseNoQueries:
		return "The " + w.Plugin + " plugin of pipeline " + name + " does not answer queries. Look in the catalog for what is known of it."
	case CauseNoPlugin:
		return "The " + w.Plugin + " plugin of pipeline " + name + " is not installed. " + who + "install it in Settings > Plugins."
	case CauseSignIn:
		if w.said {
			return strings.TrimRight(w.Err.Error(), ". ") + ". " + w.checkSignIn()
		}
		return "The system behind pipeline " + name + " did not accept the account it signs in with. " + w.checkSignIn()
	}
	if w.Cause == CauseConnection {
		return w.connection(name, who)
	}
	// The same whether it is not there or whoever asks may not hear that it is, so it must be true of both
	return "There is no pipeline " + name + " that you can use. Check its name, or ask an administrator."
}

// Is matches the errors callers told these apart by before there was one place for the words.
func (w *Why) Is(target error) bool {
	switch w.Cause {
	case CauseMissing:
		return target == ErrNoPipeline || target == dataquery.ErrSourceNotFound
	case CauseOff, CauseToolOff:
		return target == ErrToolOff
	case CauseQueriesOff:
		return target == dataquery.ErrSourceNotFound
	case CauseNoQueries, CauseNoPlugin, CauseAway:
		return target == dataquery.ErrQueryUnsupported
	}
	return false
}

func (w *Why) Unwrap() error { return w.Err }

// For is the reason as by may hear it. Someone who may not see pipelines hears the same of one that is not there and one with nothing for them, so asking tells them no name. Someone who may put it right is told that they can.
func (w *Why) For(by auth.Principal) *Why {
	told := *w
	manages := by != nil && by.HasPermission("ingestion", "manage")
	switch w.Cause {
	case CauseQueriesOff:
		told.may = !w.Served && manages && (by.IsAdmin() || by.HasPermission("access", "manage"))
	case CauseNoPlugin:
		told.may = manages
	case CauseSignIn:
		// The rule for a run's error: connection detail is for whoever manages pipelines
		told.may, told.said = manages && !w.Served, manages
	case CauseConnection:
		// Who connected GitHub, and which of its private repositories are only not chosen, are for those who manage pipelines
		told.said, told.may = manages, manages && (w.Connection.Reason != githubconnect.ReasonNotChosen || by.HasPermission("tool", "manage"))
	case CauseMissing, CauseOff, CauseToolOff, CauseNoTool, CauseNotEligible, CauseStarting, CauseNotRunning, CauseAway, CauseNoneServed, CauseNoQueries, CauseEmptyList:
		told.may = manages && by.HasPermission("tool", "manage")
	}
	if by == nil || !by.HasPermission("ingestion", "view") {
		switch w.Cause {
		case CauseConnection:
			told.ID = ""
		case CauseMissing, CauseOff, CauseNotEligible, CauseAway, CauseNoneServed, CauseQueriesOff, CauseNoQueries, CauseNoPlugin:
			// Err goes too, since it says why
			told = Why{Cause: CauseMissing, Pipeline: w.Pipeline, hidden: true}
		case CauseEmptyList:
			told.ID, told.ReadGap = "", plugin.ReadGap{}
		case CauseSignIn:
			// Where the pipeline runs is not theirs to know
			told = Why{Cause: CauseSignIn, Pipeline: w.Pipeline, Err: w.Err, hidden: true}
		case CauseToolOff, CauseNoTool, CauseStarting, CauseNotRunning:
			// Something there is for them already
		}
	}
	return &told
}

// SignIn is a system that did not accept a pipeline's sign-in and said err.
func SignIn(name, id string, served bool, err error) *Why {
	return &Why{Cause: CauseSignIn, Pipeline: name, ID: id, Served: served, Err: err}
}

// RunsNone is why a runner that is there runs none of a pipeline's tools, or nil when it may run some. served is what it reported, nil when it reported nothing.
func RunsNone(pipeline string, served *pluginserve.ServedTools) *Why {
	reason := ""
	switch {
	case served == nil:
		reason = "does not allow tools to run"
	case served.ManifestDigest == "" || len(served.Manifest) == 0:
		reason = "reported no tools to Marmot"
	case pluginsdk.ManifestDigest(served.Manifest) != served.ManifestDigest:
		// It was checked at enrolment, and is again since it is read back from the database
		reason = "reported tools that do not match their digest"
	case !served.Policy.ToolsAllowed:
		reason = "does not allow tools to run"
	default:
		return nil
	}
	return &Why{Cause: CauseNoneServed, Pipeline: pipeline, Err: errors.New(reason)}
}

// checkSignIn is the one thing to do about a CauseSignIn.
func (w *Why) checkSignIn() string {
	switch {
	case w.hidden:
		return "An administrator can check the sign-in."
	case w.Served:
		return "Whoever runs the pipeline's plugin can check the sign-in where it runs."
	case w.may:
		return "You can check the sign-in in the pipeline's settings."
	}
	return "An administrator can check the sign-in in the pipeline's settings."
}

// Page is the page of Marmot where whoever this was told to with For can put it right and the label of a button to it. Both are empty when they cannot, or when no one page is the place.
func (w *Why) Page() (path, label string) {
	switch {
	case w.inTools():
		return consolepages.Pipeline(w.ID) + "?tab=tools", "Tools of " + w.Pipeline
	case w.may && w.Cause == CauseConnection && (w.Connection.Reason == githubconnect.ReasonAppLacks || w.Connection.Reason == githubconnect.ReasonNotAccepted):
		return consolepages.Integrations, "GitHub App"
	case w.InSettings():
		return consolepages.PipelineSettings(w.ID), "Settings of " + w.Pipeline
	}
	return "", ""
}

func (w *Why) inTools() bool {
	return w.may && !w.hidden && w.ID != "" && (w.Cause == CauseOff || w.Cause == CauseToolOff || w.Cause == CauseConnection && w.Connection.Reason == githubconnect.ReasonNotChosen)
}

// InSettings reports whether whoever this was told to with For can put it right in the pipeline's settings.
func (w *Why) InSettings() bool {
	return w.may && !w.hidden && w.ID != "" && (w.Cause == CauseQueriesOff || w.Cause == CauseSignIn || w.Cause == CauseEmptyList || w.Cause == CauseConnection && w.Connection.Reason != githubconnect.ReasonNotChosen && !w.Connection.Reason.Passes())
}

// ToldTo is err for by: a Why in the words For gives, and any other error as it is.
func ToldTo(err error, by auth.Principal) error {
	var w *Why
	if !errors.As(err, &w) {
		return err
	}
	return w.For(by)
}

// NoToken is why a connection gives a call no token as a Why made of about, err itself when GitHub gave no reason, or nil.
func NoToken(err error, about Why) error {
	var refused *githubconnect.Error
	if !errors.As(err, &refused) || refused.Reason == "" {
		return err
	}
	about.Cause, about.Connection = CauseConnection, refused
	return &about
}

// WithLess is what a call was answered without as a Why made of about, or nil when it had everything.
func WithLess(less *githubconnect.Error, about Why) *Why {
	if less == nil {
		return nil
	}
	about.Cause, about.Connection, about.Less = CauseConnection, less, true
	return &about
}

// later is when to ask again of something that passes.
func later(wait time.Duration) string {
	switch minutes := int(math.Ceil(wait.Minutes())); {
	case wait <= 0:
		return "Try again in a few minutes."
	case minutes == 1:
		return "Try again in a minute."
	case minutes < 55:
		return fmt.Sprintf("Try again in %d minutes.", minutes)
	}
	return "Try again in an hour."
}

// connection words a CauseConnection. who starts with a person and "can".
func (w *Why) connection(name, who string) string {
	repo := fmt.Sprintf("%q", safetext.Truncate(safetext.Line(w.Repo), 100))
	again := who + "connect it to GitHub again in its settings."
	reason := w.Connection.Reason
	if reason == githubconnect.ReasonNotChosen && !w.said {
		reason = githubconnect.ReasonNotConnected
	}
	switch reason {
	case githubconnect.ReasonLimited:
		return "GitHub takes no more requests for pipeline " + name + " for now. " + later(w.Connection.RetryAfter)
	case githubconnect.ReasonNoAnswer:
		return "GitHub did not answer for pipeline " + name + ". Try again in a moment."
	case githubconnect.ReasonPersonLost:
		person := "Whoever connected pipeline " + name + " to GitHub"
		if w.said && w.Connection.Person != "" {
			person = safetext.Truncate(safetext.Line(w.Connection.Person), 100) + ", who connected pipeline " + name + " to GitHub,"
		}
		return person + " can no longer read " + repo + ". " + again
	case githubconnect.ReasonNotChosen:
		return "The private repository " + repo + " is not one that tools may read for pipeline " + name + ". " + who + "choose it in its Tools tab."
	case githubconnect.ReasonNotConnected:
		return "There is no repository " + repo + " that tools may read for pipeline " + name + ". Check its name, or ask whoever connected GitHub to add it."
	case githubconnect.ReasonAppLacks:
		if w.Less {
			return "This leaves out " + rights(w.Connection.Missing) + ", which the GitHub App of pipeline " + name + " may not read. " + who + "allow it on GitHub, from Settings > Integrations."
		}
		return "The GitHub App of pipeline " + name + " may not read " + rights(w.Connection.Missing) + ". " + who + "allow it on GitHub, from Settings > Integrations."
	case githubconnect.ReasonNotAccepted:
		account := "The account that pipeline " + name + " reads"
		if w.said && w.Connection.Account != "" {
			account = safetext.Truncate(safetext.Line(w.Connection.Account), 100)
		}
		if w.Less {
			return "This leaves out " + rights(w.Connection.Missing) + ", since " + strings.Replace(account, "The account", "the account", 1) + " has not accepted yet that its GitHub App reads them. An owner of it can on GitHub, from Settings > Integrations."
		}
		return account + " has not accepted yet that its GitHub App reads " + rights(w.Connection.Missing) + ". An owner of it can on GitHub, from Settings > Integrations."
	case githubconnect.ReasonOnlyReads:
		return fmt.Sprintf("%q makes changes, and the GitHub connection of pipeline %s only reads. %suse an access token in its settings instead.", w.Tool, name, who)
	case githubconnect.ReasonUnsupported:
		return "Tools cannot use the GitHub connection of pipeline " + name + ". " + who + "use an access token in its settings instead."
	}
	return "Tools cannot use the GitHub connection of pipeline " + name + " as it is. " + again
}

// rightWords are GitHub permissions as what they let somebody read.
var rightWords = map[string]string{"actions": "workflow runs", "checks": "checks", "contents": "files", "issues": "issues", "metadata": "repositories", "pull_requests": "pull requests", "statuses": "commit statuses"}

// rights says what GitHub permissions let somebody read.
func rights(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = cmp.Or(rightWords[n], strings.ReplaceAll(n, "_", " "))
	}
	if len(out) < 2 {
		return strings.Join(out, "")
	}
	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// notEligible is a reason a pipeline cannot have tools and what would change that, empty when nothing does.
type notEligible struct {
	reason, do string
	cause      error
}

func (e *notEligible) Error() string {
	out := ErrNotEligible.Error() + ": " + e.reason
	if e.do != "" {
		out += "; " + e.do
	}
	return out
}

func (e *notEligible) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrNotEligible}
	}
	return []error{ErrNotEligible, e.cause}
}

func ineligible(err error) (reason, do string) {
	var e *notEligible
	if errors.As(err, &e) {
		return e.reason, e.do
	}
	return strings.TrimPrefix(err.Error(), ErrNotEligible.Error()+": "), "see what it needs in its Tools tab"
}

// Querier reads one row.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Asked is a tool that could not be used, and how to find out why. Tool is empty for a pipeline's tools as a whole.
type Asked struct {
	Pipeline, Tool string
	// Eligible says why the pipeline with an id cannot have tools. Optional.
	Eligible func(ctx context.Context, id string) error
	// Starting is Runner.Starting. Optional.
	Starting func(ctx context.Context, pipeline string) (on, starting bool, err error)
}

// Explain finds why a tool cannot be used now. It fails when that cannot be read.
func Explain(ctx context.Context, db Querier, a Asked) (*Why, error) {
	w := &Why{Pipeline: a.Pipeline, Tool: a.Tool}
	var (
		id, pluginID string
		served       bool
		tools        []string
		config       map[string]any
	)
	err := db.QueryRow(ctx, `
		SELECT s.id::text, s.plugin_id, s.served_by_id IS NOT NULL, COALESCE(t.tools, '{}'), s.config
		FROM ingestion_schedules s LEFT JOIN pipeline_tools t ON t.schedule_id = s.id WHERE s.name = $1`, a.Pipeline).Scan(&id, &pluginID, &served, &tools, &config)
	if errors.Is(err, pgx.ErrNoRows) {
		w.Cause = CauseMissing
		return w, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading why pipeline %q has no tools: %w", a.Pipeline, err)
	}
	w.ID = id
	if entry, err := plugin.GetRegistry().Get(pluginID); err == nil {
		w.Plugin = safetext.Truncate(safetext.Line(entry.Meta.Name), 60)
	}
	if served {
		w.Cause = CauseAway
		return w, nil
	}
	if a.Eligible != nil {
		if err := a.Eligible(ctx, id); errors.Is(err, ErrNotEligible) {
			w.Cause, w.Err = CauseNotEligible, err
			return w, nil
		} else if err != nil {
			return nil, fmt.Errorf("reading why pipeline %q has no tools: %w", a.Pipeline, err)
		}
	}
	var meta pluginsdk.Meta
	if entry, err := plugin.GetRegistry().Get(pluginID); err == nil {
		meta = entry.Meta
	}
	var on, starting bool
	if a.Starting != nil {
		if on, starting, err = a.Starting(ctx, a.Pipeline); err != nil {
			return nil, fmt.Errorf("reading whether the runner of pipeline %q is starting: %w", a.Pipeline, err)
		}
	}
	switch {
	// Before whether there is such a tool, which would tell someone who may not see the pipeline that it is there
	case len(tools) == 0 && !on:
		w.Cause, w.Reads = CauseOff, titles(meta)
	case a.Tool != "" && len(meta.Tools) > 0 && !slices.ContainsFunc(meta.Tools, func(t pluginsdk.ToolSpec) bool { return t.Name == a.Tool }):
		w.Cause = CauseNoTool
	case a.Tool != "" && !readOnly(meta, a.Tool) && githubconnect.UsesConnection(pluginID, config):
		w.Cause, w.Connection = CauseConnection, &githubconnect.Error{Reason: githubconnect.ReasonOnlyReads}
	case a.Tool != "" && !slices.Contains(tools, a.Tool):
		w.Cause = CauseToolOff
	case starting:
		w.Cause = CauseStarting
	default:
		w.Cause = CauseNotRunning
	}
	return w, nil
}

// titles are what a plugin's tools could read, by the plugin's own titles.
func titles(meta pluginsdk.Meta) []string {
	var out []string
	for _, t := range meta.Tools {
		if title := safetext.Truncate(strings.Join(strings.Fields(t.Title), " "), 60); t.ReadOnly() && title != "" && len(out) < maxNamed {
			out = append(out, title)
		}
	}
	return out
}

// WhyNoQueries is why a pipeline answers no queries, nil when nothing here stands in the way. schedule is nil for one that is not there.
func WhyNoQueries(name string, schedule *runs.Schedule) *Why {
	w := &Why{Pipeline: name}
	if schedule == nil {
		w.Cause = CauseMissing
		return w
	}
	w.ID, w.Plugin, w.Served = schedule.ID, schedule.PluginID, schedule.Served()
	entry, err := plugin.GetRegistry().Get(schedule.PluginID)
	if err == nil && entry.Meta.Name != "" {
		w.Plugin = safetext.Truncate(strings.Join(strings.Fields(entry.Meta.Name), " "), 60)
	}
	switch {
	case err == nil && !entry.Meta.SupportsQuery, err != nil && schedule.PluginAnswersNone:
		w.Cause = CauseNoQueries
	case !schedule.Queryable:
		w.Cause = CauseQueriesOff
	case err != nil && !w.Served:
		w.Cause = CauseNoPlugin
	default:
		return nil
	}
	return w
}
