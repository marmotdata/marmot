package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/updates"
	"github.com/marmotdata/marmot/pkg/config"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// servedScheduleMessage explains why a served source cannot be edited or run from Marmot: its plugin and credentials live with the process that serves it.
const servedScheduleMessage = "This source is served by a plugin running outside Marmot; change or run it where that plugin runs"

// RunCRDTrigger allows the handler to trigger operator-managed runs via the K8s API.
type RunCRDTrigger interface {
	TriggerRun(ctx context.Context, name string) error
}

type Handler struct {
	service              *runs.ScheduleService
	runService           runs.Service
	userSvc              user.Service
	authSvc              auth.Service
	encryptor            *crypto.Encryptor
	config               *config.Config
	encryptionConfigured bool
	runCRDTrigger        RunCRDTrigger
	identity             identityIssuer
	connections          connectionInjector
	plugins              pluginInstaller
	queries              func() (dataquery.QueryRunner, func())
	toolsOn              func(ctx context.Context, scheduleID string) ([]string, error)
	// teardownWait bounds how long a delete with teardown waits for a cancelled run that is already writing to finish.
	teardownWait time.Duration
}

// defaultTeardownWait is how long a delete with teardown waits for a run already writing to the catalog; a write is one batch of database work, so a minute is ample.
const defaultTeardownWait = time.Minute

// connectionInjector exchanges a connection in a decrypted plugin config, such as a Connect to GitHub grant, for a short-lived credential set in that in-memory config only. *githubconnect.Injector satisfies it.
type connectionInjector interface {
	Inject(ctx context.Context, pluginID string, config map[string]interface{}, write bool) ([]string, error)
}

// pluginInstaller installs a core plugin on demand, so a pipeline's settings are checked against the real plugin. *updates.Manager satisfies it.
type pluginInstaller interface {
	EnsureInstalled(ctx context.Context, pluginID, source, by string) error
}

// SetPluginInstaller lets saving, validating and testing a pipeline install its core plugin. Without it only plugins already loaded can be used.
func (h *Handler) SetPluginInstaller(p pluginInstaller) {
	h.plugins = p
}

// SetTools lets someone who may manage tools change what they may see or change without entering a pipeline's secret again, as far as what is switched on allows. on is what is switched on for a pipeline. Without it the secret is always asked for.
func (h *Handler) SetTools(on func(ctx context.Context, scheduleID string) ([]string, error)) {
	h.toolsOn = on
}

// toolSwitches is what the caller may do with a pipeline's tools and what is switched on. When that cannot be read the secret is asked for.
func (h *Handler) toolSwitches(r *http.Request, scheduleID string) runs.ToolSwitches {
	if h.toolsOn == nil || !common.HasPermission(r.Context(), "tool", "manage") {
		return runs.ToolSwitches{}
	}
	on, err := h.toolsOn(r.Context(), scheduleID)
	if err != nil {
		log.Warn().Err(err).Str("schedule_id", scheduleID).Msg("Could not read which tools of a pipeline are switched on")
		return runs.ToolSwitches{}
	}
	return runs.ToolSwitches{Managed: true, On: on}
}

// ensurePlugin installs the core plugin a request names, when the caller may manage pipelines, so its settings can be checked against the installed binary. It answers the request itself and returns false when the plugin cannot be installed. Community plugins are installed by their approval instead, so they pass through.
func (h *Handler) ensurePlugin(w http.ResponseWriter, r *http.Request, pluginID string) bool {
	if h.plugins == nil || plugin.IsCommunityID(pluginID) || !canManageIngestion(r) {
		return true
	}
	by := ""
	if u, ok := common.GetAuthenticatedUser(r.Context()); ok {
		by = u.Username
	}
	err := h.plugins.EnsureInstalled(r.Context(), pluginID, updates.SourcePipeline, by)
	switch {
	case err == nil:
		return true
	case errors.Is(err, updates.ErrUnknownPlugin):
		common.RespondError(w, http.StatusBadRequest, "Unknown plugin ID")
	case errors.Is(err, install.ErrNotCached):
		common.RespondError(w, http.StatusConflict, "Plugin "+pluginID+" is not installed, and this server does not download plugins (plugins.autoinstall is off)")
	default:
		log.Error().Err(err).Str("plugin", pluginID).Msg("Failed to install plugin")
		common.RespondError(w, http.StatusBadGateway, "Installing plugin "+pluginID+" failed: "+err.Error())
	}
	return false
}

// canManageIngestion reports whether the caller may install plugins, which saving a pipeline does.
func canManageIngestion(r *http.Request) bool {
	p, ok := common.PrincipalFromContext(r.Context())
	return ok && (p.IsAdmin() || p.HasPermission("ingestion", "manage"))
}

// SetConnections lets connection tests exchange a pipeline's connection for a credential, the way runs do. Without it a connection reaches the plugin as it is, and the plugin refuses it.
func (h *Handler) SetConnections(c connectionInjector) {
	h.connections = c
}

// SetQueryRunner lets a connection test also ask the source one thing, the way its queries are asked. start gives a runner for one test and what ends it, so that no connection to the source outlives the test.
func (h *Handler) SetQueryRunner(start func() (dataquery.QueryRunner, func())) {
	h.queries = start
}

func NewHandler(service *runs.ScheduleService, runService runs.Service, userSvc user.Service, authSvc auth.Service, encryptor *crypto.Encryptor, config *config.Config, encryptionConfigured bool) *Handler {
	return &Handler{
		service:              service,
		runService:           runService,
		userSvc:              userSvc,
		authSvc:              authSvc,
		encryptor:            encryptor,
		config:               config,
		encryptionConfigured: encryptionConfigured,
		teardownWait:         defaultTeardownWait,
	}
}

// SetRunCRDTrigger sets the K8s CRD trigger for operator-managed schedules.
func (h *Handler) SetRunCRDTrigger(trigger RunCRDTrigger) {
	h.runCRDTrigger = trigger
}

