package plugins

import (
	"context"
	"net/http"
	"sort"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/updates"
	"github.com/marmotdata/marmot/pkg/config"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

type Handler struct {
	userService user.Service
	authService auth.Service
	config      *config.Config
	versions    *updates.Manager
	community   *approvals.Manager
}

func NewHandler(userService user.Service, authService auth.Service, config *config.Config) *Handler {
	return &Handler{userService: userService, authService: authService, config: config}
}

// Both routes answer with deployment state: which plugins this server has
// registered, and whether it holds AWS credentials. Neither is public.
func (h *Handler) Routes() []common.Route {
	authenticated := common.WithAuth(h.userService, h.authService, h.config)
	return append(append(append(h.versionRoutes(), h.communityRoutes()...), h.installRoutes()...), []common.Route{
		{
			Path:   "/api/v1/plugins",
			Method: http.MethodGet,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				authenticated,
				common.RequirePermission(h.userService, "ingestion", "view"),
			},
			Handler: h.listPlugins,
		},
		{
			// manage rather than view: this reports the server's own credential
			// environment, and only the pipeline editor asks for it.
			Path:   "/api/v1/plugins/aws/credentials/status",
			Method: http.MethodGet,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				authenticated,
				common.RequirePermission(h.userService, "ingestion", "manage"),
			},
			Handler: h.awsCredentialStatus,
		},
	}...)
}

// ListPluginsResponse lists every plugin this server can run, installed or not, with a Loading
// flag so the UI can render a "plugins still loading" banner while
// server startup finishes registering them, instead of a misleading
// "no plugins available" state.
type ListPluginsResponse struct {
	Plugins []PluginInfo `json:"plugins"`
	Loading bool         `json:"loading"`
} // @name ListPluginsResponse

// Plugin states in the list.
const (
	StateInstalled   = "installed"
	StateAvailable   = "available"
	StateUnavailable = "unavailable"
)

// Plugin origins in the list.
const (
	// OriginCore is a core plugin this Marmot release pins.
	OriginCore = "core"
	// OriginIndex is a core plugin released after this Marmot, which the signed plugin index lists for it.
	OriginIndex = "index"
	// OriginLocal is a plugin from the local plugins directory.
	OriginLocal = "local"
	// OriginCommunity is an approved community plugin.
	OriginCommunity = "community"
)

// PluginInfo is a plugin's metadata with a summary of what it brings, read from that metadata so the gallery and the new pipeline form can say it without each plugin repeating it. A plugin that is not installed carries only what the gallery shows: its settings, config_spec, come from the plugin itself once it is installed.
type PluginInfo struct {
	pluginsdk.Meta
	// Catalogs names the kinds of asset the plugin documents, in the order it lists them.
	Catalogs []string `json:"catalogs"`
	// ProducesLineage reports whether the plugin says it discovers lineage between assets.
	ProducesLineage bool `json:"produces_lineage"`
	// ChecksTables reports whether Marmot can count what the tables of the plugin's sources hold, which it does for those that answer queries unless check_tables is off.
	ChecksTables bool `json:"checks_tables,omitempty"`
	// State is installed, available (installing it is one request away) or unavailable (this server cannot install it; Error says why).
	State string `json:"state" enums:"installed,available,unavailable"`
	// Origin is core, index, local or community.
	Origin string `json:"origin" enums:"core,index,local,community"`
	// Error is why the plugin cannot be installed, or the last failure installing it.
	Error string `json:"error,omitempty"`
} // @name PluginInfo

// summarise builds an installed plugin's entry from its metadata.
func summarise(meta pluginsdk.Meta) PluginInfo {
	s := install.Summarise(meta)
	return PluginInfo{Meta: meta, Catalogs: s.Catalogs, ProducesLineage: s.ProducesLineage, ChecksTables: dataquery.ChecksTables(meta.ID), State: StateInstalled}
}

// fromCatalog builds the entry of a core plugin that is not installed on this replica from what the catalog says of it.
func fromCatalog(e updates.CatalogEntry) PluginInfo {
	meta := pluginsdk.Meta{ID: e.ID, Name: e.ID}
	info := PluginInfo{Catalogs: []string{}, ChecksTables: dataquery.ChecksTables(e.ID), State: StateAvailable, Origin: OriginCore, Error: e.Error}
	if e.Source == updates.CatalogIndex {
		info.Origin = OriginIndex
	}
	if s := e.Summary; s != nil {
		meta.Name, meta.Description, meta.Icon, meta.Category, meta.Status = s.Name, s.Description, s.Icon, s.Category, s.Status
		meta.Features, meta.SupportsQuery = s.Features, s.SupportsQuery
		if s.Catalogs != nil {
			info.Catalogs = s.Catalogs
		}
		info.ProducesLineage = s.ProducesLineage
	}
	if e.Unavailable != "" {
		info.State, info.Error = StateUnavailable, e.Unavailable
	}
	info.Meta = meta
	return info
}

