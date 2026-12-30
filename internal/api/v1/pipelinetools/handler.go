// Package pipelinetools serves which of its plugin's tools and triggers each pipeline has switched on, and what the local runner that runs them is doing.
package pipelinetools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/marmotdata/marmot/pkg/config"
)

// maxBody bounds what is switched on for one pipeline. A trigger's parameters can hold long text.
const maxBody = 256 << 10

// EventChanged is the entry in the action log of someone switching a pipeline's tools or triggers.
const EventChanged = "pipeline_tools_changed"

// Hub says what the runner of a pipeline serves now.
type Hub interface {
	ServedTools(ctx context.Context, source string) (*pluginserve.ServedTools, bool, error)
}

// Runner is the server's local runner.
type Runner interface {
	State() localrunner.State
	Tools() *core.Store
	Repositories(ctx context.Context, schedule *runs.Schedule) ([]githubconnect.ToolRepository, error)
	ConnectionRepositories(ctx context.Context, config map[string]any) ([]githubconnect.ToolRepository, error)
	ConnectionProblems(ctx context.Context, schedule *runs.Schedule, settings *core.Settings, found []githubconnect.ToolRepository) []*core.Why
}

// Handler serves /api/v1/pipeline-tools and /api/v1/local-runner.
type Handler struct {
	runner      Runner
	hub         Hub
	schedules   *runs.ScheduleService
	userService user.Service
	authService auth.Service
	config      *config.Config
}

// NewHandler serves what is switched on through runner. hub may be nil, and then no runner is ever connected.
func NewHandler(runner Runner, hub Hub, schedules *runs.ScheduleService, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{runner: runner, hub: hub, schedules: schedules, userService: userService, authService: authService, config: cfg}
}

// Routes lists the endpoints. A pipeline's tools belong to the pipeline as much as to tools, so both are asked for.
func (h *Handler) Routes() []common.Route {
	route := func(method, path string, handler http.HandlerFunc, needs ...[2]string) common.Route {
		mw := []func(http.HandlerFunc) http.HandlerFunc{common.WithAuth(h.userService, h.authService, h.config)}
		for _, n := range needs {
			mw = append(mw, common.RequirePermission(h.userService, n[0], n[1]))
		}
		return common.Route{Path: path, Method: method, Handler: handler, Middleware: mw}
	}
	use, view := [2]string{"tool", "use"}, [2]string{"ingestion", "view"}
	manage := [2]string{"tool", "manage"}
	return []common.Route{
		route(http.MethodGet, "/api/v1/pipeline-tools", h.list, use, view),
		route(http.MethodGet, "/api/v1/pipeline-tools/{pipeline}", h.get, use, view),
		route(http.MethodPut, "/api/v1/pipeline-tools/{pipeline}", h.set, manage, [2]string{"ingestion", "manage"}),
		route(http.MethodPost, "/api/v1/pipeline-tools/check", h.check, [2]string{"ingestion", "manage"}),
		route(http.MethodGet, "/api/v1/pipeline-tools/{pipeline}/repositories", h.repositories, manage, [2]string{"ingestion", "manage"}),
		route(http.MethodPost, "/api/v1/pipeline-tools/repositories", h.connectionRepositories, manage, [2]string{"ingestion", "manage"}),
		route(http.MethodGet, "/api/v1/local-runner", h.localRunner, manage),
	}
}