func (h *Handler) Routes() []common.Route {
	return append(h.identityRoutes(), []common.Route{
		{
			Path:    "/api/v1/ingestion/validate",
			Method:  http.MethodPost,
			Handler: h.validateConfig,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
		{
			// manage rather than view: a test launches the plugin and connects out with whatever settings it is given.
			Path:    "/api/v1/ingestion/test-connection",
			Method:  http.MethodPost,
			Handler: h.testConnection,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
				common.WithRateLimit(h.config, 30, 60),
			},
		},
		{
			Path:    "/api/v1/ingestion/schedules",
			Method:  http.MethodPost,
			Handler: h.createSchedule,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
				common.RequireEncryption(h.encryptionConfigured),
			},
		},
		{
			Path:    "/api/v1/ingestion/schedules",
			Method:  http.MethodGet,
			Handler: h.listSchedules,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
		{
			Path:    "/api/v1/ingestion/schedules/{id}",
			Method:  http.MethodGet,
			Handler: h.getSchedule,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
		{
			Path:    "/api/v1/ingestion/schedules/{id}",
			Method:  http.MethodPut,
			Handler: h.updateSchedule,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
				common.RequireEncryption(h.encryptionConfigured),
			},
		},
		{
			Path:    "/api/v1/ingestion/schedules/{id}",
			Method:  http.MethodDelete,
			Handler: h.deleteSchedule,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
			},
		},
		{
			Path:    "/api/v1/ingestion/schedules/{id}/trigger",
			Method:  http.MethodPost,
			Handler: h.triggerSchedule,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
				common.RequireEncryption(h.encryptionConfigured),
			},
		},
		{
			Path:    "/api/v1/ingestion/runs",
			Method:  http.MethodGet,
			Handler: h.listJobRuns,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
		{
			Path:    "/api/v1/ingestion/runs/{id}",
			Method:  http.MethodGet,
			Handler: h.getJobRun,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
		{
			Path:    "/api/v1/ingestion/runs/{id}/cancel",
			Method:  http.MethodPost,
			Handler: h.cancelJobRun,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "manage"),
			},
		},
		{
			Path:    "/api/v1/ingestion/runs/{id}/entities",
			Method:  http.MethodGet,
			Handler: h.getJobRunEntities,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userSvc, h.authSvc, h.config),
				common.RequirePermission(h.userSvc, "ingestion", "view"),
			},
		},
	}...)
}

type ValidateConfigRequest struct {
	PluginID string                 `json:"plugin_id"`
	Config   map[string]interface{} `json:"config"`
} // @name ValidateConfigRequest

type ValidateConfigResponse struct {
	Valid  bool                     `json:"valid"`
	Errors []common.ValidationError `json:"errors,omitempty"`
} // @name ValidateConfigResponse

// @Summary Validate plugin configuration
// @Tags ingestion
// @Accept json
// @Produce json
// @Param config body ValidateConfigRequest true "Config to validate"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ValidateConfigResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @ID postIngestionValidate
// @Router /api/v1/ingestion/validate [post]
func (h *Handler) validateConfig(w http.ResponseWriter, r *http.Request) {
	if !common.RequirePluginsReady(w) {
		return
	}

	var req ValidateConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.PluginID == "" {
		common.RespondError(w, http.StatusBadRequest, "Plugin ID is required")
		return
	}
	if !h.ensurePlugin(w, r, req.PluginID) {
		return
	}

	registry := plugin.GetRegistry()
	entry, err := registry.Get(req.PluginID)
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, "Unknown plugin ID")
		return
	}

	_, err = entry.Source.Validate(req.Config)
	if err != nil {
		common.RespondJSON(w, http.StatusOK, ValidateConfigResponse{
			Valid:  false,
			Errors: pluginFieldErrors(err, entry.Meta.ConfigSpec, func(s string) string { return s }),
		})
		return
	}

	common.RespondJSON(w, http.StatusOK, ValidateConfigResponse{
		Valid: true,
	})
}

// TestConnectionRequest is a plugin and the settings to try. ScheduleID names the pipeline being edited, so secrets it returned masked are tested with their stored values. Name is the name the pipeline will have, which a config signing in with Marmot's identity is tested as; without it a saved pipeline is tested as the name it has.
type TestConnectionRequest struct {
	PluginID   string                 `json:"plugin_id"`
	Config     map[string]interface{} `json:"config"`
	ScheduleID string                 `json:"schedule_id,omitempty"`
	Name       string                 `json:"name,omitempty"`
} // @name TestConnectionRequest

// TestConnectionResponse reports a connection test. Errors lists settings that failed validation, in which case the plugin was never started; otherwise Result says what the plugin could see.
type TestConnectionResponse struct {
	Valid  bool                       `json:"valid"`
	Errors []common.ValidationError   `json:"errors,omitempty"`
	Result *runs.ConnectionTestResult `json:"result,omitempty"`
} // @name TestConnectionResponse

// connectionTests bounds how many connection tests run at once, since each one starts a plugin process that connects out.
var connectionTests = make(chan struct{}, 4)

