package asana

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

const (
	// maxDescriptionBytes caps notes kept as an asset's one-line description; the whole text goes to documentation.
	maxDescriptionBytes = 512
	// maxDocBytes caps notes kept as documentation.
	maxDocBytes = 64 << 10
)

// Fields asked for on each list. People appear only by display name: user objects are never asked for their email or photo.
const (
	workspaceFields   = "name,is_organization"
	teamFields        = "name,description,visibility,permalink_url"
	projectFields     = "name,notes,archived,privacy_setting,permalink_url,created_at,start_on,due_on,owner.name,team.name,current_status_update.title,created_from_template.name,custom_field_settings.custom_field.name,custom_field_settings.custom_field.resource_subtype,custom_field_settings.custom_field.description,custom_field_settings.custom_field.privacy_setting"
	sectionFields     = "name,created_at"
	portfolioFields   = "name,privacy_setting,permalink_url,created_at,owner.name,current_status_update.title"
	itemFields        = "name,resource_type"
	customFieldFields = "name,description,privacy_setting,resource_subtype,is_formula_field,is_global_to_workspace,enum_options.name,enum_options.enabled"
	goalFields        = "name,notes,privacy_setting,is_workspace_level,start_on,due_on,owner.name,team.name,time_period.display_name"
	relationFields    = "resource_subtype,supporting_resource.name"
	taskFields        = "name,notes,completed,resource_subtype,due_on,permalink_url,created_at,modified_at,assignee.name,tags.name,memberships.project.name,memberships.section.name"
)

// public reports whether everyone in the workspace, or in a portfolio's domain, may see a goal, portfolio or custom field with this privacy setting.
func public(setting string) bool {
	return slices.Contains([]string{"public", "public_with_guests", "public_to_workspace", "public_to_domain"}, setting)
}

// named is Asana's compact form of any object.
type named struct {
	GID          string `json:"gid"`
	Name         string `json:"name"`
	ResourceType string `json:"resource_type"`
}

func (n *named) name() string {
	if n == nil {
		return ""
	}
	return oneLine(n.Name)
}

type workspace struct {
	GID            string `json:"gid"`
	Name           string `json:"name"`
	IsOrganization bool   `json:"is_organization"`
}

