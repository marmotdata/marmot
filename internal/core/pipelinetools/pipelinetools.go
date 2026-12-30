// Package pipelinetools records which of its plugin's tools and triggers are switched on for each pipeline, for the local runner to serve. Switching one on says only that it may be offered: the local runner's policy decides what it may do and who must approve it.
package pipelinetools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
)

var (
	// ErrNotEligible is wrapped by every reason a pipeline cannot have tools here, which is written for whoever asked.
	ErrNotEligible = errors.New("tools cannot be switched on for this pipeline")
	// ErrPluginUnusable is wrapped beside ErrNotEligible when the reason quotes what the plugin wrote as it failed to start.
	ErrPluginUnusable = errors.New("Marmot could not use it") //nolint:staticcheck // it stands in the middle of a sentence
	// ErrInvalid is wrapped by a tool or trigger the plugin does not have, or parameters it does not take.
	ErrInvalid = errors.New("invalid tools")
)

// ErrNoEvents is why a pipeline that signs in with Marmot's identity cannot watch for events. It is ErrNotEligible too, in words of its own.
var ErrNoEvents error = noEvents{}

type noEvents struct{}

func (noEvents) Error() string {
	return "events cannot be switched on for this pipeline: it signs in with Marmot's own identity, which lasts 5 minutes, and watching needs a sign-in that lasts; use a stored credential to watch for events"
}

func (noEvents) Unwrap() error { return ErrNotEligible }

// ErrNoConnectedEvents and errNoConnectedChanges are why a pipeline that signs in through a connection only reads. Both are ErrNotEligible.
var (
	ErrNoConnectedEvents  error = connectionReads("events cannot be switched on for this pipeline: it signs in through a GitHub connection, which only reads when somebody asks; use an access token to watch for events")
	errNoConnectedChanges error = connectionReads("changes cannot be switched on for this pipeline: it signs in through a GitHub connection, which only reads; use an access token to make changes")
)

type connectionReads string

func (e connectionReads) Error() string { return string(e) }

func (connectionReads) Unwrap() error { return ErrNotEligible }

const (
	minCooldown = time.Minute
	maxCooldown = 24 * time.Hour
	// maxNames is how many names a pipeline may have had while something is on, which the database's trigger also knows.
	maxNames = 20
	// maxRepos is how many repositories one connection covers.
	maxRepos = 500
)

// Trigger is one trigger switched on, with the parameters its plugin takes.
type Trigger struct {
	Params map[string]any `json:"params,omitempty"`
	// Cooldown is how long an event that repeats is held back, such as 30m, from one minute to a day. Empty is 30 minutes.
	Cooldown string `json:"cooldown,omitempty"`
}

// Settings is what is switched on for one pipeline.
type Settings struct {
	ScheduleID string
	Tools      []string
	Triggers   map[string]Trigger
	// Names is every name the pipeline has had since something was first switched on, kept until everything is off again. Rules written for any of them still apply after the pipeline is renamed. The database adds to it as part of each rename.
	Names []string
	// PrivateRepos are the ids of the private repositories somebody chose for tools, for a pipeline that signs in through a GitHub connection.
	PrivateRepos []int64
	UpdatedBy    *string
	UpdatedAt    time.Time
}

// FormerNames is Names without current, the pipeline's name now.
func (s *Settings) FormerNames(current string) []string {
	return slices.DeleteFunc(slices.Clone(s.Names), func(n string) bool { return n == current })
}

// CheckNames fails for a pipeline renamed so often that not every name it had is known, since a rule for one of them could be missed.
func (s *Settings) CheckNames() error {
	if len(s.Names) > maxNames {
		return fmt.Errorf("%w: it has had more than %d names since they were switched on, too many to keep applying the policy's rules for each; switch everything off and on again", ErrNotEligible, maxNames)
	}
	return nil
}

// On reports whether anything is switched on.
func (s *Settings) On() bool { return s != nil && (len(s.Tools) > 0 || len(s.Triggers) > 0) }

// Schedules reads pipelines. Implemented by runs.ScheduleService.
type Schedules interface {
	GetSchedule(ctx context.Context, id string) (*runs.Schedule, error)
	GetScheduleByName(ctx context.Context, name string) (*runs.Schedule, error)
}

