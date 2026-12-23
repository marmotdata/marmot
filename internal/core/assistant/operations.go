package assistant

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Effect is what calling an operation does.
type Effect string

const (
	// EffectRead changes nothing and runs as soon as the model asks.
	EffectRead Effect = "read"
	// EffectChange changes something and waits for the person to approve.
	EffectChange Effect = "change"
	// EffectRemove deletes something. It waits for approval like a change, and approving it also needs a recent sign-in.
	EffectRemove Effect = "remove"
)

// Group is what people ask for, which is how the operations are listed to the model.
type Group string

// The groups, in the order the system prompt lists them.
const (
	GroupMine      Group = "My work and attention"
	GroupHealth    Group = "Catalogue health and numbers"
	GroupPipelines Group = "Pipelines and runs"
	GroupAgents    Group = "Agents Marmot runs, their runs and the changes they asked for"
	GroupQueries   Group = "Queries"
	GroupEditing   Group = "Editing assets, docs, glossary and products"
	GroupSettings  Group = "My settings"
)

// groupOrder is the order groups are listed in.
var groupOrder = []Group{GroupMine, GroupHealth, GroupPipelines, GroupAgents, GroupQueries, GroupEditing, GroupSettings}

// AllowedOperation is one API operation the assistant may call. Name is how the model refers to it: the spec's operation ID where it has one. UseWhen is the hand-written line the model reads instead of the spec's summary, Keywords are extra words people use for it (matched against what they write) and Alias names the model may write for it instead. Covered names the catalog tool that already answers what the operation reads, so it is left out of the index and the hints but stays callable.
type AllowedOperation struct {
	Name string
	// Step is what the panel says once the operation has run, in the past tense, such as "Looked at your assets". {name} is the name of what it found. Empty says "Looked something up", and HideStep leaves out housekeeping no one needs to see.
	Step     string
	HideStep bool
	Method   string
	Path     string
	Effect   Effect
	Group    Group
	UseWhen  string
	Keywords string
	Alias    []string
	Covered  string
}

