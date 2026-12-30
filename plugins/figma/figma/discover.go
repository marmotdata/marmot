package figma

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxDescriptionBytes caps a description kept on an asset; a longer or multi-line one also goes to documentation whole.
	maxDescriptionBytes = 512
	// maxDocBytes caps a description kept as documentation.
	maxDocBytes = 64 << 10
)

// The types below decode only the fields the plugin keeps. Figma's answers also carry the user who last changed a component or style and the file's creator; those are never decoded, so no name, handle or picture of a person can reach the catalog.

type teamProjects struct {
	Name     string `json:"name"`
	Projects []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"projects"`
}

type projectFiles struct {
	Name  string `json:"name"`
	Files []struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	} `json:"files"`
}

type fileMeta struct {
	File struct {
		Name       string `json:"name"`
		EditorType string `json:"editorType"`
		URL        string `json:"url"`
		LinkAccess string `json:"link_access"`
	} `json:"file"`
}

type nodeRef struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
}

type frameInfo struct {
	NodeID                 string   `json:"nodeId"`
	Name                   string   `json:"name"`
	PageID                 string   `json:"pageId"`
	PageName               string   `json:"pageName"`
	ContainingComponentSet *nodeRef `json:"containingComponentSet"`
}

// component is a published component or component set.
type component struct {
	Key             string     `json:"key"`
	FileKey         string     `json:"file_key"`
	NodeID          string     `json:"node_id"`
	Name            string     `json:"name"`
	Description     string     `json:"description"`
	CreatedAt       string     `json:"created_at"`
	UpdatedAt       string     `json:"updated_at"`
	ContainingFrame *frameInfo `json:"containing_frame"`
}

type style struct {
	Key         string `json:"key"`
	FileKey     string `json:"file_key"`
	NodeID      string `json:"node_id"`
	StyleType   string `json:"style_type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type devResource struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	FileKey string `json:"file_key"`
	NodeID  string `json:"node_id"`
}

type publishedVariables struct {
	Meta struct {
		Variables map[string]struct {
			ID                   string `json:"id"`
			Name                 string `json:"name"`
			Key                  string `json:"key"`
			VariableCollectionID string `json:"variableCollectionId"`
			ResolvedDataType     string `json:"resolvedDataType"`
		} `json:"variables"`
		VariableCollections map[string]struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Key  string `json:"key"`
		} `json:"variableCollections"`
	} `json:"meta"`
}

// library is what a file publishes.
type library struct {
	Components []component
	Sets       []component
	Styles     []style
}

func (l *library) empty() bool {
	return len(l.Components) == 0 && len(l.Sets) == 0 && len(l.Styles) == 0
}

func filePath(key string) string {
	return "/v1/files/" + url.PathEscape(key)
}

// readLibrary reads the published components, component sets and styles of one file.
func readLibrary(ctx context.Context, c *client, key string) (*library, error) {
	var comps struct {
		Meta struct {
			Components []component `json:"components"`
		} `json:"meta"`
	}
	if err := c.get(ctx, filePath(key)+"/components", nil, &comps); err != nil {
		return nil, fmt.Errorf("reading the components of Figma file %s: %w", key, err)
	}
	var sets struct {
		Meta struct {
			ComponentSets []component `json:"component_sets"`
		} `json:"meta"`
	}
	if err := c.get(ctx, filePath(key)+"/component_sets", nil, &sets); err != nil {
		return nil, fmt.Errorf("reading the component sets of Figma file %s: %w", key, err)
	}
	var styles struct {
		Meta struct {
			Styles []style `json:"styles"`
		} `json:"meta"`
	}
	if err := c.get(ctx, filePath(key)+"/styles", nil, &styles); err != nil {
		return nil, fmt.Errorf("reading the styles of Figma file %s: %w", key, err)
	}
	return &library{Components: comps.Meta.Components, Sets: sets.Meta.ComponentSets, Styles: styles.Meta.Styles}, nil
}

// readDevResources reads every dev resource of one file.
func readDevResources(ctx context.Context, c *client, key string) ([]devResource, error) {
	var out struct {
		DevResources []devResource `json:"dev_resources"`
	}
	if err := c.get(ctx, filePath(key)+"/dev_resources", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the dev resources of Figma file %s: %w", key, err)
	}
	return out.DevResources, nil
}

// Discover catalogues every configured team and what it holds. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-figma")
	if err != nil {
		return nil, err
	}
	b := &builder{config: config, c: c, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{}, open: map[string]bool{}}
	found := map[string]bool{}
	for _, teamID := range config.Teams {
		if err := b.team(ctx, teamID, found); err != nil {
			return nil, err
		}
	}
	for _, p := range config.Projects {
		if !found[p] {
			log.Warn().Str("project", p).Msg("Configured project is in none of the configured Figma teams")
		}
	}
	b.sayWhoMaySee()
	b.letGo(ctx)
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Figma discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	c      *client
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
	// open holds the MRNs of the components and styles whose file everyone may open, and left the IDs of the projects left out.
	open map[string]bool
	left []string
}

