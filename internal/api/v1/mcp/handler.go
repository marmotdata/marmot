package mcp

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataproduct"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/mcp"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	mcpServer   *mcp.Server
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(
	assetService asset.Service,
	glossaryService mcp.GlossaryService,
	userService user.Service,
	teamService *team.Service,
	dataProductService dataproduct.Service,
	lineageService lineage.Service,
	searchService search.Service,
	queryService dataquery.Service,
	authService auth.Service,
	config *config.Config,
	lookupsRecorder lookups.Recorder,
	knowledgeService mcp.KnowledgeService,
	docsService mcp.DocsService,
) *Handler {
	teamAdapter := &teamServiceAdapter{teamService: teamService}
	return &Handler{
		mcpServer:   mcp.NewServer(assetService, glossaryService, userService, teamAdapter, dataProductService, lineageService, searchService, queryService, config, lookupsRecorder, knowledgeService, docsService),
		userService: userService,
		authService: authService,
		config:      config,
	}
}

// WithSignals passes the staleness check through to the MCP tools.
func (h *Handler) WithSignals(signals mcp.StaleChecker) *Handler {
	h.mcpServer.WithSignals(signals)
	return h
}

// WithNotes passes what makes knowledge entries through to create_knowledge.
func (h *Handler) WithNotes(n mcp.Notes) *Handler {
	h.mcpServer.WithNotes(n)
	return h
}

// WithSourceTexts passes the texts that plugins brought through to fetch and read_knowledge.
func (h *Handler) WithSourceTexts(t mcp.SourceTexts) *Handler {
	h.mcpServer.WithSourceTexts(t)
	return h
}

// WithColumnWords passes what people wrote of tables' columns through to the MCP tools.
func (h *Handler) WithColumnWords(marks sensitivity.FieldMarks) *Handler {
	h.mcpServer.WithColumnWords(marks)
	return h
}

// WithSight passes which assets each caller may view through to the MCP tools.
func (h *Handler) WithSight(sees func(auth.Principal) tablefacts.Sees) *Handler {
	h.mcpServer.WithSight(sees)
	return h
}

// WithLinks passes the links between assets of different sources through to the MCP tools.
func (h *Handler) WithLinks(links mcp.LinkReader) *Handler {
	h.mcpServer.WithLinks(links)
	return h
}

// WithLineage passes the reader of lineage with those links in it through to the MCP tools.
func (h *Handler) WithLineage(around mcp.LineageReader) *Handler {
	h.mcpServer.WithLineage(around)
	return h
}

// WithAnswers passes the service that counts across the catalog through to the MCP tools.
func (h *Handler) WithAnswers(a mcp.Answerer) *Handler {
	h.mcpServer.WithAnswers(a)
	return h
}

// WithMeasured passes what Marmot counted in tables' columns through to the MCP tools.
func (h *Handler) WithMeasured(measured *tablefacts.Reader) *Handler {
	h.mcpServer.WithMeasured(measured)
	return h
}

// WithActivity passes the services behind the activity tools, such as pipeline runs and recent items, through to the MCP server.
func (h *Handler) WithActivity(a mcp.Activity) *Handler {
	h.mcpServer.WithActivity(a)
	return h
}

// WithLand passes the places of the catalog through to the MCP tools.
func (h *Handler) WithLand(l mcp.Land) *Handler {
	h.mcpServer.WithLand(l)
	return h
}

// WithLearned passes what Marmot worked out by itself through to the MCP tools.
func (h *Handler) WithLearned(l mcp.Learned) *Handler {
	h.mcpServer.WithLearned(l)
	return h
}

// WithActions offers the tools of pipelines' plugins to callers who may use them.
func (h *Handler) WithActions(a *mcp.ActionTools) *Handler {
	h.mcpServer.WithActions(a)
	return h
}

// readsCatalog tells an MCP client why it cannot connect, which it shows to the person setting it up.
const readsCatalog = "MCP needs a role that can read the catalog, such as user, which an administrator can give you."

func (h *Handler) Routes() []common.Route {
	return []common.Route{
		{
			Path:    "/api/v1/mcp",
			Method:  http.MethodOptions,
			Handler: h.handleMCP,
		},
		{
			Path:    "/api/v1/mcp",
			Method:  http.MethodGet,
			Handler: h.handleMCP,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermissionOr(h.userService, "assets", "view", readsCatalog),
				common.RequirePermissionOr(h.userService, "glossary", "view", readsCatalog),
				common.RequirePermissionOr(h.userService, "teams", "view", readsCatalog),
			},
		},
		{
			Path:    "/api/v1/mcp",
			Method:  http.MethodPost,
			Handler: h.handleMCP,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermissionOr(h.userService, "assets", "view", readsCatalog),
				common.RequirePermissionOr(h.userService, "glossary", "view", readsCatalog),
				common.RequirePermissionOr(h.userService, "teams", "view", readsCatalog),
			},
		},
	}
}

// WithTasks passes the agents Marmot runs, and the changes they ask for, through to the MCP tools. Either may be nil on an instance without them.
func (h *Handler) WithTasks(svc mcp.TaskService, changes mcp.TaskChanges) *Handler {
	h.mcpServer.WithTasks(svc, changes)
	return h
}