// allowList is every operation the assistant may call, and nothing else. It starts with reading the catalog and with the everyday edits people make to it. Left out on purpose, so a person makes them in the UI: anything that grants or removes access (users, roles, service accounts, sign-in and API keys, and team membership, since access can be granted to a team), anything holding or reaching a secret (model connections, integrations, plugins and ingestion schedules) and what is usually managed as code (ingestion, asset rules and admin settings). Adding an operation is a decision: check its handler, then run make swagger.
var allowList = []AllowedOperation{
	// My work and attention
	{Name: "getUsersMe", Method: "GET", Path: "/api/v1/users/me", Effect: EffectRead, Group: GroupMine,
		UseWhen: "who I am: my name, roles and teams", Keywords: "me profile whoami role roles account permissions", Alias: []string{"whoami", "me"}, HideStep: true},
	{Name: "listRecentItems", Method: "GET", Path: "/api/v1/users/me/recent", Effect: EffectRead, Group: GroupMine,
		UseWhen: "what I opened or looked at recently", Keywords: "recent recently opened viewed visited last looked was working", Alias: []string{"recent_items"}, Step: "Looked at what you opened recently"},
	{Name: "getAssetsMyAssets", Method: "GET", Path: "/api/v1/assets/my-assets", Effect: EffectRead, Group: GroupMine,
		UseWhen: "the assets I or my teams own", Keywords: "my mine own owned assets tables description undocumented", Step: "Looked at your assets"},
	{Name: "getKnowledgeEntries", Method: "GET", Path: "/api/v1/knowledge/entries", Effect: EffectRead, Group: GroupMine,
		UseWhen: "knowledge entries by status, owner or review date: review_due=true for reviews that are due, mine=true for mine (search_knowledge finds them by meaning)", Keywords: "knowledge review reviews due overdue draft policies decisions runbooks entries mine", Step: "Looked at knowledge entries"},

	// Catalogue health and numbers
	{Name: "getAssetsStale", Method: "GET", Path: "/api/v1/assets/stale", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "stale assets, whose pipeline has stopped refreshing them, stalest first", Keywords: "stale outdated old freshness fresh refreshed updated date", Alias: []string{"stale_assets"}, Step: "Checked for stale assets"},
	{Name: "getAssetsSummary", Method: "GET", Path: "/api/v1/assets/summary", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "how many assets there are of each type", Keywords: "how many count number types summary", Step: "Counted assets"},
	{Name: "getMetricsAssetsTotal", Method: "GET", Path: "/api/v1/metrics/assets/total", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "the total number of assets in the catalogue", Keywords: "how many total count number size catalogue catalog", Step: "Counted assets"},
	{Name: "getMetricsAssetsByType", Method: "GET", Path: "/api/v1/metrics/assets/by-type", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "asset counts by type, such as tables or topics", Keywords: "how many count breakdown type types metrics", Step: "Counted assets"},
	{Name: "getMetricsAssetsByProvider", Method: "GET", Path: "/api/v1/metrics/assets/by-provider", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "asset counts by provider, such as PostgreSQL or Kafka", Keywords: "how many count breakdown provider providers source sources metrics", Step: "Counted assets"},
	{Name: "getMetricsAssetsByOwner", Method: "GET", Path: "/api/v1/metrics/assets/by-owner", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "asset counts by owner, and how many have no owner", Keywords: "how many count breakdown owner owners unowned ownership metrics", Step: "Counted assets"},
	{Name: "getMetricsTopAssets", Method: "GET", Path: "/api/v1/metrics/top-assets", Effect: EffectRead, Group: GroupHealth,
		UseWhen: "the most viewed or most popular assets", Keywords: "popular top most viewed used views usage metrics", Step: "Looked at the most viewed assets"},

	// Pipelines and runs
	{Name: "getRuns", Method: "GET", Path: "/api/v1/runs", Effect: EffectRead, Group: GroupPipelines,
		UseWhen: "pipeline runs, by pipeline name or status: statuses=failed for failures", Keywords: "pipeline pipelines run runs failed failing failure broken error ingestion sync", Step: "Checked pipeline runs"},
	{Name: "getRunsID", Method: "GET", Path: "/api/v1/runs/{id}", Effect: EffectRead, Group: GroupPipelines,
		UseWhen: "one pipeline run in full, with its error", Keywords: "run error failure why", Step: "Looked at a pipeline run"},
	{Name: "getIngestionRuns", Method: "GET", Path: "/api/v1/ingestion/runs", Effect: EffectRead, Group: GroupPipelines,
		UseWhen: "scheduled pipeline jobs: status=failed for failures, schedule_id for one pipeline", Keywords: "pipeline pipelines job jobs schedule scheduled failed failing ingestion", Step: "Checked pipeline runs"},
	{Name: "getIngestionRunsID", Method: "GET", Path: "/api/v1/ingestion/runs/{id}", Effect: EffectRead, Group: GroupPipelines,
		UseWhen: "one scheduled pipeline job in full, with its log", Keywords: "job log error", Step: "Looked at a pipeline run"},
	{Name: "getAssetsIDRunHistory", Method: "GET", Path: "/api/v1/assets/run-history/{id}", Effect: EffectRead, Group: GroupPipelines,
		UseWhen: "the runs that last refreshed one asset", Keywords: "asset run history refreshed last updated", Step: "Checked the asset's runs"},

	// Agents. Only reads: a person makes, changes, runs, pauses and deletes one, and draft_agent has them save what it drafts
	{Name: "getTaskOverview", Method: "GET", Path: "/api/v1/tasks/overview", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "what is happening with agents: changes waiting for my approval, what runs now and next", Keywords: "agents agent task tasks overview happening running next automation", Step: "Checked on agents"},
	{Name: "listTasks", Method: "GET", Path: "/api/v1/tasks", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "the agents there are, searched by name or mine=true for mine", Keywords: "agents agent task tasks list automations scheduled mine paused", Step: "Looked at agents"},
	{Name: "getTask", Method: "GET", Path: "/api/v1/tasks/{id}", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "one agent with its instructions, when it runs and its latest result", Keywords: "agent task result instructions", Step: "Found {name}"},
	{Name: "listTaskRuns", Method: "GET", Path: "/api/v1/tasks/{id}/runs", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "one agent's runs", Keywords: "agent task runs history", Step: "Looked at the agent's runs"},
	{Name: "getTaskRun", Method: "GET", Path: "/api/v1/task-runs/{id}", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "one run of an agent in full, with its result, its steps and why it failed", Keywords: "agent task run result steps failed why", Step: "Looked at an agent's run"},
	{Name: "listTaskResults", Method: "GET", Path: "/api/v1/task-runs", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "what agents found lately, newest first: mine=true for my agents, attention=true for failures", Keywords: "agent agents task tasks results found finished latest week", Step: "Checked what agents found"},
	{Name: "listTaskProposals", Method: "GET", Path: "/api/v1/task-proposals", Effect: EffectRead, Group: GroupAgents,
		UseWhen: "the changes one agent asked for, by its id as task_id (getTaskOverview has those waiting for my approval)", Keywords: "agent proposal proposals proposed change changes asked", Step: "Checked what the agent asked to change"},

	// Saved queries and the query log (running a query goes through the catalog tools)
	{Name: "listSavedQueries", Method: "GET", Path: "/api/v1/query/saved", Effect: EffectRead, Group: GroupQueries,
		UseWhen: "my saved queries", Keywords: "saved query queries sql my", Step: "Looked at your saved queries"},
	{Name: "getSavedQuery", Method: "GET", Path: "/api/v1/query/saved/{id}", Effect: EffectRead, Group: GroupQueries,
		UseWhen: "one saved query with its SQL", Keywords: "saved query sql", Step: "Found {name}"},
	{Name: "getQueryHistory", Method: "GET", Path: "/api/v1/query/history", Effect: EffectRead, Group: GroupQueries,
		UseWhen: "queries that ran, newest first: mine=true for mine, outcome=failed or denied", Keywords: "query queries history log ran run last recent sql failed denied audit", Step: "Checked query history"},
	{Name: "createSavedQuery", Method: "POST", Path: "/api/v1/query/saved", Effect: EffectChange, Group: GroupQueries,
		UseWhen: "save a query to run again", Keywords: "save query sql"},
	{Name: "updateSavedQuery", Method: "PUT", Path: "/api/v1/query/saved/{id}", Effect: EffectChange, Group: GroupQueries,
		UseWhen: "change a saved query", Keywords: "update edit saved query sql"},
	{Name: "deleteSavedQuery", Method: "DELETE", Path: "/api/v1/query/saved/{id}", Effect: EffectRemove, Group: GroupQueries,
		UseWhen: "delete a saved query", Keywords: "delete remove saved query"},

	// Editing assets, docs, glossary and products, with the reads a change needs
	{Name: "getAssetsLookupTypeServiceName", Method: "GET", Path: "/api/v1/assets/lookup/{type}/{service}/{name}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "an asset's id, which changes need, from the type, service and name of an asset page", Keywords: "asset id lookup this page", Step: "Found {name}"},
	{Name: "getMRNResolve", Method: "GET", Path: "/api/v1/mrn/resolve", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "the id a change needs, from an MRN that search or fetch returned", Keywords: "mrn id resolve", Step: "Found {name}"},
	{Name: "getOwnersSearch", Method: "GET", Path: "/api/v1/owners/search", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "a user's or team's id, to set them as an owner", Keywords: "owner owners user team person find id", Step: "Looked up people and teams"},
	{Name: "putAssetsID", Method: "PUT", Path: "/api/v1/assets/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change an asset's description or other fields; a description goes in user_description, since description is what its source says and the next run of the source puts it back", Keywords: "update edit describe description asset set"},
	{Name: "postAssetsOwners", Method: "POST", Path: "/api/v1/assets/owners/", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "make a person or team an owner of an asset, beside any it has: owner_id is me, a username, a team's name or an id", Keywords: "owner owners own ownership asset add set make assign give take responsible"},
	{Name: "deleteAssetsOwners", Method: "DELETE", Path: "/api/v1/assets/owners/", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "take a person or team off an asset's owners: owner_id as for postAssetsOwners", Keywords: "owner owners own ownership asset remove unassign"},
	{Name: "postAssetsTagsID", Method: "POST", Path: "/api/v1/assets/tags/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "add a tag to an asset, such as pii", Keywords: "tag tags add label mark pii"},
	{Name: "deleteAssetsTagsID", Method: "DELETE", Path: "/api/v1/assets/tags/{id}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "remove a tag from an asset", Keywords: "untag remove tag delete"},
	{Name: "getAssetsSuggestionsTags", Method: "GET", Path: "/api/v1/assets/suggestions/tags", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "tags already in use, to reuse one", Keywords: "tags existing suggest", Step: "Checked the tags in use"},
	{Name: "getAssetsTermsID", Method: "GET", Path: "/api/v1/assets/terms/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "an asset's glossary terms, before changing them", Keywords: "terms glossary asset", Step: "Checked the asset's glossary terms"},
	{Name: "postAssetsTermsID", Method: "POST", Path: "/api/v1/assets/terms/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "link glossary terms to an asset", Keywords: "link term terms glossary add asset"},
	{Name: "deleteAssetsTermsID", Method: "DELETE", Path: "/api/v1/assets/terms/{id}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "unlink a glossary term from an asset", Keywords: "unlink remove term glossary"},
	{Name: "getAssetsFieldAnnotationsID", Method: "GET", Path: "/api/v1/assets/field-annotations/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "the markers on an asset's columns: personal data, certified, edited descriptions", Keywords: "field fields column columns annotation annotations personal pii certified schema", Step: "Checked the asset's columns"},
	{Name: "putAssetsFieldAnnotationsID", Method: "PUT", Path: "/api/v1/assets/field-annotations/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "mark one column of a table, not the table itself, as personal data or certified, or describe a column", Keywords: "field column columns annotate annotation personal pii certified sensitive describe mark"},
	{Name: "getAssetsDocumentationMrn", Method: "GET", Path: "/api/v1/assets/documentation/{mrn}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "documentation plugins attached to an asset, such as a dbt model's", Keywords: "dbt documentation plugin docs", Step: "Read the asset's documentation"},
	{Name: "getDocsEntityPages", Method: "GET", Path: "/api/v1/docs/entity/{entityType}/{entityId}/pages", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "the documentation pages written for an asset or data product", Keywords: "docs doc documentation page pages wiki written", Step: "Looked at the documentation pages"},
	{Name: "getDocsEntitySearch", Method: "GET", Path: "/api/v1/docs/entity/{entityType}/{entityId}/search", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "search one asset's or data product's documentation pages", Keywords: "docs documentation search pages", Step: "Searched the documentation"},
	{Name: "getDocsPage", Method: "GET", Path: "/api/v1/docs/pages/{pageId}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "one documentation page with its content", Keywords: "docs page content read", Step: "Found {name}"},
	{Name: "postDocsEntityPages", Method: "POST", Path: "/api/v1/docs/entity/{entityType}/{entityId}/pages", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "write a new documentation page for an asset or data product", Keywords: "write create add docs documentation page"},
	{Name: "putDocsPage", Method: "PUT", Path: "/api/v1/docs/pages/{pageId}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a documentation page's title or content", Keywords: "edit update docs documentation page"},
	{Name: "putDocsPageMove", Method: "PUT", Path: "/api/v1/docs/pages/{pageId}/move", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "move a documentation page", Keywords: "move docs page"},
	{Name: "deleteDocsPage", Method: "DELETE", Path: "/api/v1/docs/pages/{pageId}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "delete a documentation page", Keywords: "delete remove docs page"},
	{Name: "postGlossary", Method: "POST", Path: "/api/v1/glossary/", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "add a glossary term", Keywords: "create add new glossary term define definition"},
	{Name: "putGlossaryID", Method: "PUT", Path: "/api/v1/glossary/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a glossary term's name or definition", Keywords: "edit update glossary term definition"},
	{Name: "getGlossaryChildrenID", Method: "GET", Path: "/api/v1/glossary/children/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "the terms under a glossary term", Keywords: "glossary children child terms under", Step: "Looked at the terms under it"},
	{Name: "getGlossaryRelatedID", Method: "GET", Path: "/api/v1/glossary/related/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "the terms related to a glossary term", Keywords: "glossary related terms", Step: "Looked at related terms"},
	{Name: "getGlossarySuggestedAssetsID", Method: "GET", Path: "/api/v1/glossary/suggested-assets/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "assets that mention a glossary term but are not linked to it yet", Keywords: "glossary suggest suggested assets unlinked link", Step: "Looked for assets that mention the term"},
	{Name: "postGlossaryRelatedID", Method: "POST", Path: "/api/v1/glossary/related/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "relate two glossary terms", Keywords: "relate related glossary terms"},
	{Name: "deleteGlossaryRelatedIDRelatedID", Method: "DELETE", Path: "/api/v1/glossary/related/{id}/{related_id}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "unrelate two glossary terms", Keywords: "unrelate glossary terms remove"},
	{Name: "deleteGlossaryID", Method: "DELETE", Path: "/api/v1/glossary/{id}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "delete a glossary term", Keywords: "delete remove glossary term"},
	{Name: "getKnowledgeKinds", Method: "GET", Path: "/api/v1/knowledge/kinds", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "the kinds of knowledge entry and their fields, before writing one", Keywords: "knowledge kinds kind fields", Step: "Checked the kinds of knowledge entry"},
	{Name: "postKnowledgeEntry", Method: "POST", Path: "/api/v1/knowledge/entries", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "write a new knowledge entry, such as what was decided, a policy, a runbook or a fact", Keywords: "write down note record save keep create add new knowledge entry decision decided agreed policy runbook guide fact incident remember"},
	{Name: "putKnowledgeEntry", Method: "PUT", Path: "/api/v1/knowledge/entries/{asset_id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a knowledge entry's fields or write-up", Keywords: "edit update knowledge entry policy runbook"},
	{Name: "postKnowledgeEntryReviewed", Method: "POST", Path: "/api/v1/knowledge/entries/{asset_id}/reviewed", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "mark a knowledge entry reviewed", Keywords: "review reviewed mark knowledge"},
	{Name: "postKnowledgeEntryStatus", Method: "POST", Path: "/api/v1/knowledge/entries/{asset_id}/status", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a knowledge entry's status, such as to in force", Keywords: "status publish knowledge entry"},
	{Name: "getLineageDirectID", Method: "GET", Path: "/api/v1/lineage/direct/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "one lineage edge drawn by hand", Keywords: "lineage edge", Step: "Looked at a lineage edge"},
	{Name: "postLineageDirect", Method: "POST", Path: "/api/v1/lineage/direct", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "draw lineage between two assets by hand", Keywords: "add lineage edge connect feeds upstream downstream"},
	{Name: "deleteLineageDirectID", Method: "DELETE", Path: "/api/v1/lineage/direct/{id}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "remove a lineage edge drawn by hand", Keywords: "remove delete lineage edge"},
	{Name: "getProductsResolvedAssetsID", Method: "GET", Path: "/api/v1/products/resolved-assets/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "every asset in a data product, added by hand or by rule", Keywords: "product assets members contains", Step: "Looked at the data product's assets"},
	{Name: "getProductsRulesID", Method: "GET", Path: "/api/v1/products/rules/{id}", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "a data product's membership rules", Keywords: "product rules rule membership", Step: "Looked at the data product's rules"},
	{Name: "postProductsRulePreview", Method: "POST", Path: "/api/v1/products/rule-preview", Effect: EffectRead, Group: GroupEditing,
		UseWhen: "which assets a membership rule would match, before adding it", Keywords: "product rule preview match", Step: "Previewed a membership rule"},
	{Name: "postProducts", Method: "POST", Path: "/api/v1/products/", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "create a data product", Keywords: "create new data product"},
	{Name: "putProductsID", Method: "PUT", Path: "/api/v1/products/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a data product's name, description or owners", Keywords: "edit update data product description owners"},
	{Name: "postProductsAssetsID", Method: "POST", Path: "/api/v1/products/assets/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "add assets to a data product", Keywords: "add asset assets data product"},
	{Name: "deleteProductsAssetsIDAssetID", Method: "DELETE", Path: "/api/v1/products/assets/{id}/{assetId}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "remove an asset added by hand from a data product", Keywords: "remove asset data product"},
	{Name: "postProductsRulesID", Method: "POST", Path: "/api/v1/products/rules/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "add a membership rule to a data product", Keywords: "add rule data product membership"},
	{Name: "putProductsRulesIDRuleID", Method: "PUT", Path: "/api/v1/products/rules/{id}/{ruleId}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a data product's membership rule", Keywords: "edit rule data product"},
	{Name: "deleteProductsRulesIDRuleID", Method: "DELETE", Path: "/api/v1/products/rules/{id}/{ruleId}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "remove a data product's membership rule", Keywords: "delete rule data product"},
	{Name: "deleteProductsID", Method: "DELETE", Path: "/api/v1/products/{id}", Effect: EffectRemove, Group: GroupEditing,
		UseWhen: "delete a data product", Keywords: "delete remove data product"},
	{Name: "postTeams", Method: "POST", Path: "/api/v1/teams", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "create a team, without members", Keywords: "create new team"},
	{Name: "putTeamsID", Method: "PUT", Path: "/api/v1/teams/{id}", Effect: EffectChange, Group: GroupEditing,
		UseWhen: "change a team's name or description", Keywords: "edit update team description"},

	// My settings
	{Name: "putUsersPreferences", Method: "PUT", Path: "/api/v1/users/preferences", Effect: EffectChange, Group: GroupSettings,
		UseWhen: "change my preferences: the theme (light, dark or auto; Peat is dark) or the language", Keywords: "preferences preference theme dark light auto peat mode language settings appearance"},
	{Name: "postNotificationsItemIDMarkUnread", Method: "POST", Path: "/api/v1/notifications/item/{id}/mark-unread", Effect: EffectChange, Group: GroupSettings,
		UseWhen: "mark a notification unread", Keywords: "notification notifications unread"},

	// Reads the catalog tools already answer: callable, but left out of the index and the hints
	{Name: "getSearch", Method: "GET", Path: "/api/v1/search", Effect: EffectRead, Covered: "search", Step: "Searched the catalog"},
	{Name: "getAssetsSearch", Method: "GET", Path: "/api/v1/assets/search", Effect: EffectRead, Covered: "search", Step: "Searched the catalog"},
	{Name: "getAssetsID", Method: "GET", Path: "/api/v1/assets/{id}", Effect: EffectRead, Covered: "fetch", Step: "Found {name}"},
	{Name: "getAssetsQualifiedNameQualifiedName", Method: "GET", Path: "/api/v1/assets/qualified-name/{name}", Effect: EffectRead, Covered: "fetch", Step: "Found {name}"},
	{Name: "getAssetsByGlossaryTermTermID", Method: "GET", Path: "/api/v1/assets/by-glossary-term/{term_id}", Effect: EffectRead, Covered: "fetch", Step: "Looked at the term's assets"},
	{Name: "getGlossaryList", Method: "GET", Path: "/api/v1/glossary/list", Effect: EffectRead, Covered: "search", Step: "Looked at the glossary"},
	{Name: "getGlossarySearch", Method: "GET", Path: "/api/v1/glossary/search", Effect: EffectRead, Covered: "search", Step: "Searched the glossary"},
	{Name: "getGlossaryID", Method: "GET", Path: "/api/v1/glossary/{id}", Effect: EffectRead, Covered: "fetch", Step: "Found {name}"},
	{Name: "getKnowledgeEntry", Method: "GET", Path: "/api/v1/knowledge/entries/{asset_id}", Effect: EffectRead, Covered: "read_knowledge", Step: "Read a knowledge entry"},
	{Name: "getKnowledgeAbout", Method: "GET", Path: "/api/v1/knowledge/about/{asset_id}", Effect: EffectRead, Covered: "search_knowledge", Step: "Looked at knowledge about it"},
	{Name: "getLineageAssetsID", Method: "GET", Path: "/api/v1/lineage/assets/{id}", Effect: EffectRead, Covered: "get_lineage", Step: "Checked lineage"},
	{Name: "getProductsList", Method: "GET", Path: "/api/v1/products/list", Effect: EffectRead, Covered: "search", Step: "Looked at data products"},
	{Name: "getProductsSearch", Method: "GET", Path: "/api/v1/products/search", Effect: EffectRead, Covered: "search", Step: "Searched data products"},
	{Name: "getProductsID", Method: "GET", Path: "/api/v1/products/{id}", Effect: EffectRead, Covered: "fetch", Step: "Found {name}"},
	{Name: "getTeams", Method: "GET", Path: "/api/v1/teams", Effect: EffectRead, Covered: "search", Step: "Looked at teams"},
	{Name: "getTeamsID", Method: "GET", Path: "/api/v1/teams/{id}", Effect: EffectRead, Covered: "fetch", Step: "Found {name}"},
	{Name: "getTeamsIDMembers", Method: "GET", Path: "/api/v1/teams/{id}/members", Effect: EffectRead, Covered: "fetch", Step: "Looked at the team's members"},
}

// RegisterOperations adds operations of an API a distribution serves beside Marmot's own, each under a group of its own or one of Marmot's. Call it from an init function in this package or one gen imports, so make swagger describes them: an operation operations.json lacks cannot be called.
func RegisterOperations(ops ...AllowedOperation) {
	for _, op := range ops {
		if op.Group != "" && !slices.Contains(groupOrder, op.Group) {
			groupOrder = append(groupOrder, op.Group)
		}
	}
	allowList = append(allowList, ops...)
}

// Param is one path or query parameter.
type Param struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Type        string `json:"type,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
}

// Operation is an API operation the assistant may call, as the spec describes it.
type Operation struct {
	Name        string          `json:"name"`
	Method      string          `json:"method"`
	Path        string          `json:"path"`
	Tag         string          `json:"tag"`
	Summary     string          `json:"summary"`
	Description string          `json:"description,omitempty"`
	Effect      Effect          `json:"effect"`
	Group       Group           `json:"group,omitempty"`
	UseWhen     string          `json:"use_when,omitempty"`
	Keywords    string          `json:"keywords,omitempty"`
	Alias       []string        `json:"alias,omitempty"`
	Covered     string          `json:"covered,omitempty"`
	Step        string          `json:"step,omitempty"`
	HideStep    bool            `json:"hide_step,omitempty"`
	Params      []Param         `json:"params,omitempty"`
	Body        json.RawMessage `json:"body,omitempty"`
}

//go:embed operations.json
var operationsJSON []byte

var (
	loadOnce   sync.Once
	operations map[string]*Operation
	opOrder    []*Operation
	loadErr    error
)

// Operations is every operation the assistant may call, by name.
func Operations() (map[string]*Operation, []*Operation, error) {
	loadOnce.Do(func() {
		var list []*Operation
		if err := json.Unmarshal(operationsJSON, &list); err != nil {
			loadErr = fmt.Errorf("reading operations.json: %w", err)
			return
		}
		operations = make(map[string]*Operation, len(list))
		for _, op := range list {
			operations[op.Name] = op
		}
		opOrder = list
	})
	return operations, opOrder, loadErr
}

// maxSchemaDepth bounds a body schema with its references resolved; past it an object is described only as an object.
const maxSchemaDepth = 4

// BuildIndex describes every operation in the allow list from the API's OpenAPI (Swagger 2) spec. An operation the spec lacks is an error: the list names only what the API serves.
func BuildIndex(spec []byte) ([]byte, error) {
	var doc struct {
		Paths       map[string]map[string]json.RawMessage `json:"paths"`
		Definitions map[string]map[string]any             `json:"definitions"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, fmt.Errorf("reading the spec: %w", err)
	}
	seen := map[string]bool{}
	out := make([]Operation, 0, len(allowList))
	for _, a := range allowList {
		if seen[a.Name] {
			return nil, fmt.Errorf("%s is listed twice", a.Name)
		}
		seen[a.Name] = true
		if (a.Method == "GET") != (a.Effect == EffectRead) && a.Name != "postProductsRulePreview" {
			return nil, fmt.Errorf("%s: only GET reads, and every GET is a read", a.Name)
		}
		if (a.Method == "DELETE") != (a.Effect == EffectRemove) {
			return nil, fmt.Errorf("%s: a DELETE removes, and only a DELETE", a.Name)
		}
		if (a.Covered == "") == (a.Group == "") || (a.Group != "" && a.UseWhen == "") {
			return nil, fmt.Errorf("%s: an operation has a group and a use-when, or names the catalog tool that covers it", a.Name)
		}
		if a.Covered != "" && a.Effect != EffectRead {
			return nil, fmt.Errorf("%s: only a read can be covered by a catalog tool", a.Name)
		}
		raw, ok := doc.Paths[a.Path][strings.ToLower(a.Method)]
		if !ok {
			return nil, fmt.Errorf("%s: the spec has no %s %s", a.Name, a.Method, a.Path)
		}
		var op struct {
			Summary     string   `json:"summary"`
			Description string   `json:"description"`
			Tags        []string `json:"tags"`
			Parameters  []struct {
				Name        string         `json:"name"`
				In          string         `json:"in"`
				Type        string         `json:"type"`
				Required    bool           `json:"required"`
				Description string         `json:"description"`
				Schema      map[string]any `json:"schema"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(raw, &op); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		o := Operation{Name: a.Name, Method: a.Method, Path: a.Path, Summary: op.Summary, Effect: a.Effect,
			Group: a.Group, UseWhen: a.UseWhen, Keywords: a.Keywords, Alias: a.Alias, Covered: a.Covered,
			Step: a.Step, HideStep: a.HideStep}
		if op.Description != op.Summary {
			o.Description = op.Description
		}
		if len(op.Tags) > 0 {
			o.Tag = op.Tags[0]
		}
		for _, p := range op.Parameters {
			switch p.In {
			case "path", "query":
				o.Params = append(o.Params, Param{Name: p.Name, In: p.In, Type: p.Type, Required: p.Required || p.In == "path", Description: p.Description})
			case "body":
				body, err := json.Marshal(resolve(p.Schema, doc.Definitions, 0))
				if err != nil {
					return nil, fmt.Errorf("%s: %w", a.Name, err)
				}
				o.Body = body
			}
		}
		out = append(out, o)
	}
	// Listed by what people ask for, in the allow list's order within a group, with the covered reads last.
	rank := map[Group]int{}
	for i, g := range groupOrder {
		rank[g] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := len(groupOrder), len(groupOrder)
		if r, ok := rank[out[i].Group]; ok {
			ri = r
		}
		if r, ok := rank[out[j].Group]; ok {
			rj = r
		}
		return ri < rj
	})
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, fmt.Errorf("writing the index: %w", err)
	}
	return buf.Bytes(), nil
}

// resolve inlines a schema's references, to depth.
func resolve(schema map[string]any, defs map[string]map[string]any, depth int) map[string]any {
	if schema == nil {
		return nil
	}
	if ref, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/definitions/")
		def, ok := defs[name]
		if !ok || depth >= maxSchemaDepth {
			return map[string]any{"type": "object"}
		}
		return resolve(def, defs, depth+1)
	}
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		switch k {
		case "properties":
			props, _ := v.(map[string]any)
			resolved := make(map[string]any, len(props))
			for name, p := range props {
				if pm, ok := p.(map[string]any); ok {
					resolved[name] = resolve(pm, defs, depth+1)
				}
			}
			out[k] = resolved
		case "items", "additionalProperties":
			if m, ok := v.(map[string]any); ok {
				out[k] = resolve(m, defs, depth+1)
			} else {
				out[k] = v
			}
		case "allOf":
			list, _ := v.([]any)
			resolved := make([]any, 0, len(list))
			for _, item := range list {
				if m, ok := item.(map[string]any); ok {
					resolved = append(resolved, resolve(m, defs, depth+1))
				}
			}
			out[k] = resolved
		case "type", "description", "enum", "format", "required", "example", "maxLength", "minimum", "maximum":
			out[k] = v
		}
	}
	return out
}