func (b *builder) team(ctx context.Context, teamID string, found map[string]bool) error {
	var tp teamProjects
	if err := b.c.get(ctx, "/v1/teams/"+url.PathEscape(teamID)+"/projects", nil, &tp); err != nil {
		return fmt.Errorf("listing the projects of Figma team %s: %w", teamID, err)
	}
	audience := map[string]string{}
	if !b.config.IncludeLimited {
		var err error
		if audience, err = audiences(ctx, b.c, teamID); err != nil {
			return err
		}
	}
	teamName := oneLine(tp.Name)
	if teamName == "" {
		teamName = teamID
	}
	teamMRN := b.config.AssetMRN(teamType, provider, teamID)
	b.add(teamType, teamName, teamMRN, "", "", map[string]any{"team_id": teamID})
	for _, p := range tp.Projects {
		if len(b.config.Projects) > 0 && !slices.Contains(b.config.Projects, p.ID) {
			continue
		}
		found[p.ID] = true
		if audience[p.ID] == inviteOnly && !slices.Contains(b.config.Projects, p.ID) {
			b.left = append(b.left, p.ID)
			continue
		}
		projectMRN := b.config.AssetMRN(projectType, provider, p.ID)
		if !b.add(projectType, oneLine(p.Name), projectMRN, "", "", map[string]any{"project_id": p.ID, "team": teamName}) {
			continue
		}
		b.edge(teamMRN, projectMRN, containsEdge)
		var pf projectFiles
		if err := b.c.get(ctx, "/v1/projects/"+url.PathEscape(p.ID)+"/files", nil, &pf); err != nil {
			return fmt.Errorf("listing the files of Figma project %s: %w", p.ID, err)
		}
		for _, f := range pf.Files {
			if err := b.file(ctx, f.Key, oneLine(p.Name), teamName, projectMRN, b.projectOpen(audience[p.ID])); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *builder) file(ctx context.Context, key, project, team, projectMRN string, open bool) error {
	if !fileKeyPattern.MatchString(key) {
		return fmt.Errorf("Figma listed a file with key %q, which is not a file key", key)
	}
	var meta fileMeta
	if err := b.c.get(ctx, filePath(key)+"/meta", nil, &meta); err != nil {
		return fmt.Errorf("reading the metadata of Figma file %s: %w", key, err)
	}
	open = open || slices.Contains(openLinks, meta.File.LinkAccess)
	lib, err := readLibrary(ctx, b.c, key)
	if err != nil {
		return err
	}
	var vars *publishedVariables
	if b.config.IncludeVariables {
		vars = &publishedVariables{}
		if err := b.c.get(ctx, filePath(key)+"/variables/published", nil, vars); err != nil {
			return fmt.Errorf("reading the published variables of Figma file %s: %w", key, err)
		}
	}
	published := !lib.empty() || (vars != nil && len(vars.Meta.VariableCollections) > 0)

	name := oneLine(meta.File.Name)
	fileMRN := b.config.AssetMRN(fileType, provider, key)
	md := map[string]any{"file_key": key, "project": project, "team": team, "published_library": published}
	setIf(md, "editor_type", meta.File.EditorType)
	setIf(md, "url", meta.File.URL)
	if !b.add(fileType, name, fileMRN, "", meta.File.URL, md) {
		return nil
	}
	b.edge(projectMRN, fileMRN, containsEdge)

	if b.config.IncludeComponents && (len(lib.Components) > 0 || len(lib.Sets) > 0) {
		links := map[string][]devResource{}
		if b.config.IncludeDevResources {
			res, err := readDevResources(ctx, b.c, key)
			if err != nil {
				return err
			}
			for _, r := range res {
				links[r.NodeID] = append(links[r.NodeID], r)
			}
		}
		setMRN := map[string]string{}
		for i := range lib.Sets {
			if m := b.component(componentSetType, &lib.Sets[i], key, name, fileMRN, links, open); m != "" {
				setMRN[lib.Sets[i].NodeID] = m
			}
		}
		for i := range lib.Components {
			parent := fileMRN
			if f := lib.Components[i].ContainingFrame; f != nil && f.ContainingComponentSet != nil {
				if m, ok := setMRN[f.ContainingComponentSet.NodeID]; ok {
					parent = m
				}
			}
			b.component(componentType, &lib.Components[i], key, name, parent, links, open)
		}
	}
	if b.config.IncludeStyles {
		for _, st := range lib.Styles {
			mrn := b.config.AssetMRN(styleType, provider, st.Key)
			smd := map[string]any{"style_key": st.Key, "file_key": key, "file": name}
			setIf(smd, "style_type", st.StyleType)
			setIf(smd, "node_id", st.NodeID)
			setIf(smd, "created_at", st.CreatedAt)
			setIf(smd, "updated_at", st.UpdatedAt)
			if b.add(styleType, oneLine(st.Name), mrn, describe(st.Description, open), "", smd) {
				b.edge(fileMRN, mrn, containsEdge)
				b.document(mrn, st.Description, open)
			}
		}
	}
	if vars != nil {
		if err := b.collections(vars, key, name, fileMRN); err != nil {
			return err
		}
	}
	return nil
}

// component adds a published component or component set, with an edge from parent and REFERENCES edges to the repositories its dev resources point into. It returns the asset's MRN, or "" when it was already added.
func (b *builder) component(assetType string, cp *component, fileKey, fileName, parent string, links map[string][]devResource, open bool) string {
	mrn := b.config.AssetMRN(assetType, provider, cp.Key)
	md := map[string]any{"component_key": cp.Key, "file_key": fileKey, "file": fileName}
	setIf(md, "node_id", cp.NodeID)
	setIf(md, "created_at", cp.CreatedAt)
	setIf(md, "updated_at", cp.UpdatedAt)
	if f := cp.ContainingFrame; f != nil {
		setIf(md, "page", oneLine(f.PageName))
		setIf(md, "frame", oneLine(f.Name))
		if f.ContainingComponentSet != nil {
			setIf(md, "component_set", oneLine(f.ContainingComponentSet.Name))
		}
	}
	var urls, repos []string
	for _, r := range links[cp.NodeID] {
		u := strings.TrimSpace(r.URL)
		if u == "" || slices.Contains(urls, u) {
			continue
		}
		urls = append(urls, u)
		if repo, ok := repositoryMRN(u, b.config.RepositoryHosts, b.config.RepositoryZones); ok && !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	if len(urls) > 0 {
		slices.Sort(urls)
		md["dev_resources"] = urls
	}
	if !b.add(assetType, oneLine(cp.Name), mrn, describe(cp.Description, open), "", md) {
		return ""
	}
	b.edge(parent, mrn, containsEdge)
	b.document(mrn, cp.Description, open)
	slices.Sort(repos)
	for _, repo := range repos {
		b.edge(mrn, repo, referencesEdge)
	}
	return mrn
}

// collections adds each published variable collection, its variables as columns sorted by name. Values per mode are never read: the published endpoint does not carry them.
func (b *builder) collections(vars *publishedVariables, fileKey, fileName, fileMRN string) error {
	type col struct{ id, key, name string }
	var list []col
	for id, vc := range vars.Meta.VariableCollections {
		if vc.ID != "" {
			id = vc.ID
		}
		list = append(list, col{id: id, key: vc.Key, name: oneLine(vc.Name)})
	}
	slices.SortFunc(list, func(a, b col) int { return strings.Compare(a.name+"\x00"+a.key, b.name+"\x00"+b.key) })
	for _, vc := range list {
		if vc.key == "" {
			return fmt.Errorf("Figma sent variable collection %s of file %s without a key", vc.id, fileKey)
		}
		mrn := b.config.AssetMRN(collectionType, provider, vc.key)
		if !b.add(collectionType, vc.name, mrn, "", "", map[string]any{"collection_key": vc.key, "file_key": fileKey, "file": fileName}) {
			continue
		}
		b.edge(fileMRN, mrn, containsEdge)
		var cols []pluginsdk.Column
		for _, v := range vars.Meta.Variables {
			if v.VariableCollectionID != vc.id || oneLine(v.Name) == "" {
				continue
			}
			cols = append(cols, pluginsdk.Column{Name: oneLine(v.Name), DataType: v.ResolvedDataType})
		}
		slices.SortFunc(cols, func(a, b pluginsdk.Column) int { return strings.Compare(a.Name, b.Name) })
		if len(cols) > 0 {
			if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
				return fmt.Errorf("attaching the variables of Figma collection %s: %w", vc.key, err)
			}
		}
	}
	return nil
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Figma", Icon: "figma", URL: link}}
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

// document keeps a description whole as documentation when the one-line description cannot hold it, or would show a closed text.
func (b *builder) document(mrn, text string, open bool) {
	text = strings.TrimSpace(stripControl(text))
	if text == "" || text == describe(text, open) {
		return
	}
	b.open[mrn] = open
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, maxDocBytes), Source: provider,
	})
}

// describe turns a description into one line, or into nothing when not everybody may read it.
func describe(text string, open bool) string {
	if !open {
		return ""
	}
	return capText(oneLine(text), maxDescriptionBytes)
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