type team struct {
	GID          string `json:"gid"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Visibility   string `json:"visibility"`
	PermalinkURL string `json:"permalink_url"`
}

type customFieldSetting struct {
	CustomField *struct {
		GID             string `json:"gid"`
		Name            string `json:"name"`
		ResourceSubtype string `json:"resource_subtype"`
		Description     string `json:"description"`
		PrivacySetting  string `json:"privacy_setting"`
	} `json:"custom_field"`
}

type project struct {
	GID                  string               `json:"gid"`
	Name                 string               `json:"name"`
	Notes                string               `json:"notes"`
	Archived             bool                 `json:"archived"`
	PrivacySetting       string               `json:"privacy_setting"`
	PermalinkURL         string               `json:"permalink_url"`
	CreatedAt            string               `json:"created_at"`
	StartOn              string               `json:"start_on"`
	DueOn                string               `json:"due_on"`
	Owner                *named               `json:"owner"`
	Team                 *named               `json:"team"`
	CurrentStatusUpdate  *statusUpdateRef     `json:"current_status_update"`
	CreatedFromTemplate  *named               `json:"created_from_template"`
	CustomFieldSettings  []customFieldSetting `json:"custom_field_settings"`
	parentMRN, workspace string
	// forTeam says that what the whole team may see may be catalogued.
	forTeam bool
	// teamGID is the team it was listed under.
	teamGID string
}

// statusUpdateRef is the compact form of a status update, which has a title rather than a name.
type statusUpdateRef struct {
	GID   string `json:"gid"`
	Title string `json:"title"`
}

type section struct {
	GID       string `json:"gid"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

type portfolio struct {
	PrivacySetting      string           `json:"privacy_setting"`
	GID                 string           `json:"gid"`
	Name                string           `json:"name"`
	PermalinkURL        string           `json:"permalink_url"`
	CreatedAt           string           `json:"created_at"`
	Owner               *named           `json:"owner"`
	CurrentStatusUpdate *statusUpdateRef `json:"current_status_update"`
}

type customField struct {
	PrivacySetting      string `json:"privacy_setting"`
	GID                 string `json:"gid"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	ResourceSubtype     string `json:"resource_subtype"`
	IsFormulaField      bool   `json:"is_formula_field"`
	IsGlobalToWorkspace bool   `json:"is_global_to_workspace"`
	EnumOptions         []struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	} `json:"enum_options"`
}

type goal struct {
	PrivacySetting   string `json:"privacy_setting"`
	GID              string `json:"gid"`
	Name             string `json:"name"`
	Notes            string `json:"notes"`
	IsWorkspaceLevel bool   `json:"is_workspace_level"`
	StartOn          string `json:"start_on"`
	DueOn            string `json:"due_on"`
	Owner            *named `json:"owner"`
	Team             *named `json:"team"`
	TimePeriod       *struct {
		DisplayName string `json:"display_name"`
	} `json:"time_period"`
}

type goalRelationship struct {
	GID                string `json:"gid"`
	ResourceSubtype    string `json:"resource_subtype"`
	SupportingResource *named `json:"supporting_resource"`
}

type task struct {
	GID             string       `json:"gid"`
	Name            string       `json:"name"`
	Notes           string       `json:"notes"`
	Completed       bool         `json:"completed"`
	ResourceSubtype string       `json:"resource_subtype"`
	DueOn           string       `json:"due_on"`
	PermalinkURL    string       `json:"permalink_url"`
	CreatedAt       string       `json:"created_at"`
	ModifiedAt      string       `json:"modified_at"`
	Assignee        *named       `json:"assignee"`
	Tags            []named      `json:"tags"`
	Memberships     []membership `json:"memberships"`
	// Parent is the task a subtask is under; only the tools ask for it.
	Parent *named `json:"parent"`
}

// projectMember is a user or team a project is shared with.
type projectMember struct {
	Member *named `json:"member"`
}

// membership places a task in a project and one of its sections.
type membership struct {
	Project *named `json:"project"`
	Section *named `json:"section"`
}

// Discover catalogues every workspace the config points at and what it holds. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-asana")
	if err != nil {
		return nil, err
	}
	b := &builder{
		config: config, c: c, result: &pluginsdk.DiscoveryResult{},
		projectMRN: map[string]string{}, portfolioMRN: map[string]string{}, goalMRN: map[string]string{},
		goalName: map[string]string{}, parents: map[string][]string{}, seen: map[string]bool{}, edges: map[string]bool{},
	}

	workspaces, err := listAll[workspace](ctx, c, "/workspaces", url.Values{"opt_fields": {workspaceFields}})
	if err != nil {
		return nil, fmt.Errorf("listing Asana workspaces: %w", err)
	}
	for _, w := range config.Workspaces {
		if !slices.ContainsFunc(workspaces, func(x workspace) bool { return x.GID == w }) {
			log.Warn().Str("workspace", w).Msg("Configured workspace is not one the Asana token can see")
		}
	}
	for _, w := range workspaces {
		if len(config.Workspaces) > 0 && !slices.Contains(config.Workspaces, w.GID) {
			continue
		}
		if err := b.workspace(ctx, w); err != nil {
			return nil, err
		}
	}
	b.finishGoals()
	letGo(ctx, b.result, b.left)
	if len(b.left) > 0 {
		log.Info().Int("items", len(b.left)).Msg("Left out teams, projects, goals, portfolios and custom fields that Asana does not say everyone around them may see")
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Asana discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	c      *client
	result *pluginsdk.DiscoveryResult
	// projectMRN, portfolioMRN and goalMRN resolve Asana IDs to catalogued assets.
	projectMRN   map[string]string
	portfolioMRN map[string]string
	goalMRN      map[string]string
	goalName     map[string]string
	// goalAssets indexes goal assets, to add parent goals once every goal is read.
	goalAssets map[string]int
	// parents holds the catalogued parent goals of each goal.
	parents map[string][]string
	// pending holds goal edges whose ends may be read later.
	pending []pendingEdge
	seen    map[string]bool
	edges   map[string]bool
	// left is what only some of the workspace may see.
	left []leftOut
}

type pendingEdge struct {
	fromKind, fromGID, toGID, edgeType string
}

func (b *builder) workspace(ctx context.Context, w workspace) error {
	wsMRN := b.config.AssetMRN(workspaceType, provider, w.GID)
	b.add(workspaceType, oneLine(w.Name), wsMRN, "", "", map[string]any{"workspace_id": w.GID, "is_organization": w.IsOrganization}, nil)
	wsName := oneLine(w.Name)

	var teamGIDs []string
	if w.IsOrganization {
		teams, err := listAll[team](ctx, b.c, "/workspaces/"+url.PathEscape(w.GID)+"/teams", url.Values{"opt_fields": {teamFields}})
		if err != nil {
			return fmt.Errorf("listing the teams of Asana workspace %s: %w", w.GID, err)
		}
		for _, t := range teams {
			if !b.teamWanted(t) {
				continue
			}
			if !b.config.openTeam(t) {
				b.left = append(b.left, leftOut{b.config.AssetMRN(teamType, provider, t.GID), teamType})
				continue
			}
			teamGIDs = append(teamGIDs, t.GID)
			mrn := b.config.AssetMRN(teamType, provider, t.GID)
			metadata := map[string]any{"team_id": t.GID, "workspace": wsName}
			if t.PermalinkURL != "" {
				metadata["url"] = t.PermalinkURL
			}
			if b.add(teamType, oneLine(t.Name), mrn, describe(t.Description), t.PermalinkURL, metadata, nil) {
				b.edge(wsMRN, mrn, "CONTAINS")
			}
			projects, err := listAll[project](ctx, b.c, "/teams/"+url.PathEscape(t.GID)+"/projects", b.projectQuery())
			if err != nil {
				return fmt.Errorf("listing the projects of Asana team %s: %w", t.GID, err)
			}
			for i := range projects {
				projects[i].forTeam, projects[i].teamGID = b.config.openToTeam(t), t.GID
				projects[i].parentMRN, projects[i].workspace = mrn, wsName
				if err := b.project(ctx, &projects[i]); err != nil {
					return err
				}
			}
		}
	} else if len(b.config.Teams) == 0 {
		// A workspace that is not an organization has no teams: its projects belong to it directly.
		q := b.projectQuery()
		q.Set("workspace", w.GID)
		projects, err := listAll[project](ctx, b.c, "/projects", q)
		if err != nil {
			return fmt.Errorf("listing the projects of Asana workspace %s: %w", w.GID, err)
		}
		for i := range projects {
			projects[i].parentMRN, projects[i].workspace = wsMRN, wsName
			if err := b.project(ctx, &projects[i]); err != nil {
				return err
			}
		}
	}

	if b.config.IncludePortfolios {
		if err := b.portfolios(ctx, w, wsMRN, wsName); err != nil {
			return err
		}
	}
	if b.config.IncludeCustomFields {
		fields, err := listAll[customField](ctx, b.c, "/workspaces/"+url.PathEscape(w.GID)+"/custom_fields", url.Values{"opt_fields": {customFieldFields}})
		if err != nil {
			return fmt.Errorf("listing the custom fields of Asana workspace %s: %w", w.GID, err)
		}
		for i := range fields {
			b.customField(&fields[i], wsMRN, wsName)
		}
	}
	if b.config.IncludeGoals {
		if err := b.goals(ctx, w, wsMRN, wsName, teamGIDs); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) teamWanted(t team) bool {
	return len(b.config.Teams) == 0 || b.config.names(t)
}

// names reports whether the pipeline names a team.
func (c *Config) names(t team) bool {
	return slices.ContainsFunc(c.Teams, func(k string) bool {
		return k == t.GID || strings.EqualFold(oneLine(k), oneLine(t.Name))
	})
}

// openTeam reports whether a team and the projects open to the whole workspace in it may be read. Only its members see that a secret team exists.
func (c *Config) openTeam(t team) bool {
	return c.openToTeam(t) || t.Visibility == "request_to_join"
}

// openToTeam reports whether what a whole team sees may be read. Others see a team they have to ask to join, but not what it holds.
func (c *Config) openToTeam(t team) bool {
	return t.Visibility == "public" || c.names(t)
}

func (b *builder) projectQuery() url.Values {
	q := url.Values{"opt_fields": {projectFields}}
	if !b.config.IncludeArchived {
		q.Set("archived", "false")
	}
	return q
}

// mayCatalogue reports whether everyone in the workspace, or in a team that is open or named, may see a project.
func mayCatalogue(ctx context.Context, c *client, p *project) (bool, error) {
	switch p.PrivacySetting {
	case "public_to_workspace":
		return true, nil
	case "private_to_team":
		return p.forTeam, nil
	case "private":
		if !p.forTeam {
			return false, nil
		}
	default:
		return false, nil
	}
	// Asana turns private_to_team into private with the team as a member, so only the members tell the two apart.
	members, err := listAll[projectMember](ctx, c, "/memberships", url.Values{"parent": {p.GID}, "member": {p.teamGID}, "opt_fields": {"member.gid"}})
	if statusOf(err) == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading whether the team is a member of Asana project %s: %w", p.GID, err)
	}
	return slices.ContainsFunc(members, func(m projectMember) bool { return m.Member != nil && m.Member.GID == p.teamGID }), nil
}

func (b *builder) project(ctx context.Context, p *project) error {
	open, err := mayCatalogue(ctx, b.c, p)
	if err != nil {
		return err
	}
	if !open {
		b.left = append(b.left, leftOut{b.config.AssetMRN(projectType, provider, p.GID), projectType})
		return nil
	}
	mrn := b.config.AssetMRN(projectType, provider, p.GID)
	metadata := map[string]any{
		"project_id":    p.GID,
		"workspace":     p.workspace,
		"archived":      p.Archived,
		"from_template": p.CreatedFromTemplate != nil,
	}
	setIf(metadata, "team", p.Team.name())
	setIf(metadata, "url", p.PermalinkURL)
	setIf(metadata, "created_at", p.CreatedAt)
	setIf(metadata, "start_on", p.StartOn)
	setIf(metadata, "due_on", p.DueOn)
	setIf(metadata, "template", p.CreatedFromTemplate.name())
	if p.CurrentStatusUpdate != nil {
		setIf(metadata, "status_update", oneLine(p.CurrentStatusUpdate.Title))
	}
	setOwner(metadata, p.Owner.name())
	if !b.add(projectType, oneLine(p.Name), mrn, describe(p.Notes), p.PermalinkURL, metadata, nil) {
		return nil
	}
	b.projectMRN[p.GID] = mrn
	b.edge(p.parentMRN, mrn, "CONTAINS")
	b.document(mrn, p.Notes)
	if cols := projectColumns(p); len(cols) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the custom fields of Asana project %s: %w", p.GID, err)
		}
	}

	sectionMRN := map[string]string{}
	if b.config.IncludeSections {
		sections, err := listAll[section](ctx, b.c, "/projects/"+url.PathEscape(p.GID)+"/sections", url.Values{"opt_fields": {sectionFields}})
		if err != nil {
			return fmt.Errorf("listing the sections of Asana project %s: %w", p.GID, err)
		}
		for _, sec := range sections {
			smrn := b.config.AssetMRN(sectionType, provider, sec.GID)
			md := map[string]any{"section_id": sec.GID, "project": oneLine(p.Name), "project_id": p.GID}
			setIf(md, "created_at", sec.CreatedAt)
			if b.add(sectionType, oneLine(sec.Name), smrn, "", p.PermalinkURL, md, nil) {
				sectionMRN[sec.GID] = smrn
				b.edge(mrn, smrn, "CONTAINS")
			}
		}
	}
	if b.config.IncludeTasks {
		if err := b.tasks(ctx, p, mrn, sectionMRN); err != nil {
			return err
		}
	}
	return nil
}

// projectColumns turns a project's custom field settings into its schema, one column per field.
func projectColumns(p *project) []pluginsdk.Column {
	var cols []pluginsdk.Column
	for _, s := range p.CustomFieldSettings {
		if s.CustomField == nil || !public(s.CustomField.PrivacySetting) || oneLine(s.CustomField.Name) == "" {
			continue
		}
		cols = append(cols, pluginsdk.Column{
			Name:        oneLine(s.CustomField.Name),
			DataType:    s.CustomField.ResourceSubtype,
			Nullable:    true,
			Description: capText(oneLine(s.CustomField.Description), maxDescriptionBytes),
		})
	}
	return cols
}

func (b *builder) tasks(ctx context.Context, p *project, projectMRN string, sectionMRN map[string]string) error {
	q := url.Values{"opt_fields": {taskFields}}
	if !b.config.IncludeCompletedTasks {
		// Asana returns only tasks that are incomplete or completed since this time; now means open tasks alone.
		q.Set("completed_since", "now")
	}
	n, capped := 0, false
	err := b.c.list(ctx, "/projects/"+url.PathEscape(p.GID)+"/tasks", q, func(raw json.RawMessage) (bool, error) {
		var t task
		if err := json.Unmarshal(raw, &t); err != nil {
			return false, fmt.Errorf("decoding an Asana task: %w", err)
		}
		b.task(&t, p, projectMRN, sectionMRN)
		n++
		capped = n >= b.config.MaxTasks
		return !capped, nil
	})
	if err != nil {
		return fmt.Errorf("listing the tasks of Asana project %s: %w", p.GID, err)
	}
	if capped {
		log.Info().Str("project", p.GID).Int("max", b.config.MaxTasks).Msg("Stopped reading the project's tasks at max_tasks_per_project")
	}
	return nil
}

func (b *builder) task(t *task, p *project, projectMRN string, sectionMRN map[string]string) {
	mrn := b.config.AssetMRN(taskType, provider, t.GID)
	metadata := map[string]any{
		"task_id":   t.GID,
		"project":   oneLine(p.Name),
		"completed": t.Completed,
	}
	setIf(metadata, "url", t.PermalinkURL)
	setIf(metadata, "subtype", t.ResourceSubtype)
	setIf(metadata, "due_on", t.DueOn)
	setIf(metadata, "created_at", t.CreatedAt)
	setIf(metadata, "modified_at", t.ModifiedAt)
	if a := t.Assignee.name(); a != "" {
		metadata["assignee"] = a
		setOwner(metadata, a)
	}
	var tags []string
	for _, tg := range t.Tags {
		if n := oneLine(tg.Name); n != "" && !slices.Contains(tags, n) {
			tags = append(tags, n)
		}
	}
	if len(tags) > 0 {
		metadata["tags"] = tags
	}
	// A task in a catalogued section hangs under it; otherwise under its project.
	parent := projectMRN
	for _, m := range t.Memberships {
		if m.Project == nil || m.Project.GID != p.GID || m.Section == nil {
			continue
		}
		setIf(metadata, "section", m.Section.name())
		if smrn, ok := sectionMRN[m.Section.GID]; ok {
			parent = smrn
		}
		break
	}
	if b.add(taskType, oneLine(t.Name), mrn, "", t.PermalinkURL, metadata, tags) {
		b.edge(parent, mrn, "CONTAINS")
		b.document(mrn, t.Notes)
	}
}

func (b *builder) portfolios(ctx context.Context, w workspace, wsMRN, wsName string) error {
	portfolios, err := listAll[portfolio](ctx, b.c, "/portfolios", url.Values{"workspace": {w.GID}, "opt_fields": {portfolioFields}})
	if err != nil {
		return fmt.Errorf("listing the portfolios of Asana workspace %s: %w", w.GID, err)
	}
	portfolios = slices.DeleteFunc(portfolios, func(pf portfolio) bool {
		if public(pf.PrivacySetting) {
			return false
		}
		b.left = append(b.left, leftOut{b.config.AssetMRN(portfolioType, provider, pf.GID), portfolioType})
		return true
	})
	for _, pf := range portfolios {
		mrn := b.config.AssetMRN(portfolioType, provider, pf.GID)
		metadata := map[string]any{"portfolio_id": pf.GID, "workspace": wsName}
		setIf(metadata, "url", pf.PermalinkURL)
		setIf(metadata, "created_at", pf.CreatedAt)
		if pf.CurrentStatusUpdate != nil {
			setIf(metadata, "status_update", oneLine(pf.CurrentStatusUpdate.Title))
		}
		setOwner(metadata, pf.Owner.name())
		if b.add(portfolioType, oneLine(pf.Name), mrn, "", pf.PermalinkURL, metadata, nil) {
			b.portfolioMRN[pf.GID] = mrn
			b.edge(wsMRN, mrn, "CONTAINS")
		}
	}
	// Items are read once every portfolio is known, so a portfolio inside another is linked whichever comes first.
	for _, pf := range portfolios {
		items, err := listAll[named](ctx, b.c, "/portfolios/"+url.PathEscape(pf.GID)+"/items", url.Values{"opt_fields": {itemFields}})
		if err != nil {
			return fmt.Errorf("listing the items of Asana portfolio %s: %w", pf.GID, err)
		}
		from := b.portfolioMRN[pf.GID]
		for _, it := range items {
			switch it.ResourceType {
			case "project":
				// Only a project in the run is linked, so a project outside the configured teams never becomes a dangling edge.
				b.edge(from, b.projectMRN[it.GID], "CONTAINS")
			case "portfolio":
				b.edge(from, b.portfolioMRN[it.GID], "CONTAINS")
			}
		}
	}
	return nil
}

func (b *builder) customField(f *customField, wsMRN, wsName string) {
	mrn := b.config.AssetMRN(customFieldType, provider, f.GID)
	if !public(f.PrivacySetting) {
		b.left = append(b.left, leftOut{mrn, customFieldType})
		return
	}
	metadata := map[string]any{
		"custom_field_id": f.GID,
		"workspace":       wsName,
		"formula":         f.IsFormulaField,
		"global":          f.IsGlobalToWorkspace,
	}
	setIf(metadata, "field_type", f.ResourceSubtype)
	var options []string
	for _, o := range f.EnumOptions {
		if n := oneLine(o.Name); o.Enabled && n != "" && !slices.Contains(options, n) {
			options = append(options, n)
		}
	}
	if len(options) > 0 {
		metadata["options"] = options
	}
	if b.add(customFieldType, oneLine(f.Name), mrn, describe(f.Description), "", metadata, nil) {
		b.edge(wsMRN, mrn, "CONTAINS")
	}
}

func (b *builder) goals(ctx context.Context, w workspace, wsMRN, wsName string, teamGIDs []string) error {
	var goals []goal
	if len(b.config.Teams) > 0 {
		// Configured teams scope goals to theirs.
		for _, t := range teamGIDs {
			g, err := listAll[goal](ctx, b.c, "/goals", url.Values{"team": {t}, "opt_fields": {goalFields}})
			if err != nil {
				return fmt.Errorf("listing the goals of Asana team %s: %w", t, err)
			}
			goals = append(goals, g...)
		}
	} else {
		g, err := listAll[goal](ctx, b.c, "/goals", url.Values{"workspace": {w.GID}, "opt_fields": {goalFields}})
		if err != nil {
			return fmt.Errorf("listing the goals of Asana workspace %s: %w", w.GID, err)
		}
		goals = g
	}
	if b.goalAssets == nil {
		b.goalAssets = map[string]int{}
	}
	var added []string
	for i := range goals {
		g := &goals[i]
		mrn := b.config.AssetMRN(goalType, provider, g.GID)
		if !public(g.PrivacySetting) || g.Team != nil && !slices.Contains(teamGIDs, g.Team.GID) {
			b.left = append(b.left, leftOut{mrn, goalType})
			continue
		}
		metadata := map[string]any{"goal_id": g.GID, "workspace": wsName, "is_workspace_level": g.IsWorkspaceLevel}
		setIf(metadata, "team", g.Team.name())
		if g.TimePeriod != nil {
			setIf(metadata, "time_period", oneLine(g.TimePeriod.DisplayName))
		}
		setIf(metadata, "start_on", g.StartOn)
		setIf(metadata, "due_on", g.DueOn)
		setOwner(metadata, g.Owner.name())
		if !b.add(goalType, oneLine(g.Name), mrn, describe(g.Notes), "", metadata, nil) {
			continue
		}
		b.goalMRN[g.GID] = mrn
		b.goalName[g.GID] = oneLine(g.Name)
		b.goalAssets[g.GID] = len(b.result.Assets) - 1
		b.document(mrn, g.Notes)
		added = append(added, g.GID)
		parent := wsMRN
		if g.Team != nil {
			parent = b.config.AssetMRN(teamType, provider, g.Team.GID)
		}
		b.edge(parent, mrn, "CONTAINS")
	}
	for _, gid := range added {
		rels, err := listAll[goalRelationship](ctx, b.c, "/goal_relationships", url.Values{"supported_goal": {gid}, "opt_fields": {relationFields}})
		if err != nil {
			return fmt.Errorf("listing the relationships of Asana goal %s: %w", gid, err)
		}
		for _, r := range rels {
			if r.SupportingResource == nil {
				continue
			}
			switch {
			case r.ResourceSubtype == "subgoal" || r.SupportingResource.ResourceType == "goal":
				b.pending = append(b.pending, pendingEdge{"goal", gid, r.SupportingResource.GID, "CONTAINS"})
			case r.SupportingResource.ResourceType == "project", r.SupportingResource.ResourceType == "portfolio":
				b.pending = append(b.pending, pendingEdge{r.SupportingResource.ResourceType, r.SupportingResource.GID, gid, "DEPENDS_ON"})
			}
		}
	}
	return nil
}

// finishGoals sends the goal edges whose ends are both catalogued, and names each goal's catalogued parents, once every workspace is read.
func (b *builder) finishGoals() {
	for _, e := range b.pending {
		switch e.fromKind {
		case "goal":
			// A parent goal CONTAINS its sub-goal.
			child, ok := b.goalMRN[e.toGID]
			if !ok || b.goalMRN[e.fromGID] == "" {
				continue
			}
			b.edge(b.goalMRN[e.fromGID], child, "CONTAINS")
			if n := b.goalName[e.fromGID]; n != "" && !slices.Contains(b.parents[e.toGID], n) {
				b.parents[e.toGID] = append(b.parents[e.toGID], n)
			}
		case "project":
			b.edge(b.projectMRN[e.fromGID], b.goalMRN[e.toGID], "DEPENDS_ON")
		case "portfolio":
			b.edge(b.portfolioMRN[e.fromGID], b.goalMRN[e.toGID], "DEPENDS_ON")
		}
	}
	for gid, parents := range b.parents {
		if i, ok := b.goalAssets[gid]; ok {
			slices.Sort(parents)
			b.result.Assets[i].Metadata["parent_goals"] = parents
		}
	}
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any, labels []string) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	tags := pluginsdk.InterpolateTags(b.config.Tags, metadata)
	for _, l := range labels {
		if !slices.Contains(tags, l) {
			tags = append(tags, l)
		}
	}
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      tags,
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Asana", Icon: "asana", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are known.
func (b *builder) edge(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	if b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func (b *builder) document(mrn, text string) {
	if !b.config.IncludeDescriptions || strings.TrimSpace(text) == "" {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(stripControl(text), maxDocBytes), Source: provider,
	})
	b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
}

// describe turns notes into a one-line description.
func describe(notes string) string {
	return capText(oneLine(notes), maxDescriptionBytes)
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func setOwner(m map[string]any, name string) {
	if name != "" {
		m["owner"] = name
		m["owners"] = []string{name}
	}
}