// @Summary Test a plugin connection
// @Description Validates the settings, then starts the plugin and runs a discovery that is thrown away, stopping after 30 seconds. A source that answers queries is also asked one that reads no table, and a warning says when that fails. Nothing is written to the catalog. Plugins have no separate connect step, so this is the closest check that the settings work.
// @Tags ingestion
// @Accept json
// @Produce json
// @Param request body TestConnectionRequest true "Plugin and settings to test"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} TestConnectionResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 503 {object} common.ErrorResponse
// @ID postIngestionTestConnection
// @Router /api/v1/ingestion/test-connection [post]
func (h *Handler) testConnection(w http.ResponseWriter, r *http.Request) {
	if !common.RequirePluginsReady(w) {
		return
	}

	var req TestConnectionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.PluginID == "" {
		common.RespondError(w, http.StatusBadRequest, "Plugin ID is required")
		return
	}
	if !h.ensurePlugin(w, r, req.PluginID) {
		return
	}
	entry, err := plugin.GetRegistry().Get(req.PluginID)
	if err != nil {
		common.RespondError(w, http.StatusBadRequest, "Unknown plugin ID")
		return
	}
	if req.Config == nil {
		req.Config = map[string]interface{}{}
	}

	// The pipeline a test signs in as, when its config federates.
	testedAs := &runs.Schedule{Name: strings.TrimSpace(req.Name), PluginID: req.PluginID}
	var stored *runs.Schedule
	if req.ScheduleID != "" {
		existing, err := h.service.GetSchedule(r.Context(), req.ScheduleID)
		if err != nil {
			if errors.Is(err, runs.ErrScheduleNotFound) {
				common.RespondError(w, http.StatusNotFound, "Schedule not found")
				return
			}
			log.Error().Err(err).Msg("Failed to get schedule")
			common.RespondError(w, http.StatusInternalServerError, "Failed to get schedule")
			return
		}
		stored = existing
		testedAs.ID = existing.ID
		if testedAs.Name == "" {
			testedAs.Name = existing.Name
		}
		var previous map[string]interface{}
		if existing.PluginID == req.PluginID {
			var ok bool
			if previous, ok = h.storedConfig(w, existing, req.Config); !ok {
				return
			}
		}
		if err := runs.RestoreMaskedScheduleConfig(req.PluginID, req.Config, previous, h.toolSwitches(r, existing.ID)); err != nil {
			respondRestoreError(w, req.PluginID, err)
			return
		}
	}

	// A connection is exchanged for a read credential, in this request's copy of the config only; it is never stored. Whatever the plugin says back is swept for that credential and for the config's secrets, which may be stored ones the caller only has masked.
	secrets := plugin.SecretValues(req.Config, entry.Meta.ConfigSpec)
	if h.connections != nil {
		injected, err := h.connections.Inject(plugin.WithScheduleID(r.Context(), testedAs.ID), req.PluginID, req.Config, false)
		if err != nil {
			common.RespondJSON(w, http.StatusOK, TestConnectionResponse{
				Errors: []common.ValidationError{{Field: "connection", Message: err.Error()}},
			})
			return
		}
		for _, k := range injected {
			if v, ok := req.Config[k].(string); ok && v != "" {
				secrets = append(secrets, v)
			}
		}
	}
	redact := plugin.SecretRedactor(secrets)

	validated, err := entry.Source.Validate(req.Config)
	if err != nil {
		common.RespondJSON(w, http.StatusOK, TestConnectionResponse{Errors: pluginFieldErrors(err, entry.Meta.ConfigSpec, redact)})
		return
	}
	// After the plugin, which says at the setting itself what is wrong with it.
	if err := runs.CheckCertificateField(req.Config); err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	select {
	case connectionTests <- struct{}{}:
		defer func() { <-connectionTests }()
	default:
		w.Header().Set("Retry-After", "10")
		common.RespondError(w, http.StatusTooManyRequests, "Other connection tests are running, try again shortly")
		return
	}

	// A config that signs in as Marmot is tested as the pipeline it will be, with the audience a run would have.
	testCtx, identityErr := h.withTestIdentity(r.Context(), testedAs, validated)
	if identityErr != nil {
		common.RespondJSON(w, http.StatusOK, TestConnectionResponse{Errors: []common.ValidationError{*identityErr}})
		return
	}

	started, allowed := time.Now(), runs.ConnectionTestTimeout(entry.Meta)
	result := runs.TestConnection(testCtx, entry.Meta, entry.Source, validated, allowed)
	if result != nil {
		// A pipeline that exists worked with these settings or was saved with them, and a server that now offers less may be another one, so there it stays with the form.
		if stored == nil && result.Certificate == nil {
			result.LessSafe = runs.FindLessSafeSetting(result.Error, entry.Meta.ConfigSpec, req.Config)
		}
		result.IdentityRefused = pluginsdk.Federated(pluginsdk.RawConfig(validated)) && runs.IdentityRefused(result.Error)
		result.Error = runs.ShortError(redact(result.Error))
		for i, warning := range result.Warnings {
			result.Warnings[i] = redact(warning)
		}
		if c := result.Certificate; c != nil {
			c.Product, c.Where = redact(c.Product), redact(c.Where)
			if err := h.service.CompareCertificate(r.Context(), c, req.Config, stored); err != nil {
				log.Error().Err(err).Msg("Failed to compare a certificate with what the pipeline met before")
				common.RespondError(w, http.StatusInternalServerError, "Failed to check the certificate")
				return
			}
		}
		if warning := dataquery.QueryDatabaseWarning(req.PluginID, req.Config, result.Databases); entry.Meta.SupportsQuery && warning != "" {
			result.Warnings = append(result.Warnings, warning)
		}
		// A pipeline that exists says whether it answers queries, and a new one does unless its owner switches that off.
		if h.queries != nil && entry.Meta.SupportsQuery && result.Succeeded && (stored == nil || stored.Queryable) {
			queryCtx, cancel := context.WithDeadline(testCtx, started.Add(allowed))
			defer cancel()
			runner, stop := h.queries()
			defer stop()
			if warning := dataquery.QueryWarning(queryCtx, runner, req.PluginID, req.Config, entry.Meta.ConfigSpec, redact); warning != "" {
				result.Warnings = append(result.Warnings, warning)
			}
		}
	}
	common.RespondJSON(w, http.StatusOK, TestConnectionResponse{Valid: true, Result: result})
}

type CreateScheduleRequest struct {
	Name           string                 `json:"name"`
	PluginID       string                 `json:"plugin_id"`
	Config         map[string]interface{} `json:"config"`
	CronExpression string                 `json:"cron_expression"`
	Enabled        bool                   `json:"enabled"`
	// Queryable lets agents and users query this source through Marmot; the
	// plugin must support queries.
	Queryable bool `json:"queryable"`
	// IngestOnQuery refreshes the source's catalog in the background after
	// data queries, rate-limited per source.
	IngestOnQuery bool `json:"ingest_on_query"`
	// CheckTables lets Marmot count empty values, list what category columns hold and find joins in the source's most queried tables after a pipeline run, for sources that answer queries. Omit it for the default, which is on for every plugin whose tables Marmot can check.
	CheckTables *bool `json:"check_tables,omitempty" extensions:"x-isnullable"`
	// Description says what the pipeline catalogs. Omit it to leave it unchanged; an empty string clears it.
	Description *string `json:"description,omitempty"`
	// OwnerType is "user" or "team" and, with OwnerID, names who is told when a run fails. Omit both to leave the owner unchanged; send both empty to clear it.
	OwnerType *string `json:"owner_type,omitempty"`
	OwnerID   *string `json:"owner_id,omitempty"`
} // @name CreateScheduleRequest