// Store keeps the settings.
type Store struct {
	db        *pgxpool.Pool
	schedules Schedules
}

func NewStore(db *pgxpool.Pool, schedules Schedules) *Store {
	return &Store{db: db, schedules: schedules}
}

const columns = `SELECT schedule_id::text, tools, triggers, names, private_repos, updated_by::text, updated_at FROM pipeline_tools`

// Change is one save of what is switched on for a pipeline.
type Change struct {
	ScheduleID string
	// Pipeline is what the pipeline is called as it is saved.
	Pipeline string
	Was, Now *Settings
}

// Record writes down a change inside the transaction that saves it, such as in an audit log. When it fails nothing is switched.
type Record func(ctx context.Context, tx pgx.Tx, c Change) error

// Get returns what is switched on for a pipeline, which is nothing until someone sets it.
func (s *Store) Get(ctx context.Context, scheduleID string) (*Settings, error) {
	return get(ctx, s.db, scheduleID)
}

func get(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, scheduleID string) (*Settings, error) {
	settings, err := scan(q.QueryRow(ctx, columns+` WHERE schedule_id = $1`, scheduleID))
	if errors.Is(err, pgx.ErrNoRows) {
		return &Settings{ScheduleID: scheduleID}, nil
	}
	return settings, err
}

// ListEnabled returns every pipeline with a tool or trigger switched on.
func (s *Store) ListEnabled(ctx context.Context) ([]*Settings, error) {
	rows, err := s.db.Query(ctx, columns+` WHERE cardinality(tools) > 0 OR triggers <> '{}'::jsonb ORDER BY schedule_id`)
	if err != nil {
		return nil, fmt.Errorf("listing pipelines with tools: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Settings, error) { return scan(row) })
}

func scan(row pgx.Row) (*Settings, error) {
	var out Settings
	var triggers []byte
	if err := row.Scan(&out.ScheduleID, &out.Tools, &triggers, &out.Names, &out.PrivateRepos, &out.UpdatedBy, &out.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, fmt.Errorf("reading a pipeline's tools: %w", err)
	}
	if err := json.Unmarshal(triggers, &out.Triggers); err != nil {
		return nil, fmt.Errorf("reading a pipeline's triggers: %w", err)
	}
	return &out, nil
}

// Set replaces what is switched on for a pipeline. Switching everything off is always allowed; anything else needs a pipeline the local runner can serve, and tools and triggers its plugin has. Saves of one pipeline happen one after the other, so each record is given what the one before it left.
func (s *Store) Set(ctx context.Context, scheduleID string, tools []string, triggers map[string]Trigger, updatedBy *string, records ...Record) (*Settings, error) {
	return s.Save(ctx, scheduleID, Selection{Tools: tools, Triggers: triggers}, updatedBy, records...)
}

// SetReads is Set for a switch that says it only lets people read: it refuses to switch on a tool that makes changes, or to switch on or change a trigger.
func (s *Store) SetReads(ctx context.Context, scheduleID string, tools []string, triggers map[string]Trigger, updatedBy *string, records ...Record) (*Settings, error) {
	return s.Save(ctx, scheduleID, Selection{Tools: tools, Triggers: triggers, ReadsOnly: true}, updatedBy, records...)
}

// Selection is everything that is on for a pipeline after a save.
type Selection struct {
	Tools    []string
	Triggers map[string]Trigger
	// PrivateRepos are the ids of the private repositories tools may read, nil to leave them as they are.
	PrivateRepos []int64
	// ReadsOnly refuses to switch on a tool that makes changes, or to switch on or change a trigger.
	ReadsOnly bool
}

// Save is Set for a whole selection.
func (s *Store) Save(ctx context.Context, scheduleID string, sel Selection, updatedBy *string, records ...Record) (*Settings, error) {
	tools, triggers := sel.Tools, sel.Triggers
	repos := slices.Compact(slices.Sorted(slices.Values(sel.PrivateRepos)))
	if len(repos) > maxRepos || (len(repos) > 0 && repos[0] <= 0) {
		return nil, fmt.Errorf("%w: choose at most %d repositories, by the ids GitHub gives them", ErrInvalid, maxRepos)
	}
	if sel.PrivateRepos != nil && repos == nil {
		repos = []int64{}
	}
	schedule, err := s.schedules.GetSchedule(ctx, scheduleID)
	if err != nil {
		return nil, err
	}
	tools = slices.Compact(slices.Sorted(slices.Values(tools)))
	if tools == nil {
		tools = []string{}
	}
	if triggers == nil {
		triggers = map[string]Trigger{}
	}
	var meta pluginsdk.Meta
	if len(tools) > 0 || len(triggers) > 0 {
		if meta, _, err = Eligible(schedule); err != nil {
			return nil, err
		}
		if len(triggers) > 0 {
			if err := CanWatch(schedule); err != nil {
				return nil, err
			}
		}
		if err := check(meta, tools, triggers); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(triggers)
	if err != nil {
		return nil, fmt.Errorf("%w: the triggers' parameters cannot be stored", ErrInvalid)
	}
	c := Change{ScheduleID: scheduleID}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// The pipeline's own row, since there may be nothing of its tools to lock yet. A rename waits too, so the name is right as it is saved.
		err := tx.QueryRow(ctx, `SELECT name FROM ingestion_schedules WHERE id = $1 FOR NO KEY UPDATE`, scheduleID).Scan(&c.Pipeline)
		if errors.Is(err, pgx.ErrNoRows) {
			return runs.ErrScheduleNotFound
		}
		if err != nil {
			return fmt.Errorf("locking the pipeline: %w", err)
		}
		if c.Was, err = get(ctx, tx, scheduleID); err != nil {
			return err
		}
		if len(tools) > 0 && githubconnect.UsesConnection(schedule.PluginID, schedule.Config) {
			// One that was on before the pipeline was connected may be sent back, though it stays unused
			if addsOnlyReads(meta, c.Was, tools, nil) != nil {
				return errNoConnectedChanges
			}
		}
		if sel.ReadsOnly {
			if err := addsOnlyReads(meta, c.Was, tools, triggers); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO pipeline_tools AS was (schedule_id, tools, triggers, updated_by, private_repos, names, updated_at)
			SELECT id, $2, $3, $4, COALESCE($5, '{}'::bigint[]), ARRAY[name::text], clock_timestamp() FROM ingestion_schedules WHERE id = $1
			ON CONFLICT (schedule_id) DO UPDATE SET
				names = CASE WHEN cardinality(was.tools) > 0 OR was.triggers <> '{}'::jsonb THEN was.names ELSE EXCLUDED.names END,
				tools = EXCLUDED.tools, triggers = EXCLUDED.triggers, private_repos = COALESCE($5, was.private_repos), updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
			scheduleID, tools, data, updatedBy, repos); err != nil {
			return fmt.Errorf("saving a pipeline's tools: %w", err)
		}
		if c.Now, err = get(ctx, tx, scheduleID); err != nil {
			return err
		}
		for _, record := range records {
			if err := record(ctx, tx, c); err != nil {
				return fmt.Errorf("recording who switched a pipeline's tools: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return c.Now, nil
}

// addsOnlyReads fails when tools or triggers have anything that was not on before, but for tools that only read.
func addsOnlyReads(meta pluginsdk.Meta, was *Settings, tools []string, triggers map[string]Trigger) error {
	for _, name := range tools {
		if !readOnly(meta, name) && !slices.Contains(was.Tools, name) {
			return fmt.Errorf("%w: %q makes changes, and this may switch on only tools that read", ErrInvalid, name)
		}
	}
	for name, trigger := range triggers {
		before, on := was.Triggers[name]
		if !on || !sameTrigger(before, trigger) {
			return fmt.Errorf("%w: this may switch on only tools that read, and not trigger %q or its settings", ErrInvalid, name)
		}
	}
	return nil
}

// sameTrigger compares settings as they are stored, so an empty list of parameters is the same as none.
func sameTrigger(a, b Trigger) bool {
	was, err := json.Marshal(a)
	now, nerr := json.Marshal(b)
	return err == nil && nerr == nil && string(was) == string(now)
}

func check(meta pluginsdk.Meta, tools []string, triggers map[string]Trigger) error {
	for _, name := range tools {
		if !slices.ContainsFunc(meta.Tools, func(t pluginsdk.ToolSpec) bool { return t.Name == name }) {
			return fmt.Errorf("%w: %s has no tool called %q", ErrInvalid, meta.Name, name)
		}
	}
	for name, trigger := range triggers {
		i := slices.IndexFunc(meta.Triggers, func(t pluginsdk.TriggerSpec) bool { return t.Name == name })
		if i < 0 {
			return fmt.Errorf("%w: %s has no trigger called %q", ErrInvalid, meta.Name, name)
		}
		if err := pluginsdk.ValidateTriggerParams(meta.Triggers[i], trigger.Params); err != nil {
			return fmt.Errorf("%w: trigger %q: %v", ErrInvalid, name, err)
		}
		if _, err := trigger.CooldownDuration(); err != nil {
			return fmt.Errorf("%w: trigger %q: %v", ErrInvalid, name, err)
		}
	}
	return nil
}

// CooldownDuration is Cooldown parsed, zero when it is unset.
func (t Trigger) CooldownDuration() (time.Duration, error) {
	if t.Cooldown == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(t.Cooldown)
	if err != nil || d < minCooldown || d > maxCooldown {
		return 0, fmt.Errorf("cooldown must be a time such as 30m, from %s to %s", "1m", "24h")
	}
	return d, nil
}

// identityAudience is who a pipeline's tokens of Marmot's own identity are for, empty for one that signs in another way. It fails for a pipeline that asks for them and names nobody they can be for. It works on a copy, since finding out writes to the config.
func identityAudience(schedule *runs.Schedule) (string, error) {
	if schedule.Config == nil {
		return "", nil
	}
	return plugin.BindIdentityAudience(schedule.PluginID, maps.Clone(schedule.Config))
}

// otherSignIn names a setting that belongs only to another way to sign in than the identity of Marmot's own a config asks for, empty when there is none. A plugin that sends its system the token refuses the two together, in a run as in a tool call. A cloud's sign-in has an order of its own and is left to it.
func otherSignIn(methods []pluginsdk.SignInMethod, config map[string]any) string {
	if !pluginsdk.Federated(config) {
		return ""
	}
	var ours, others []string
	for _, m := range methods {
		switch {
		case m.Identity != pluginsdk.SignInIdentityMarmot || m.Federation == nil:
			others = append(others, m.Fields...)
		case m.Federation.Kind == pluginsdk.FederationCloudSTS:
			return ""
		default:
			ours = append(append(ours, m.Fields...), m.Federation.AudienceFrom)
		}
	}
	if len(ours) == 0 {
		return ""
	}
	for _, path := range others {
		if v, _ := pluginsdk.SettingAt(config, path).(string); strings.TrimSpace(v) != "" && !slices.Contains(ours, path) {
			return path
		}
	}
	return ""
}

// SignsInWithMarmot reports whether a pipeline signs in with Marmot's own identity.
func SignsInWithMarmot(schedule *runs.Schedule) bool {
	audience, err := identityAudience(schedule)
	return err == nil && audience != ""
}

// OnlyReads leaves out the tools that make changes.
func OnlyReads(meta pluginsdk.Meta, tools []string) []string {
	return slices.DeleteFunc(slices.Clone(tools), func(name string) bool { return !readOnly(meta, name) })
}

func readOnly(meta pluginsdk.Meta, tool string) bool {
	return slices.ContainsFunc(meta.Tools, func(t pluginsdk.ToolSpec) bool { return t.Name == tool && t.ReadOnly() })
}

// CanChange returns why no tool that makes changes runs for a pipeline, nil when nothing about the pipeline stands in the way.
func CanChange(schedule *runs.Schedule) error {
	if !schedule.Served() && githubconnect.UsesConnection(schedule.PluginID, schedule.Config) {
		return errNoConnectedChanges
	}
	return nil
}

// CanWatch returns ErrNoEvents for a pipeline that signs in with Marmot's own identity and ErrNoConnectedEvents for one that does through a connection, whose tokens are each for one call.
func CanWatch(schedule *runs.Schedule) error {
	if githubconnect.UsesConnection(schedule.PluginID, schedule.Config) {
		return ErrNoConnectedEvents
	}
	if audience, err := identityAudience(schedule); err != nil || audience != "" {
		return ErrNoEvents
	}
	return nil
}

// EligibleConfig says why a pipeline with this plugin and these settings could not have tools, before there is one. It is nil when it could.
func EligibleConfig(pluginID string, config map[string]any) error {
	_, _, err := Eligible(&runs.Schedule{PluginID: pluginID, Config: config})
	return err
}

// Eligible returns the plugin a pipeline's tools would run on, or why the local runner cannot serve the pipeline. It is checked when tools are switched on and again before each start, since a pipeline or its plugin can change in between.
func Eligible(schedule *runs.Schedule) (pluginsdk.Meta, plugin.Binary, error) {
	refuse := func(reason, do string) (pluginsdk.Meta, plugin.Binary, error) {
		return pluginsdk.Meta{}, plugin.Binary{}, &notEligible{reason: reason, do: do}
	}
	switch {
	case schedule.Served():
		return refuse("a runner of your own serves it, and that runner's policy file says which tools are on", "")
	case plugin.IsCommunityID(schedule.PluginID):
		return refuse("the tools of community plugins do not run on the local runner", "")
	}
	if _, err := identityAudience(schedule); err != nil {
		// The error can quote an address with a password in it
		return refuse("it signs in with Marmot's own identity, and its settings do not say which system the token is for", "check the address it connects to")
	}
	entry, err := plugin.GetRegistry().Get(schedule.PluginID)
	if err != nil {
		if why := plugin.GetRegistry().Refused(schedule.PluginID); why != nil {
			return pluginsdk.Meta{}, plugin.Binary{}, &notEligible{reason: fmt.Sprintf("its plugin %s is installed and %s: %s", schedule.PluginID, ErrPluginUnusable, plugin.FileNames(why.Error())), do: "put that right on the server", cause: ErrPluginUnusable}
		}
		return refuse(fmt.Sprintf("its plugin %s is not installed", schedule.PluginID), "install it in Settings > Plugins")
	}
	if !entry.Meta.SupportsTools && !entry.Meta.SupportsTriggers {
		return refuse(fmt.Sprintf("its plugin %s has no tools", schedule.PluginID), "")
	}
	if other := otherSignIn(entry.Meta.SignIn, schedule.Config); other != "" {
		return refuse(fmt.Sprintf("it signs in with Marmot's own identity and has a setting of another sign-in, %s, which its plugin refuses for runs too", other), "remove one of the two")
	}
	external, ok := entry.Source.(interface{ Binary() plugin.Binary })
	if !ok {
		return refuse(fmt.Sprintf("its plugin %s cannot run outside the server", schedule.PluginID), "")
	}
	return entry.Meta, external.Binary(), nil
}

// ReadGap is what the settings of a pipeline Marmot runs itself lack for a tool to read anything, empty when nothing does.
func ReadGap(schedule *runs.Schedule, tool string) plugin.ReadGap {
	entry, err := plugin.GetRegistry().Get(schedule.PluginID)
	if err != nil || schedule.Served() {
		return plugin.ReadGap{}
	}
	return plugin.ReadGapOf(schedule.PluginID, tool, schedule.Config, entry.Meta.ConfigSpec)
}

// ToolOn reports whether a tool may be asked for on the pipeline that has a name. For one a runner outside Marmot serves the answer is always yes, since that runner's own policy file says which tools are on and its report leaves out the rest. Otherwise someone must have switched the tool on, and the local runner must still be able to serve the pipeline.
func (s *Store) ToolOn(ctx context.Context, pipeline, tool string) (bool, error) {
	schedule, err := s.schedules.GetScheduleByName(ctx, pipeline)
	if errors.Is(err, runs.ErrScheduleNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if schedule.Served() {
		return true, nil
	}
	settings, err := s.Get(ctx, schedule.ID)
	if err != nil || !slices.Contains(settings.Tools, tool) {
		return false, err
	}
	if settings.CheckNames() != nil {
		return false, nil
	}
	meta, _, err := Eligible(schedule)
	if err != nil {
		return false, nil //nolint:nilerr // a pipeline that cannot be served has nothing on
	}
	return CanChange(schedule) == nil || readOnly(meta, tool), nil
}