// origin says where a registered plugin came from.
func (h *Handler) origin(id string) string {
	switch {
	case plugin.IsCommunityID(id):
		return OriginCommunity
	case install.HasLocalOverride(id):
		return OriginLocal
	}
	if m, err := install.CoreManifest(); err == nil {
		if _, ok := m.Plugins[id]; ok {
			return OriginCore
		}
	}
	if h.versions != nil && h.versions.Installed(id) {
		return OriginIndex
	}
	return OriginLocal
}

// @Summary List plugins
// @Description Every plugin this server can run: those installed, with their full metadata, and core plugins it can install, with what the gallery shows of them.
// @Tags plugins
// @Produce json
// @Success 200 {object} ListPluginsResponse
// @ID getPlugins
// @Router /api/v1/plugins [get]
func (h *Handler) listPlugins(w http.ResponseWriter, r *http.Request) {
	metas := plugin.GetRegistry().List()
	plugins := make([]PluginInfo, 0, len(metas))
	registered := map[string]bool{}
	for _, meta := range metas {
		if source, err := plugin.GetRegistry().GetSource(meta.ID); err == nil {
			if community, ok := source.(*plugin.CommunitySource); ok {
				meta.SignIn = community.OfferedSignIn()
			}
		}
		info := summarise(meta)
		info.Origin = h.origin(meta.ID)
		plugins = append(plugins, info)
		registered[meta.ID] = true
	}

	if h.versions != nil {
		catalog, err := h.versions.Catalog(r.Context())
		if err != nil {
			log.Error().Err(err).Msg("Failed to read the plugin catalog")
		}
		for _, e := range catalog {
			if !registered[e.ID] {
				plugins = append(plugins, fromCatalog(e))
			}
		}
	} else if m, err := install.CoreManifest(); err == nil {
		// Without the version manager nothing can be installed on demand; this server installed every pinned plugin at startup instead.
		for id, pin := range m.Plugins {
			if !registered[id] {
				info := fromCatalog(updates.CatalogEntry{ID: id, Source: updates.CatalogRelease, Summary: pin.Summary})
				info.State, info.Error = StateUnavailable, "Installing plugins is unavailable on this server"
				plugins = append(plugins, info)
			}
		}
	}
	sort.SliceStable(plugins, func(i, j int) bool { return plugins[i].ID < plugins[j].ID })

	common.RespondJSON(w, http.StatusOK, ListPluginsResponse{
		Plugins: plugins,
		Loading: !plugin.GetLoadState().Ready(),
	})
}

// AWSCredentialStatus is the response for
// GET /api/v1/plugins/aws/credentials/status. The UI calls that
// endpoint while a user configures an AWS-based plugin (S3, Glue, and
// so on) to show whether the Marmot server already has AWS credentials
// in its environment: it tells the user up front whether "use default
// credentials" will work or whether they need to enter keys. The check
// itself is pluginsdk.DetectAWSCredentials, which walks the same
// credential chain the AWS plugins use when they connect. This local
// struct exists so the API response schema is owned here; the SDK type
// can change shape without silently changing our API.
type AWSCredentialStatus struct {
	Available bool     `json:"available"`
	Sources   []string `json:"sources"`
	Error     string   `json:"error,omitempty"`
} // @name AWSCredentialStatus

// @Summary Get AWS credential detection status
// @Description Detects if AWS credentials are available from environment or config files
// @Tags plugins
// @Produce json
// @Success 200 {object} AWSCredentialStatus
// @ID getPluginsAwsCredentialsStatus
// @Router /api/v1/plugins/aws/credentials/status [get]
func (h *Handler) awsCredentialStatus(w http.ResponseWriter, r *http.Request) {
	ctx := context.Background()
	status := pluginsdk.DetectAWSCredentials(ctx)
	common.RespondJSON(w, http.StatusOK, AWSCredentialStatus{
		Available: status.Available,
		Sources:   status.Sources,
		Error:     status.Error,
	})
}