type UpdateScheduleRequest struct {
	Name           string                 `json:"name"`
	PluginID       string                 `json:"plugin_id"`
	Config         map[string]interface{} `json:"config"`
	CronExpression string                 `json:"cron_expression"`
	Enabled        bool                   `json:"enabled"`
	// Queryable lets agents and users query this source through Marmot; the plugin must support queries. Omit it to leave it unchanged; changing it needs the access:manage permission. Moving to a plugin that does not support queries turns it off.
	Queryable *bool `json:"queryable,omitempty"`
	// IngestOnQuery refreshes the source's catalog in the background after data queries, rate-limited per source. Omit it to leave it unchanged; changing it needs the access:manage permission.
	IngestOnQuery *bool `json:"ingest_on_query,omitempty"`
	// CheckTables lets Marmot count empty values, list what category columns hold and find joins in the source's most queried tables after a pipeline run, for sources that answer queries. Omit it to leave it unchanged; switching it on again needs the access:manage permission.
	CheckTables *bool `json:"check_tables,omitempty" extensions:"x-isnullable"`
	// Description says what the pipeline catalogs. Omit it to leave it unchanged; an empty string clears it.
	Description *string `json:"description,omitempty"`
	// OwnerType is "user" or "team" and, with OwnerID, names who is told when a run fails. Omit both to leave the owner unchanged; send both empty to clear it.
	OwnerType *string `json:"owner_type,omitempty"`
	OwnerID   *string `json:"owner_id,omitempty"`
} // @name UpdateScheduleRequest

type ListSchedulesResponse struct {
	Schedules []*runs.Schedule `json:"schedules"`
	Total     int              `json:"total"`
	Limit     int              `json:"limit"`
	Offset    int              `json:"offset"`
	// PluginCounts counts every pipeline by plugin, whatever the filters, so the plugin gallery can say how many of each are connected.
	PluginCounts map[string]int `json:"plugin_counts"`
} // @name ListSchedulesResponse