// PipelineTools is what a pipeline's plugin can do, what of it is switched on and what the person asking may switch. Switching off stays possible for a pipeline that can no longer have tools.
type PipelineTools struct {
	PipelineID string `json:"pipeline_id"`
	Pipeline   string `json:"pipeline"`
	PluginID   string `json:"plugin_id"`
	// Runner is local when Marmot runs the tools itself and own when a runner of someone's own serves the pipeline, whose policy file says which tools are on.
	Runner string `json:"runner" enums:"local,own"`
	// Connected is whether the runner that has the pipeline is connected now.
	Connected    bool          `json:"connected"`
	Tools        []Tool        `json:"tools"`
	Triggers     []Trigger     `json:"triggers"`
	CanSwitchOn  common.Option `json:"can_switch_on"`
	CanSwitchOff common.Option `json:"can_switch_off"`
	// SecretLists are the paths of the settings a tool that is on and changes things goes by. Changing one also widens what can be changed, so the pipeline's password or token has to be entered again with it.
	SecretLists []string `json:"secret_lists,omitempty"`
	// FreeLists are the paths of the settings whoever asks may change without entering the pipeline's password or token again.
	FreeLists []string `json:"free_lists,omitempty"`
	// Connection is whether the pipeline signs in through a GitHub connection. Its tools then only read, and private repositories are chosen for them one by one.
	Connection bool `json:"connection,omitempty"`
	// UpdatedBy is the username of whoever last switched something. It is empty when a service account did, which the action log names.
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
} // @name PipelineTools