type ListJobRunsResponse struct {
	Runs   []*runs.JobRun `json:"runs"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
} // @name ListJobRunsResponse

// @Summary Create a new ingestion schedule
// @Tags ingestion
// @Accept json
// @Produce json
// @Param schedule body CreateScheduleRequest true "Schedule configuration"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} runs.Schedule
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postIngestionSchedules
// @Router /api/v1/ingestion/schedules [post]
func (h *Handler) createSchedule(w http.ResponseWriter, r *http.Request) {
	var req CreateScheduleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.Name == "" {
		common.RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}

	if req.PluginID == "" {
		common.RespondError(w, http.StatusBadRequest, "Plugin ID is required")
		return
	}
	if !h.ensurePlugin(w, r, req.PluginID) {
		return
	}
	if req.Queryable && !pluginSupportsQuery(req.PluginID) {
		common.RespondError(w, http.StatusBadRequest, "This plugin does not support queries")
		return
	}
	if req.Queryable && !canManageQueries(r) {
		common.RespondError(w, http.StatusForbidden, "Making a source answer queries requires the access:manage permission")
		return
	}

	if !mayCheckTables(w, r, req.PluginID, &req.CheckTables, nil) {
		return
	}

	if !h.mayTrust(w, r, req.Config, nil) {
		return
	}

	user, _ := common.GetAuthenticatedUser(r.Context())
	var createdBy *string
	if user != nil {
		createdBy = &user.ID
	}

	if err := plugin.CheckConfigFiles(req.PluginID, req.Config); err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if h.encryptor != nil {
		if err := runs.EncryptScheduleConfig(&runs.Schedule{
			PluginID: req.PluginID,
			Config:   req.Config,
		}, h.encryptor); err != nil {
			log.Error().Err(err).Msg("Failed to encrypt config")
			common.RespondError(w, http.StatusInternalServerError, "Failed to encrypt config")
			return
		}
	}

	schedule, err := h.service.CreateScheduleWithDetails(
		r.Context(),
		req.Name,
		req.PluginID,
		req.Config,
		req.CronExpression,
		req.Enabled,
		req.Queryable,
		req.IngestOnQuery,
		createdBy,
		runs.ScheduleDetails{CheckTables: req.CheckTables, Description: req.Description, OwnerType: req.OwnerType, OwnerID: req.OwnerID, ChangedBy: h.actor(r)},
	)

	if err != nil {
		if errors.Is(err, runs.ErrScheduleOwnerNotFound) {
			common.RespondError(w, http.StatusBadRequest, "Owner must be an existing user or team")
			return
		}
		if err == runs.ErrScheduleNameExists {
			common.RespondError(w, http.StatusConflict, "Schedule with this name already exists")
			return
		}
		if err == runs.ErrInvalidCronExpression {
			common.RespondError(w, http.StatusBadRequest, "Invalid cron expression")
			return
		}
		log.Error().Err(err).Msg("Failed to create schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to create schedule")
		return
	}

	runs.MaskScheduleConfig(schedule)

	h.attachIdentity(schedule)
	common.RespondJSON(w, http.StatusCreated, schedule)
}

// @Summary List ingestion schedules
// @Tags ingestion
// @Produce json
// @Param enabled query boolean false "Filter by enabled status"
// @Param search query string false "Match pipeline name or plugin, case-insensitively"
// @Param status query string false "Latest run status: failed, succeeded, cancelled, running (queued or under way) or never (no runs)"
// @Param mine query boolean false "Only pipelines the caller looks after: those they or a team of theirs own, those they set up that nobody owns and, for someone who may manage pipelines, every other that nobody owns"
// @Param limit query int false "Limit"
// @Param offset query int false "Offset"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ListSchedulesResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getIngestionSchedules
// @Router /api/v1/ingestion/schedules [get]
func (h *Handler) listSchedules(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}

	var enabled *bool
	if enabledStr := r.URL.Query().Get("enabled"); enabledStr != "" {
		enabledVal, _ := strconv.ParseBool(enabledStr)
		enabled = &enabledVal
	}

	status := r.URL.Query().Get("status")
	if !runs.ValidScheduleStatusFilter(status) {
		common.RespondError(w, http.StatusBadRequest, "status must be one of failed, succeeded, cancelled, running or never")
		return
	}

	var mine *runs.LooksAfter
	if r.URL.Query().Get("mine") == "true" {
		mine = &runs.LooksAfter{Unowned: common.CanManageIngestion(r)}
		if by, ok := common.PrincipalFromContext(r.Context()); ok {
			mine.UserID = by.ID()
		}
	}

	schedules, total, err := h.service.SearchSchedules(r.Context(), runs.ScheduleFilter{
		LooksAfter: mine,
		Enabled: enabled,
		Search:  r.URL.Query().Get("search"),
		Status:  status,
		Limit:   limit,
		Offset:  offset,
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list schedules")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list schedules")
		return
	}

	pluginCounts, err := h.service.CountSchedulesByPlugin(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to count schedules by plugin")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list schedules")
		return
	}

	manager := common.CanManageIngestion(r)
	for _, schedule := range schedules {
		runs.MaskScheduleConfig(schedule)
		if !manager {
			runs.RedactScheduleConfig(schedule)
		}
	}

	h.attachIdentity(schedules...)
	common.RespondJSON(w, http.StatusOK, ListSchedulesResponse{
		Schedules:    schedules,
		Total:        total,
		Limit:        limit,
		Offset:       offset,
		PluginCounts: pluginCounts,
	})
}

// @Summary Get an ingestion schedule by ID
// @Tags ingestion
// @Produce json
// @Param id path string true "Schedule ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} runs.Schedule
// @Failure 401 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getIngestionSchedulesID
// @Router /api/v1/ingestion/schedules/{id} [get]
func (h *Handler) getSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Schedule ID is required")
		return
	}

	schedule, err := h.service.GetSchedule(r.Context(), id)
	if err != nil {
		if err == runs.ErrScheduleNotFound {
			common.RespondError(w, http.StatusNotFound, "Schedule not found")
			return
		}
		log.Error().Err(err).Msg("Failed to get schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get schedule")
		return
	}

	// Without its plugin's spec the config cannot be masked and comes back empty, which the edit form would save over the real one, so ask the caller to retry until plugins have loaded
	if _, err := plugin.GetRegistry().Get(schedule.PluginID); err != nil && !plugin.GetLoadState().Ready() {
		common.RespondError(w, http.StatusServiceUnavailable, "Plugins are still loading")
		return
	}

	runs.MaskScheduleConfig(schedule)
	if !common.CanManageIngestion(r) {
		runs.RedactScheduleConfig(schedule)
	}

	h.attachIdentity(schedule)
	common.RespondJSON(w, http.StatusOK, schedule)
}

// @Summary Update an ingestion schedule
// @Tags ingestion
// @Accept json
// @Produce json
// @Param id path string true "Schedule ID"
// @Param schedule body UpdateScheduleRequest true "Updated schedule configuration"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} runs.Schedule
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putIngestionSchedulesID
// @Router /api/v1/ingestion/schedules/{id} [put]
func (h *Handler) updateSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Schedule ID is required")
		return
	}

	var req UpdateScheduleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.Name == "" {
		common.RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}

	if req.PluginID == "" {
		common.RespondError(w, http.StatusBadRequest, "Plugin ID is required")
		return
	}
	if !h.ensurePlugin(w, r, req.PluginID) {
		return
	}
	if req.Queryable != nil && *req.Queryable && !pluginSupportsQuery(req.PluginID) {
		common.RespondError(w, http.StatusBadRequest, "This plugin does not support queries")
		return
	}

	existing, err := h.service.GetSchedule(r.Context(), id)
	if err != nil {
		if err == runs.ErrScheduleNotFound {
			common.RespondError(w, http.StatusNotFound, "Schedule not found")
			return
		}
		log.Error().Err(err).Msg("Failed to get schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get schedule")
		return
	}

	if existing.Served() {
		common.RespondError(w, http.StatusConflict, servedScheduleMessage)
		return
	}

	// What a source answers belongs to the plugin it reads with, so neither setting is kept when the new plugin answers no queries.
	if req.PluginID != existing.PluginID && !pluginSupportsQuery(req.PluginID) {
		if req.Queryable == nil {
			req.Queryable = new(false)
		}
		if req.IngestOnQuery == nil {
			req.IngestOnQuery = new(false)
		}
	}
	queryable, ingestOnQuery := existing.Queryable, existing.IngestOnQuery
	if req.Queryable != nil {
		queryable = *req.Queryable
	}
	if req.IngestOnQuery != nil {
		ingestOnQuery = *req.IngestOnQuery
	}
	if (queryable != existing.Queryable || ingestOnQuery != existing.IngestOnQuery) && !canManageQueries(r) {
		common.RespondError(w, http.StatusForbidden, "Changing whether a source answers queries requires the access:manage permission")
		return
	}

	if !mayCheckTables(w, r, req.PluginID, &req.CheckTables, existing.CheckTables) {
		return
	}

	checked := runs.CertificateSetting(existing.Config)
	if !h.mayTrust(w, r, req.Config, existing.Config) {
		return
	}

	// Secrets are only ever returned masked, so an unchanged secret comes back as the mask and has to be restored from what is stored; switching plugin carries nothing over
	var previous map[string]interface{}
	if existing.PluginID == req.PluginID {
		var ok bool
		if previous, ok = h.storedConfig(w, existing, req.Config); !ok {
			return
		}
	}
	if err := plugin.CheckConfigFiles(req.PluginID, req.Config); err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := runs.RestoreMaskedScheduleConfig(req.PluginID, req.Config, previous, h.toolSwitches(r, existing.ID)); err != nil {
		respondRestoreError(w, req.PluginID, err)
		return
	}

	if h.encryptor != nil {
		if err := runs.EncryptScheduleConfig(&runs.Schedule{
			PluginID: req.PluginID,
			Config:   req.Config,
		}, h.encryptor); err != nil {
			log.Error().Err(err).Msg("Failed to encrypt config")
			common.RespondError(w, http.StatusInternalServerError, "Failed to encrypt config")
			return
		}
	}

	schedule, err := h.service.UpdateScheduleWithDetails(
		r.Context(),
		id,
		req.Name,
		req.PluginID,
		req.Config,
		req.CronExpression,
		req.Enabled,
		queryable,
		ingestOnQuery,
		runs.ScheduleDetails{KeepQueryable: req.Queryable == nil, KeepIngestOnQuery: req.IngestOnQuery == nil, CheckTables: req.CheckTables, Description: req.Description, OwnerType: req.OwnerType, OwnerID: req.OwnerID, ChangedBy: h.actor(r), CheckedCertificate: &checked},
	)

	if err != nil {
		if errors.Is(err, runs.ErrScheduleOwnerNotFound) {
			common.RespondError(w, http.StatusBadRequest, "Owner must be an existing user or team")
			return
		}
		if err == runs.ErrScheduleNotFound {
			common.RespondError(w, http.StatusNotFound, "Schedule not found")
			return
		}
		if errors.Is(err, runs.ErrCertificateChanged) {
			common.RespondError(w, http.StatusConflict, "Someone else changed the certificate this pipeline trusts while it was being saved. Reload the page, then make your changes again")
			return
		}
		if err == runs.ErrScheduleNameExists {
			common.RespondError(w, http.StatusConflict, "Schedule with this name already exists")
			return
		}
		if err == runs.ErrInvalidCronExpression {
			common.RespondError(w, http.StatusBadRequest, "Invalid cron expression")
			return
		}
		log.Error().Err(err).Msg("Failed to update schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to update schedule")
		return
	}

	runs.MaskScheduleConfig(schedule)

	h.attachIdentity(schedule)
	common.RespondJSON(w, http.StatusOK, schedule)
}

// mayCheckTables reports whether the caller may set the switch that lets Marmot check a source's tables as asked, and answers the request when not. Anyone who may edit the pipeline may switch it off. Asking for what holds already, as a pipeline that is read and sent back does, is no change and empties asked.
func mayCheckTables(w http.ResponseWriter, r *http.Request, pluginID string, asked **bool, stored *bool) bool {
	holds := runs.CheckTablesByDefault && dataquery.ChecksTables(pluginID)
	if stored != nil {
		holds = *stored
	}
	switch {
	case *asked == nil, !**asked && holds:
	case **asked == holds:
		*asked = nil
	case !canManageQueries(r):
		common.RespondError(w, http.StatusForbidden, "Letting Marmot check a source's tables requires the access:manage permission")
		return false
	case !dataquery.ChecksTables(pluginID):
		common.RespondError(w, http.StatusBadRequest, "Marmot cannot check the tables of this plugin's sources")
		return false
	}
	return true
}

// deleteSchedule cancels the pipeline's pending and running job runs, then tears down its assets when asked and deletes it. A cancelled run still discovering stops and writes nothing; a run that already began writing to the catalog finishes its write, because stopping it part way would leave half its entities behind. Without teardown the delete does not wait for that write. With teardown it waits up to teardownWait for the write to finish before deleting the assets, so none are written back behind the teardown, and answers 409 if the write is still going, leaving the pipeline in place with its runs cancelled so the delete can be retried; 409 rather than deferring the teardown because nothing here could run it later once the request returns.
//
// @Summary Delete an ingestion schedule
// @Description Cancels the pipeline's pending and running job runs, then deletes it. A run still discovering stops without writing to the catalog; a run that already began writing finishes its write. Without teardown the request does not wait for it. With teardown=true the request waits up to a minute for such a write to finish before deleting the pipeline's assets and lineage, and answers 409 if it has not, with the pipeline kept and its runs cancelled so the delete can be retried.
// @Tags ingestion
// @Param id path string true "Schedule ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteIngestionSchedulesID
// @Router /api/v1/ingestion/schedules/{id} [delete]
func (h *Handler) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Schedule ID is required")
		return
	}

	// Check if user wants to teardown all assets/lineage created by this pipeline
	teardown := r.URL.Query().Get("teardown") == "true"

	// Stop the pipeline's jobs first; before a teardown also wait for one already writing, so it cannot write assets back after the teardown below.
	var err error
	if teardown {
		err = h.service.StopScheduleRuns(r.Context(), id, h.teardownWait)
	} else {
		_, err = h.service.CancelScheduleJobRuns(r.Context(), id)
	}
	if errors.Is(err, runs.ErrJobRunsStillWriting) {
		common.RespondError(w, http.StatusConflict, "A run of this pipeline is still writing to the catalog; it has been cancelled, so try the delete again shortly")
		return
	}
	if err != nil {
		log.Error().Err(err).Str("schedule_id", id).Msg("Failed to cancel job runs of deleted schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to cancel the pipeline's running jobs")
		return
	}

	if teardown {
		// Get the schedule to find the pipeline name
		schedule, err := h.service.GetSchedule(r.Context(), id)
		if err != nil {
			if err == runs.ErrScheduleNotFound {
				common.RespondError(w, http.StatusNotFound, "Schedule not found")
				return
			}
			log.Error().Err(err).Msg("Failed to get schedule for teardown")
			common.RespondError(w, http.StatusInternalServerError, "Failed to get schedule")
			return
		}

		// Destroy all entities created by this pipeline
		log.Info().
			Str("schedule_id", id).
			Str("pipeline_name", schedule.Name).
			Msg("Tearing down pipeline entities before deletion")

		destroyResp, err := h.runService.DestroyPipeline(r.Context(), schedule.Name)
		if err != nil {
			log.Error().Err(err).Str("pipeline_name", schedule.Name).Msg("Failed to destroy pipeline entities")
			common.RespondError(w, http.StatusInternalServerError, "Failed to teardown pipeline entities")
			return
		}

		log.Info().
			Str("pipeline_name", schedule.Name).
			Int("assets_deleted", destroyResp.AssetsDeleted).
			Int("lineage_deleted", destroyResp.LineageDeleted).
			Msg("Pipeline entities torn down successfully")
	}

	err = h.service.DeleteSchedule(r.Context(), id)
	if err != nil {
		if err == runs.ErrScheduleNotFound {
			common.RespondError(w, http.StatusNotFound, "Schedule not found")
			return
		}
		log.Error().Err(err).Msg("Failed to delete schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to delete schedule")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// @Summary Manually trigger an ingestion schedule
// @Tags ingestion
// @Param id path string true "Schedule ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} runs.JobRun
// @Failure 401 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postIngestionSchedulesIDTrigger
// @Router /api/v1/ingestion/schedules/{id}/trigger [post]
func (h *Handler) triggerSchedule(w http.ResponseWriter, r *http.Request) {
	if !common.RequirePluginsReady(w) {
		return
	}

	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Schedule ID is required")
		return
	}

	usr, ok := common.GetAuthenticatedUser(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	schedule, err := h.service.GetSchedule(r.Context(), id)
	if err != nil {
		if err == runs.ErrScheduleNotFound {
			common.RespondError(w, http.StatusNotFound, "Schedule not found")
			return
		}
		log.Error().Err(err).Msg("Failed to get schedule")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get schedule")
		return
	}

	if schedule.Served() {
		common.RespondError(w, http.StatusConflict, servedScheduleMessage)
		return
	}

	// For operator-managed schedules, patch the Run CRD annotation via K8s API
	if schedule.ManagedBy != nil && *schedule.ManagedBy != "" {
		if h.runCRDTrigger == nil {
			common.RespondError(w, http.StatusServiceUnavailable, "Operator integration not configured")
			return
		}
		if err := h.runCRDTrigger.TriggerRun(r.Context(), schedule.Name); err != nil {
			log.Error().Err(err).Str("schedule", schedule.Name).Msg("Failed to trigger operator-managed run")
			common.RespondError(w, http.StatusInternalServerError, "Failed to trigger run")
			return
		}
		runs.MaskScheduleConfig(schedule)
		common.RespondJSON(w, http.StatusAccepted, schedule)
		return
	}

	run, err := h.service.CreateJobRun(r.Context(), &id, usr.Username)
	if errors.Is(err, runs.ErrJobRunGoing) {
		common.RespondError(w, http.StatusConflict, "This pipeline is already running. Wait for that run to end, then run it again")
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to create job run")
		common.RespondError(w, http.StatusInternalServerError, "Failed to create job run")
		return
	}

	common.RespondJSON(w, http.StatusCreated, run)
}

// @Summary List ingestion job runs
// @Tags ingestion
// @Produce json
// @Param schedule_id query string false "Filter by schedule ID"
// @Param status query string false "Filter by status"
// @Param limit query int false "Limit"
// @Param offset query int false "Offset"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ListJobRunsResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getIngestionRuns
// @Router /api/v1/ingestion/runs [get]
func (h *Handler) listJobRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}

	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}

	var scheduleID *string
	if sid := r.URL.Query().Get("schedule_id"); sid != "" {
		scheduleID = &sid
	}

	var status *string
	if s := r.URL.Query().Get("status"); s != "" {
		status = &s
	}

	jobRuns, total, err := h.service.ListJobRuns(r.Context(), scheduleID, status, limit, offset)
	if errors.Is(err, runs.ErrInvalidScheduleID) {
		common.RespondError(w, http.StatusBadRequest, "schedule_id must be a schedule ID")
		return
	}
	if errors.Is(err, runs.ErrInvalidJobStatus) {
		common.RespondError(w, http.StatusBadRequest, "Invalid status filter")
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to list job runs")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list job runs")
		return
	}
	if !common.CanManageIngestion(r) {
		for _, run := range jobRuns {
			runs.RedactJobRunConfig(run)
		}
	}

	common.RespondJSON(w, http.StatusOK, ListJobRunsResponse{
		Runs:   jobRuns,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// @Summary Get a job run by ID
// @Tags ingestion
// @Produce json
// @Param id path string true "Job run ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} runs.JobRun
// @Failure 401 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getIngestionRunsID
// @Router /api/v1/ingestion/runs/{id} [get]
func (h *Handler) getJobRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Job run ID is required")
		return
	}

	run, err := h.service.GetJobRun(r.Context(), id)
	if err != nil {
		if err == runs.ErrJobRunNotFound {
			common.RespondError(w, http.StatusNotFound, "Job run not found")
			return
		}
		log.Error().Err(err).Msg("Failed to get job run")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get job run")
		return
	}
	if !common.CanManageIngestion(r) {
		runs.RedactJobRunConfig(run)
	}

	common.RespondJSON(w, http.StatusOK, run)
}

// @Summary Cancel a running job
// @Description Cancels a pending or running job run. A run still discovering stops and writes nothing; a run that already began writing to the catalog finishes its write and stays cancelled. A run started by the CLI, the Kubernetes operator or plugin --serve executes elsewhere: it ends at once, and its client learns of it with the next thing it sends. Only whoever started such a run or an administrator can cancel it.
// @Tags ingestion
// @Param id path string true "Job run ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse "Somebody else started the run"
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse "The run has ended and what it did not find is being removed"
// @Failure 500 {object} common.ErrorResponse
// @ID postIngestionRunsIDCancel
// @Router /api/v1/ingestion/runs/{id}/cancel [post]
func (h *Handler) cancelJobRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Job run ID is required")
		return
	}

	// Only half of the end would leave the run going.
	ctx := context.WithoutCancel(r.Context())
	job, err := h.service.GetJobRun(ctx, id)
	if err == nil && job.ScheduleID == nil && job.PluginRunID != nil {
		principal, ok := common.PrincipalFromContext(ctx)
		if !ok {
			common.RespondError(w, http.StatusUnauthorized, "Authentication required")
			return
		}
		run, runErr := h.runService.GetRun(ctx, *job.PluginRunID)
		if runErr == nil && !runs.MayCancel(principal, run) {
			common.RespondError(w, http.StatusForbidden, runs.CancelRefusal(principal, run))
			return
		}
		if runErr != nil && !errors.Is(runErr, runs.ErrNotFound) {
			err = runErr
		}
	}
	if err == nil {
		err = runs.CancelJobRun(ctx, h.runService, h.service, job)
	}
	if err != nil {
		if errors.Is(err, runs.ErrJobRunNotFound) && job != nil && job.Missing != nil && job.Missing.Removing {
			common.RespondError(w, http.StatusConflict, runs.AlreadyEnded(job.Missing))
			return
		}
		if errors.Is(err, runs.ErrJobRunNotFound) {
			common.RespondError(w, http.StatusNotFound, "Job run not found")
			return
		}
		log.Error().Err(err).Msg("Failed to cancel job run")
		common.RespondError(w, http.StatusInternalServerError, "Failed to cancel job run")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// @Summary Get entities for a job run
// @Tags ingestion
// @Produce json
// @Param id path string true "Job run ID"
// @Param limit query int false "Limit"
// @Param offset query int false "Offset"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getIngestionRunsIDEntities
// @Router /api/v1/ingestion/runs/{id}/entities [get]
func (h *Handler) getJobRunEntities(w http.ResponseWriter, r *http.Request) {
	jobRunID := r.PathValue("id")
	if jobRunID == "" {
		common.RespondError(w, http.StatusBadRequest, "Job run ID is required")
		return
	}

	pluginRunID, err := h.service.GetJobRunPluginRunID(r.Context(), jobRunID)
	if err != nil {
		if err == runs.ErrJobRunNotFound {
			common.RespondError(w, http.StatusNotFound, "Job run not found")
			return
		}
		log.Error().Err(err).Msg("Failed to get plugin run ID")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get job run")
		return
	}

	if pluginRunID == nil {
		common.RespondJSON(w, http.StatusOK, map[string]interface{}{
			"entities": []interface{}{},
			"total":    0,
			"limit":    10,
			"offset":   0,
		})
		return
	}

	entityType := r.URL.Query().Get("entity_type")
	status := r.URL.Query().Get("status")

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 100
	} else if limit > 1000 {
		limit = 1000
	}

	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}

	entities, total, err := h.runService.ListRunEntities(r.Context(), *pluginRunID, entityType, status, limit, offset)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list run entities")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list run entities")
		return
	}
	if !common.HasPermission(r.Context(), "ingestion", "manage") {
		if err := h.runService.HideRemoved(r.Context(), entities); err != nil {
			log.Error().Err(err).Msg("Failed to look for what a run changed")
			common.RespondError(w, http.StatusInternalServerError, "Failed to list run entities")
			return
		}
	}

	common.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"entities": entities,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
	})
}

// pluginSupportsQuery reports whether a plugin can serve data queries, so a
// source is never marked queryable when no query could ever succeed.
func pluginSupportsQuery(pluginID string) bool {
	entry, err := plugin.GetRegistry().Get(pluginID)
	if err != nil {
		return false
	}
	return entry.Meta.SupportsQuery
}

// canManageQueries reports whether the caller may decide which sources answer
// data queries, which is separate from managing ingestion.
func canManageQueries(r *http.Request) bool {
	p, ok := common.PrincipalFromContext(r.Context())
	return ok && (p.IsAdmin() || p.HasPermission("access", "manage"))
}

// storedConfig returns a pipeline's stored config decrypted, for the masked secrets of an incoming one. A stored config that cannot be decrypted, as after the encryption key was lost, is nil when the incoming one brings every secret itself; otherwise it answers the request and returns false.
func (h *Handler) storedConfig(w http.ResponseWriter, existing *runs.Schedule, incoming map[string]interface{}) (map[string]interface{}, bool) {
	err := runs.DecryptScheduleConfig(existing, h.encryptor)
	if err == nil {
		return existing.Config, true
	}
	log.Warn().Err(err).Str("schedule_id", existing.ID).Msg("The stored secrets of a pipeline cannot be decrypted")
	if plugin.HasMaskedValue(incoming) {
		common.RespondError(w, http.StatusBadRequest, "The pipeline's stored secrets cannot be read with this server's encryption key. Enter each of them again")
		return nil, false
	}
	return nil, true
}

// respondRestoreError answers a config whose masked secrets could not be restored, telling the caller which secrets to enter again when the connection settings changed
func respondRestoreError(w http.ResponseWriter, pluginID string, err error) {
	var reentry *plugin.SecretReentryError
	if errors.As(err, &reentry) {
		common.RespondError(w, http.StatusBadRequest, reentryMessage(pluginID, reentry))
		return
	}
	common.RespondError(w, http.StatusBadRequest, "Unknown plugin")
}

// reentryMessage names the secrets to enter again, except that a Connect to GitHub grant is hidden and cannot be typed, so for it the caller is told to connect GitHub again
func reentryMessage(pluginID string, reentry *plugin.SecretReentryError) string {
	if pluginID != githubconnect.PluginID || !slices.Contains(reentry.Paths, githubconnect.ConnectionKey) {
		return reentry.Error()
	}
	var others []string
	for i, path := range reentry.Paths {
		if path != githubconnect.ConnectionKey {
			others = append(others, reentry.Fields[i])
		}
	}
	const reason = "because a saved connection is only reused while the pipeline's other settings stay the same"
	if len(others) == 0 {
		return "Disconnect and connect GitHub again, " + reason
	}
	return "Disconnect and connect GitHub again and enter " + strings.Join(others, " and ") + " again, " + reason
}