// Tool is one tool of a pipeline's plugin.
type Tool struct {
	Name          string   `json:"name"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Targets       []string `json:"targets"`
	ReadOnly      bool     `json:"read_only"`
	Risk          int      `json:"risk"`
	Reversibility string   `json:"reversibility" enums:"reversible,self_healing,irreversible,read_only"`
	// AlwaysAsks is set for a tool no policy can let run without approval.
	AlwaysAsks bool `json:"always_asks"`
	// Inverse is the tool that undoes this one, by name. Undoing needs that one switched on too.
	Inverse string                `json:"inverse,omitempty"`
	Params  []pluginsdk.ToolParam `json:"params"`
	On      bool                  `json:"on"`
	// Serving is whether the runner takes it now. A tool that is on and stays unserved while connected is one the runner's policy refuses.
	Serving bool `json:"serving"`
	// Approvals is how many people the runner's policy asks for, once it serves the tool. A destructive one takes two, or one admin where nobody else may approve it.
	Approvals *int `json:"approvals,omitempty"`
	// EmptyList is the label of the list in the pipeline's settings that has to have an entry before a read sees anything. Absent when it does, or when there is no such list.
	EmptyList string `json:"empty_list,omitempty"`
	// OffSetting is the label of the setting that has to be on before a read sees anything. Absent when it is on, or when there is no such setting.
	OffSetting string `json:"off_setting,omitempty"`
	// Problem is why it cannot be switched on for this pipeline while others can.
	Problem string `json:"problem,omitempty"`
} // @name PipelineTool

// Trigger is one kind of event a pipeline's plugin can watch for.
type Trigger struct {
	Name        string                `json:"name"`
	Title       string                `json:"title"`
	Description string                `json:"description"`
	Targets     []string              `json:"targets"`
	Params      []pluginsdk.ToolParam `json:"params"`
	Conditions  []string              `json:"conditions,omitempty"`
	On          bool                  `json:"on"`
	// Settings are what it was switched on with, shown to those who may manage pipelines.
	Settings *TriggerSettings `json:"settings,omitempty"`
	// Problem is why it cannot be switched on, or why it is on and does not manage to watch. The latter is shown to those who may manage pipelines, and with several servers only the one that runs the tools knows.
	Problem string `json:"problem,omitempty"`
} // @name PipelineTrigger

// TriggerSettings are what a trigger is switched on with.
type TriggerSettings struct {
	Params map[string]any `json:"params,omitempty"`
	// Cooldown is how long an event that repeats is held back, such as 30m, from one minute to a day. Empty is 30 minutes.
	Cooldown string `json:"cooldown,omitempty"`
} // @name PipelineTriggerSettings

// PipelineToolsList is a page of pipelines with their tools.
type PipelineToolsList struct {
	Pipelines []*PipelineTools `json:"pipelines"`
	Total     int              `json:"total"`
	Limit     int              `json:"limit"`
	Offset    int              `json:"offset"`
} // @name PipelineToolsList

// SetRequest is everything that is on afterwards. Both fields are needed, since whatever is left out is switched off.
type SetRequest struct {
	// Tools are the names of the tools that are on.
	Tools *[]string `json:"tools" binding:"required"`
	// Triggers are the triggers that are on, by name.
	Triggers *map[string]TriggerSettings `json:"triggers" binding:"required"`
	// ReadsOnly refuses the request when it would switch on a tool that makes changes, or switch on or change a trigger. What is on already may be sent back.
	ReadsOnly bool `json:"reads_only,omitempty"`
	// PrivateRepositories are the ids of the private repositories tools may read, for a pipeline that signs in through a GitHub connection. Left out, they stay as they are.
	PrivateRepositories *[]int64 `json:"private_repositories,omitempty"`
} // @name SetPipelineToolsRequest

// CheckRequest is a pipeline nobody has saved yet.
type CheckRequest struct {
	PluginID string `json:"plugin_id" binding:"required"`
	// Config is the plugin's settings. Which secrets are filled in is all that counts of them, so send any other text in place of each.
	Config map[string]any `json:"config"`
} // @name CheckPipelineToolsRequest

// Repositories are what the tools of a pipeline that signs in through a GitHub connection could read.
type Repositories struct {
	Repositories []Repository `json:"repositories"`
	// CanRead says why tools can read nothing through the connection, when they cannot.
	CanRead common.Option `json:"can_read"`
	// Problems are what keeps tools that are on from reading some of what they should.
	Problems []RepositoryProblem `json:"problems,omitempty"`
} // @name PipelineToolRepositories

// RepositoryProblem is one thing in the way of the tools that are on, and the page where the person asking can put it right.
type RepositoryProblem struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
	Path   string `json:"path,omitempty"`
	Label  string `json:"label,omitempty"`
} // @name PipelineToolRepositoryProblem

// Repository is one repository of a connection. Tools read a private one only once it is chosen, and a public one without.
type Repository struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Private bool   `json:"private"`
	Chosen  bool   `json:"chosen"`
} // @name PipelineToolRepository

// RepositoriesRequest is a GitHub connection of a pipeline nobody has saved yet.
type RepositoriesRequest struct {
	Connection string `json:"connection" binding:"required"`
} // @name PipelineToolRepositoriesRequest

// list returns the pipelines with their tools
// @Summary List pipelines' tools
// @Description List pipelines by name, each with what its plugin's tools and triggers do, their risk, which are switched on and whether the person asking may switch them. A pipeline that cannot have tools says why in can_switch_on.
// @Tags pipeline-tools
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param search query string false "Only pipelines with this in their name or plugin"
// @Param limit query int false "At most this many, up to 100" default(25)
// @Param offset query int false "Skip this many" default(0)
// @Success 200 {object} PipelineToolsList
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID listPipelineTools
// @Router /api/v1/pipeline-tools [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	if !ready(w) {
		return
	}
	q := r.URL.Query()
	limit, offset := common.ParseLimit(q.Get("limit"), 25, 100), common.ParseOffset(q.Get("offset"))
	schedules, total, err := h.schedules.SearchSchedules(r.Context(), runs.ScheduleFilter{Search: q.Get("search"), Limit: limit, Offset: offset})
	if err != nil {
		fail(w, r, err)
		return
	}
	enabled, err := h.runner.Tools().ListEnabled(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	on := map[string]*core.Settings{}
	for _, s := range enabled {
		on[s.ScheduleID] = s
	}
	out := PipelineToolsList{Pipelines: make([]*PipelineTools, 0, len(schedules)), Total: total, Limit: limit, Offset: offset}
	names := map[string]string{}
	for _, s := range schedules {
		settings := on[s.ID]
		if settings == nil {
			settings = &core.Settings{ScheduleID: s.ID}
		}
		out.Pipelines = append(out.Pipelines, h.describe(r, s, settings, names))
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// get returns one pipeline's tools
// @Summary Get a pipeline's tools
// @Description Get what a pipeline's plugin's tools and triggers do, their risk, which are switched on and whether the person asking may switch them.
// @Tags pipeline-tools
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param pipeline path string true "Pipeline ID"
// @Success 200 {object} PipelineTools
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID getPipelineTools
// @Router /api/v1/pipeline-tools/{pipeline} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	if !ready(w) {
		return
	}
	schedule, settings, ok := h.read(w, r)
	if ok {
		common.RespondJSON(w, http.StatusOK, h.describe(r, schedule, settings, map[string]string{}))
	}
}

// read returns the pipeline a request names and what is on for it, or answers the request.
func (h *Handler) read(w http.ResponseWriter, r *http.Request) (*runs.Schedule, *core.Settings, bool) {
	id := r.PathValue("pipeline")
	if uuid.Validate(id) != nil {
		fail(w, r, runs.ErrScheduleNotFound)
		return nil, nil, false
	}
	schedule, err := h.schedules.GetSchedule(r.Context(), id)
	if err != nil {
		fail(w, r, err)
		return nil, nil, false
	}
	settings, err := h.runner.Tools().Get(r.Context(), schedule.ID)
	if err != nil {
		fail(w, r, err)
		return nil, nil, false
	}
	return schedule, settings, true
}

// set switches a pipeline's tools
// @Summary Switch a pipeline's tools
// @Description Set which of its plugin's tools and triggers are on for a pipeline. What is left out is switched off. A tool that is on can be asked for: the runner's policy decides what it may do and who approves it. Within ten seconds the runner follows. The action log records who switched what, and nothing is switched when it cannot.
// @Tags pipeline-tools
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param pipeline path string true "Pipeline ID"
// @Param tools body SetRequest true "Everything that is on afterwards"
// @Success 200 {object} PipelineTools
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID setPipelineTools
// @Router /api/v1/pipeline-tools/{pipeline} [put]
func (h *Handler) set(w http.ResponseWriter, r *http.Request) {
	// The assistant asks for tools, so it never widens what it may ask for.
	if origin.IsAssistant(r.Context()) {
		common.RespondCoded(w, http.StatusForbidden, "not_allowed", "The assistant cannot switch tools on or off")
		return
	}
	var req SetRequest
	if !common.DecodeStrict(w, r, maxBody, &req, false) {
		return
	}
	if req.Tools == nil || req.Triggers == nil {
		common.RespondCoded(w, http.StatusBadRequest, "invalid", "tools and triggers are both needed: what is left out is switched off")
		return
	}
	if !ready(w) {
		return
	}
	schedule, _, ok := h.read(w, r)
	if !ok {
		return
	}
	by, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondCoded(w, http.StatusForbidden, "not_allowed", "Nobody is behind the request")
		return
	}
	triggers := make(map[string]core.Trigger, len(*req.Triggers))
	for name, t := range *req.Triggers {
		triggers[name] = core.Trigger(t)
	}
	sel := core.Selection{Tools: *req.Tools, Triggers: triggers, ReadsOnly: req.ReadsOnly}
	if req.PrivateRepositories != nil {
		sel.PrivateRepos = append([]int64{}, *req.PrivateRepositories...)
	}
	now, err := h.runner.Tools().Save(r.Context(), schedule.ID, sel, common.CreatedBy(r.Context()), recordBy(by))
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, h.describe(r, schedule, now, map[string]string{}))
}

// check says whether a pipeline could have tools before it is saved
// @Summary Check whether a new pipeline can have tools
// @Description Say whether the person asking could switch on tools for a pipeline with these settings, and why not. Nothing is started or stored.
// @Tags pipeline-tools
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param pipeline body CheckRequest true "The plugin and its settings"
// @Success 200 {object} common.Option
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 503 {object} common.CodedError
// @ID checkPipelineTools
// @Router /api/v1/pipeline-tools/check [post]
func (h *Handler) check(w http.ResponseWriter, r *http.Request) {
	var req CheckRequest
	if !common.DecodeStrict(w, r, maxBody, &req, false) {
		return
	}
	if req.PluginID == "" {
		common.RespondCoded(w, http.StatusBadRequest, "invalid", "plugin_id is needed")
		return
	}
	if !ready(w) {
		return
	}
	common.RespondJSON(w, http.StatusOK, canSwitchOn(r, core.EligibleConfig(req.PluginID, req.Config)))
}

// repositories lists what a pipeline's tools could read through its GitHub connection
// @Summary List a pipeline's GitHub repositories
// @Description List the repositories a pipeline's GitHub connection covers, and which of the private ones were chosen for its tools. When tools can read nothing through the connection, can_read says why, and problems says what keeps the tools that are on from reading some of it.
// @Tags pipeline-tools
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param pipeline path string true "Pipeline ID"
// @Success 200 {object} Repositories
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 503 {object} common.CodedError
// @ID listPipelineToolRepositories
// @Router /api/v1/pipeline-tools/{pipeline}/repositories [get]
func (h *Handler) repositories(w http.ResponseWriter, r *http.Request) {
	if !ready(w) {
		return
	}
	schedule, settings, ok := h.read(w, r)
	if !ok {
		return
	}
	found, err := h.runner.Repositories(r.Context(), schedule)
	var problems []RepositoryProblem
	if err == nil {
		by, _ := common.PrincipalFromContext(r.Context())
		for _, why := range h.runner.ConnectionProblems(r.Context(), schedule, settings, found) {
			why = why.For(by)
			path, label := why.Page()
			problems = append(problems, RepositoryProblem{Code: string(why.Connection.Reason), Reason: why.Error(), Path: path, Label: label})
		}
	}
	h.answerRepositories(w, r, found, settings.PrivateRepos, problems, err)
}

// connectionRepositories lists what tools could read through a GitHub connection before its pipeline is saved
// @Summary List a new GitHub connection's repositories
// @Description List the repositories a GitHub connection covers, before the pipeline that will hold it is saved. Nothing is stored.
// @Tags pipeline-tools
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param connection body RepositoriesRequest true "The connection"
// @Success 200 {object} Repositories
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listConnectionRepositories
// @Router /api/v1/pipeline-tools/repositories [post]
func (h *Handler) connectionRepositories(w http.ResponseWriter, r *http.Request) {
	var req RepositoriesRequest
	if !common.DecodeStrict(w, r, maxBody, &req, false) {
		return
	}
	found, err := h.runner.ConnectionRepositories(r.Context(), map[string]any{githubconnect.ConnectionKey: req.Connection})
	h.answerRepositories(w, r, found, nil, nil, err)
}

func (h *Handler) answerRepositories(w http.ResponseWriter, r *http.Request, found []githubconnect.ToolRepository, chosen []int64, problems []RepositoryProblem, err error) {
	out := Repositories{Repositories: []Repository{}, CanRead: common.Option{Allowed: true}, Problems: problems}
	var refused *githubconnect.Error
	switch {
	case errors.As(err, &refused):
		code := string(refused.Reason)
		if code == "" {
			code = "no_answer"
		}
		out.CanRead = common.Option{Code: code, Reason: common.Sentence(refused.Message)}
	case errors.Is(err, githubconnect.ErrNotAvailable):
		common.RespondCoded(w, http.StatusConflict, "no_connection", "This pipeline does not sign in through a GitHub connection")
		return
	case err != nil:
		fail(w, r, err)
		return
	}
	for _, f := range found {
		out.Repositories = append(out.Repositories, Repository{ID: f.ID, Name: line(f.Name, 200), Private: f.Private, Chosen: f.Private && slices.Contains(chosen, f.ID)})
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// recordBy adds to the action log that by switched a pipeline's tools. A trigger's settings may hold anything, so only its name is kept.
func recordBy(by auth.Principal) core.Record {
	names := func(s *core.Settings) []string { return append([]string{}, slices.Sorted(maps.Keys(s.Triggers))...) }
	tools := func(s *core.Settings) []string { return append([]string{}, s.Tools...) }
	return func(ctx context.Context, tx pgx.Tx, c core.Change) error {
		detail := map[string]any{
			"pipeline_id": c.ScheduleID, "source": c.Pipeline, "tools": tools(c.Now), "triggers": names(c.Now), "tools_before": tools(c.Was), "triggers_before": names(c.Was),
		}
		if !slices.Equal(c.Was.PrivateRepos, c.Now.PrivateRepos) {
			detail["private_repositories"], detail["private_repositories_before"] = append([]int64{}, c.Now.PrivateRepos...), append([]int64{}, c.Was.PrivateRepos...)
		}
		return actions.Append(ctx, tx, time.Now(), actions.Entry{Kind: EventChanged, Actor: by.AuditSubject(), Detail: detail})
	}
}

// describe puts together what a plugin can do, what is on and what its runner says. names keeps the usernames already looked up.
func (h *Handler) describe(r *http.Request, schedule *runs.Schedule, settings *core.Settings, names map[string]string) *PipelineTools {
	out := &PipelineTools{PipelineID: schedule.ID, Pipeline: schedule.Name, PluginID: schedule.PluginID, Runner: "local", Tools: []Tool{}, Triggers: []Trigger{}}
	var served *pluginserve.ServedTools
	if h.hub != nil && (schedule.Served() || settings.On()) {
		report, connected, err := h.hub.ServedTools(r.Context(), schedule.Name)
		switch {
		case err == nil:
			served, out.Connected = report, connected
		case errors.Is(err, pluginserve.ErrNoToolsAllowed):
			out.Connected = true
		case !errors.Is(err, pluginserve.ErrNotConnected):
			log.Warn().Err(err).Str("pipeline", schedule.Name).Msg("Could not read the tools a runner serves")
		}
	}

	var specs []pluginsdk.ToolSpec
	var triggers []pluginsdk.TriggerSpec
	onTool := func(name string) bool { return slices.Contains(settings.Tools, name) }
	onTrigger := func(name string) (core.Trigger, bool) { t, ok := settings.Triggers[name]; return t, ok }
	policy := func(string) *pluginserve.ToolSummary { return nil }
	if served != nil && served.Policy.ToolsAllowed {
		policy = func(name string) *pluginserve.ToolSummary {
			if i := slices.IndexFunc(served.Policy.Tools, func(t pluginserve.ToolSummary) bool { return t.Name == name }); i >= 0 {
				return &served.Policy.Tools[i]
			}
			return nil
		}
	}
	if schedule.Served() {
		out.Runner = "own"
		if served != nil {
			specs, triggers = served.Manifest, served.Triggers
			onTool = func(name string) bool { return policy(name) != nil }
			onTrigger = func(name string) (core.Trigger, bool) {
				i := slices.IndexFunc(served.Policy.Triggers, func(t pluginserve.TriggerSummary) bool { return t.Name == name })
				if i < 0 {
					return core.Trigger{}, false
				}
				return core.Trigger{Params: served.Policy.Triggers[i].Params, Cooldown: served.Policy.Triggers[i].Cooldown}, true
			}
		}
	} else if entry, err := plugin.GetRegistry().Get(schedule.PluginID); err == nil {
		specs, triggers = entry.Meta.Tools, entry.Meta.Triggers
		out.SecretLists = plugin.SecretToolLists(schedule.PluginID, settings.Tools, specs)
		if common.HasPermission(r.Context(), "tool", "manage") {
			out.FreeLists = plugin.ToolListSettings(schedule.PluginID, settings.Tools, specs)
		}
	}

	var unchangeable string
	if err := core.CanChange(schedule); err != nil {
		out.Connection, unchangeable = true, common.Sentence(err.Error())
	}
	for _, spec := range specs {
		t := Tool{
			Name: spec.Name, Title: line(spec.Title, 200), Description: text(spec.Description), Targets: kinds(spec.Targets), ReadOnly: spec.ReadOnly(), Risk: int(spec.Risk),
			Reversibility: string(spec.Reversibility), Params: params(spec.Params), On: onTool(spec.Name), Inverse: spec.Inverse,
			AlwaysAsks: !spec.ReadOnly() && (spec.Risk != pluginsdk.RiskBounded || spec.Reversibility != pluginsdk.ReversibilityReversible),
		}
		if p := policy(spec.Name); p != nil {
			t.Serving = out.Connected && t.On
			t.Approvals = &p.Approvals
		}
		if t.ReadOnly {
			gap := core.ReadGap(schedule, spec.Name)
			t.EmptyList, t.OffSetting = line(gap.List, 200), line(gap.Switch, 200)
		} else {
			t.Problem = unchangeable
		}
		out.Tools = append(out.Tools, t)
	}
	manager := common.CanManageIngestion(r)
	watches := h.runner.State().Watches
	var unwatchable string
	if !schedule.Served() {
		if err := core.CanWatch(schedule); err != nil {
			unwatchable = common.Sentence(err.Error())
		}
	}
	for _, spec := range triggers {
		t := Trigger{Name: spec.Name, Title: line(spec.Title, 200), Description: text(spec.Description), Targets: kinds(spec.Targets), Params: params(spec.Params), Conditions: spec.Conditions, Problem: unwatchable}
		var set core.Trigger
		if set, t.On = onTrigger(spec.Name); t.On && manager {
			settings := TriggerSettings(set)
			t.Settings = &settings
			if i := slices.IndexFunc(watches, func(p localrunner.WatchProblem) bool { return p.Pipeline == schedule.Name && p.Trigger == spec.Name }); i >= 0 {
				t.Problem = text(common.Sentence(withoutPaths(watches[i].Message)))
			}
		}
		out.Triggers = append(out.Triggers, t)
	}

	out.CanSwitchOn, out.CanSwitchOff = switches(r, schedule, settings)
	if !settings.UpdatedAt.IsZero() {
		at := settings.UpdatedAt.UTC()
		out.UpdatedAt = &at
	}
	if settings.UpdatedBy != nil {
		out.UpdatedBy = h.username(r.Context(), *settings.UpdatedBy, names)
	}
	return out
}

// switches says whether whoever sent r may switch a pipeline's tools on and off.
func switches(r *http.Request, schedule *runs.Schedule, settings *core.Settings) (on, off common.Option) {
	_, _, err := core.Eligible(schedule)
	if on = canSwitchOn(r, err); on.Code == "not_allowed" {
		return on, on
	}
	off = common.Option{Allowed: true}
	if !settings.On() {
		off = common.Option{Code: "nothing_on", Reason: "Nothing is switched on here"}
	}
	return on, off
}

// canSwitchOn says whether whoever sent r may switch tools on, where ineligible is why the pipeline can't have any.
func canSwitchOn(r *http.Request, ineligible error) common.Option {
	if !common.HasPermission(r.Context(), "tool", "manage") || !common.HasPermission(r.Context(), "ingestion", "manage") {
		return common.Option{Code: "not_allowed", Reason: "Only someone who may manage both tools and pipelines can switch these"}
	}
	if ineligible != nil {
		return common.Option{Code: "not_eligible", Reason: common.Sentence(ineligible.Error())}
	}
	return common.Option{Allowed: true}
}

func (h *Handler) username(ctx context.Context, id string, names map[string]string) string {
	name, ok := names[id]
	if !ok {
		if u, err := h.userService.Get(ctx, id); err == nil {
			name = u.Username
		}
		names[id] = name
	}
	return name
}

func line(s string, n int) string { return safetext.Truncate(safetext.Line(s), n) }

func text(s string) string { return safetext.Truncate(safetext.Clean(s), 4000) }

func kinds(in []pluginsdk.TargetKind) []string {
	out := make([]string, 0, len(in))
	for _, k := range in {
		out = append(out, string(k))
	}
	return out
}

func params(in []pluginsdk.ToolParam) []pluginsdk.ToolParam {
	out := make([]pluginsdk.ToolParam, 0, len(in))
	for _, p := range in {
		p.Description = text(p.Description)
		out = append(out, p)
	}
	return out
}

// LocalRunnerState is what the local runner is doing on the server that answered.
type LocalRunnerState struct {
	// Status is disabled, idle, waiting_for_lock (another server of this Marmot runs it), leading (this one does), needs_encryption_key, policy_invalid or pooler.
	Status string `json:"status" enums:"disabled,idle,waiting_for_lock,leading,needs_encryption_key,policy_invalid,pooler"`
	// Healthy is whether this server's runner is connected and takes tools.
	Healthy bool `json:"healthy"`
	// Message explains a status that needs someone's attention.
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
	// Restarts counts how often the runner ended by itself since this server last took charge of it.
	Restarts int `json:"restarts"`
	// Problems are pipelines whose tools are on and cannot be served.
	Problems []localrunner.Problem `json:"problems"`
	// AuditFaults are audit files found gone, changed or cut short. Approvals given before one was found no longer count.
	AuditFaults []localrunner.AuditFault `json:"audit_faults"`
} // @name LocalRunnerState

// localRunner returns what the local runner is doing
// @Summary Get the local runner's state
// @Description Get what the process that runs plugin tools for this Marmot is doing, which pipelines it cannot serve and any audit file found harmed. With several servers this is the state on the one that answered. Files are named without their directory.
// @Tags pipeline-tools
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} LocalRunnerState
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @ID getLocalRunner
// @Router /api/v1/local-runner [get]
func (h *Handler) localRunner(w http.ResponseWriter, _ *http.Request) {
	s := h.runner.State()
	out := LocalRunnerState{
		Status: string(s.Status), Healthy: s.Healthy, Message: common.Sentence(withoutPaths(s.Message)), Since: s.Since.UTC(), Restarts: s.Restarts,
		Problems: []localrunner.Problem{}, AuditFaults: []localrunner.AuditFault{},
	}
	for _, p := range s.Problems {
		out.Problems = append(out.Problems, localrunner.Problem{Pipeline: p.Pipeline, Message: common.Sentence(withoutPaths(p.Message))})
	}
	for _, f := range s.AuditFaults {
		out.AuditFaults = append(out.AuditFaults, localrunner.AuditFault{File: f.File, Message: common.Sentence(withoutPaths(f.Message)), Found: f.Found.UTC()})
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// absolute matches an absolute path, on Unix or Windows, up to the last separator in it. It leaves URLs and names such as pipeline/tool alone.
var absolute = regexp.MustCompile(`(^|[\s"'(=:])(?:[A-Za-z]:\\|/)(?:[^\s"':;,()/\\]+[/\\])*([^\s"':;,()/\\]*)`)

// withoutPaths leaves of every absolute path in a message its last part, since where a server keeps its files is not for its users.
func withoutPaths(s string) string {
	return absolute.ReplaceAllStringFunc(s, func(m string) string {
		parts := absolute.FindStringSubmatch(m)
		if parts[2] == "" {
			return m
		}
		return parts[1] + parts[2]
	})
}

// ready answers for a server whose plugins are still loading, when every pipeline would look as if its plugin were missing.
func ready(w http.ResponseWriter) bool {
	if plugin.GetLoadState().Ready() {
		return true
	}
	w.Header().Set("Retry-After", "5")
	common.RespondCoded(w, http.StatusServiceUnavailable, "starting", "Plugins are still loading. Try again shortly")
	return false
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, runs.ErrScheduleNotFound):
		common.RespondCoded(w, http.StatusNotFound, "not_found", "Pipeline not found")
	case errors.Is(err, core.ErrNotEligible):
		common.RespondCoded(w, http.StatusConflict, "not_eligible", err.Error())
	case errors.Is(err, core.ErrInvalid):
		common.RespondCoded(w, http.StatusBadRequest, "invalid", strings.TrimPrefix(err.Error(), fmt.Sprintf("%v: ", core.ErrInvalid)))
	default:
		log.Error().Err(err).Str("path", r.URL.Path).Str("request_id", w.Header().Get(common.RequestIDHeader)).Msg("A request about a pipeline's tools failed")
		common.RespondCoded(w, http.StatusInternalServerError, "failed", "Marmot could not do this. Its log says why")
	}
}
