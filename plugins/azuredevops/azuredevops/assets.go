package azuredevops

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxDocBytes caps a README or wiki page kept as documentation.
	maxDocBytes = 128 << 10
	// maxDescription caps an asset description taken from free text.
	maxDescription = 2000
)

// pendingEdge is lineage whose source may be a repository catalogued in a project read later.
type pendingEdge struct {
	repoID string
	from   resourceRef
	target string
	kind   string
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
	// repoByID and repoByKey resolve repositories to catalogued assets, by ID and by project and name.
	repoByID  map[string]string
	repoByKey map[string]string
	// pipelineMRN resolves "<project id>/<definition id>" to a catalogued pipeline.
	pipelineMRN map[string]string
	pending     []pendingEdge
	// limits holds who may read each project's repositories, by project ID; nil for a project Azure DevOps does not tell about.
	limits map[string]*limits
	left   []pluginsdk.Asset
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:      config,
		result:      &pluginsdk.DiscoveryResult{},
		seen:        map[string]bool{},
		edges:       map[string]bool{},
		repoByID:    map[string]string{},
		repoByKey:   map[string]string{},
		pipelineMRN: map[string]string{},
		limits:      map[string]*limits{},
	}
}

func (b *builder) mrn(assetType string, path ...string) string {
	return b.config.AssetMRN(assetType, provider, append([]string{b.config.Organization}, path...)...)
}

// webURL is a link into the Azure DevOps web UI under the organisation.
func webURL(c *client, project string, segments ...string) string {
	return c.coreURL(project, segments...)
}

func (b *builder) discoverProject(ctx context.Context, c *client, p *project) error {
	details, err := c.getProject(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("reading Azure DevOps project %s: %w", p.Name, err)
	}
	teams, err := c.listTeams(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("listing the teams of project %s: %w", p.Name, err)
	}
	projMRN := b.addProject(c, details, teams)

	repos, err := c.listRepositories(ctx, p.Name)
	if err != nil {
		return fmt.Errorf("listing the repositories of project %s: %w", p.Name, err)
	}
	slices.SortFunc(repos, func(a, b repository) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	repoMRNs := map[string]string{}
	for i := range repos {
		if b.closed(p.ID, repos[i].ID) {
			b.leaveOut(repositoryType, p.Name, repos[i].Name)
			continue
		}
		m, err := b.addRepository(ctx, c, p, &repos[i], projMRN)
		if err != nil {
			return err
		}
		repoMRNs[repos[i].ID] = m
	}

	if b.config.IncludePipelines {
		defs, err := c.listDefinitions(ctx, p.Name, nil)
		if err != nil {
			return fmt.Errorf("listing the pipelines of project %s: %w", p.Name, err)
		}
		slices.SortFunc(defs, func(a, b buildDefinition) int { return a.ID - b.ID })
		for i := range defs {
			if err := b.addPipeline(ctx, c, p, &defs[i], projMRN); err != nil {
				return err
			}
		}
	}
	if b.config.IncludeEnvironments {
		envs, err := c.listEnvironments(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("listing the environments of project %s: %w", p.Name, err)
		}
		slices.SortFunc(envs, func(a, b environment) int { return a.ID - b.ID })
		for i := range envs {
			if err := b.addEnvironment(ctx, c, p, &envs[i], projMRN); err != nil {
				return err
			}
		}
	}
	if b.config.IncludeReleases {
		defs, err := c.listReleaseDefinitions(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("listing the release pipelines of project %s: %w", p.Name, err)
		}
		slices.SortFunc(defs, func(a, b releaseDefinition) int { return a.ID - b.ID })
		for i := range defs {
			b.addRelease(c, p, &defs[i], projMRN)
		}
	}
	if b.config.IncludeFeeds {
		feeds, err := c.listFeeds(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("listing the feeds of project %s: %w", p.Name, err)
		}
		for i := range feeds {
			b.addFeed(&projectRef{p: p, mrn: projMRN}, &feeds[i])
		}
	}
	if b.config.IncludeWikis {
		wikis, err := c.listWikis(ctx, p.Name)
		if err != nil {
			return fmt.Errorf("listing the wikis of project %s: %w", p.Name, err)
		}
		slices.SortFunc(wikis, func(a, b wiki) int { return strings.Compare(a.Name, b.Name) })
		for i := range wikis {
			if b.closed(p.ID, wikis[i].RepositoryID) {
				b.leaveOut(wikiType, p.Name, wikis[i].Name)
				continue
			}
			if err := b.addWiki(ctx, c, p, &wikis[i], projMRN); err != nil {
				return err
			}
		}
	}
	if b.config.IncludePullRequests {
		prs, err := c.listPullRequests(ctx, p.Name, url.Values{"searchCriteria.status": {"active"}})
		if err != nil {
			return fmt.Errorf("listing the pull requests of project %s: %w", p.Name, err)
		}
		for i := range prs {
			if parent, ok := repoMRNs[prs[i].Repository.ID]; ok {
				b.addPullRequest(c, p, &prs[i], parent)
			}
		}
	}
	return nil
}

func (b *builder) addProject(c *client, p *project, teams []team) string {
	m := b.mrn(projectType, p.Name)
	metadata := map[string]any{
		"organization": b.config.Organization,
		"project":      p.Name,
		"project_id":   p.ID,
	}
	putIf(metadata, "visibility", p.Visibility)
	putIf(metadata, "state", p.State)
	putIf(metadata, "process_template", p.Capabilities.ProcessTemplate.TemplateName)
	var names []string
	for _, t := range teams {
		if n := oneLine(t.Name); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	putList(metadata, "teams", names)
	if p.DefaultTeam != nil && p.DefaultTeam.Name != "" {
		metadata["default_team"] = p.DefaultTeam.Name
		metadata["owners"] = []string{p.DefaultTeam.Name}
	}
	link := webURL(c, p.Name)
	metadata["url"] = link
	b.add(projectType, p.Name, m, p.Description, link, metadata, nil)
	return m
}

func (b *builder) addRepository(ctx context.Context, c *client, p *project, r *repository, projMRN string) (string, error) {
	m := b.mrn(repositoryType, p.Name, r.Name)
	b.repoByID[r.ID] = m
	b.repoByKey[repoKey(p.Name, r.Name)] = m
	branch := branchOf(r.DefaultBranch)
	metadata := map[string]any{
		"organization":  b.config.Organization,
		"project":       p.Name,
		"repository":    r.Name,
		"repository_id": r.ID,
		"full_name":     b.config.Organization + "/" + p.Name + "/" + r.Name,
		"disabled":      r.IsDisabled,
		"fork":          r.IsFork,
	}
	putIf(metadata, "default_branch", branch)
	putIf(metadata, "url", r.WebURL)
	putIf(metadata, "remote_url", cleanAddress(r.RemoteURL, true))
	if !b.add(repositoryType, r.Name, m, "", r.WebURL, metadata, nil) {
		return m, nil
	}
	b.edge(projMRN, m, "CONTAINS")
	// A disabled repository cannot be read, and an empty one has no default branch.
	if !b.config.IncludeReadme || r.IsDisabled || branch == "" {
		return m, nil
	}
	readme, ok, err := readReadme(ctx, c, p.Name, r.ID, branch)
	if err != nil {
		return "", fmt.Errorf("reading the README of repository %s/%s: %w", p.Name, r.Name, err)
	}
	if ok {
		b.document(m, readme, p, r.ID, metadata)
	}
	return m, nil
}

// readmeNames are the file names Azure Repos shows as a repository's README, in the order it prefers them.
var readmeNames = []string{"readme.md", "readme.txt", "readme"}

// readReadme finds the README at the root of the default branch and returns its text. A repository with none, or with a binary one, has no README; any other failed read is an error.
func readReadme(ctx context.Context, c *client, proj, repoID, branch string) (string, bool, error) {
	items, err := c.listRootItems(ctx, proj, repoID, branch)
	if isNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	path := ""
	for _, name := range readmeNames {
		for _, it := range items {
			if !it.IsFolder && strings.EqualFold(strings.TrimPrefix(it.Path, "/"), name) {
				path = it.Path
				break
			}
		}
		if path != "" {
			break
		}
	}
	if path == "" {
		return "", false, nil
	}
	it, err := c.getItem(ctx, proj, repoID, path, branch, "branch")
	if err != nil {
		return "", false, err
	}
	if (it.ContentMetadata != nil && it.ContentMetadata.IsBinary) || !utf8.ValidString(it.Content) {
		return "", false, nil
	}
	return capText(it.Content, maxDocBytes), true, nil
}

func (b *builder) addPipeline(ctx context.Context, c *client, p *project, d *buildDefinition, projMRN string) error {
	m := b.mrn(pipelineType, p.Name, strconv.Itoa(d.ID))
	b.pipelineMRN[p.ID+"/"+strconv.Itoa(d.ID)] = m
	// A pipeline has permissions of its own, so it stays, without what it says of a repository that is left out.
	hidden := strings.EqualFold(d.Repository.Type, "TfsGit") && b.closed(p.ID, d.Repository.ID)
	if hidden {
		d.Repository.Name, d.Repository.DefaultBranch = "", ""
	}
	kind := "classic"
	if d.Process.Type == processYAML {
		kind = "yaml"
	}
	metadata := map[string]any{
		"organization": b.config.Organization,
		"project":      p.Name,
		"pipeline_id":  d.ID,
		"kind":         kind,
	}
	putIf(metadata, "folder", d.Path)
	putIf(metadata, "yaml_path", d.Process.YAMLFilename)
	putIf(metadata, "repository", d.Repository.Name)
	putIf(metadata, "repository_type", d.Repository.Type)
	putIf(metadata, "default_branch", branchOf(d.Repository.DefaultBranch))
	putIf(metadata, "queue_status", d.QueueStatus)
	putIf(metadata, "created_at", d.CreatedDate)
	putIf(metadata, "url", d.Links.Web.Href)

	var resources []repoResource
	if !hidden && kind == "yaml" && b.config.IncludePipelineResources && strings.EqualFold(d.Repository.Type, "TfsGit") && d.Process.YAMLFilename != "" {
		var err error
		if resources, err = readResources(ctx, c, p.Name, d); err != nil {
			return fmt.Errorf("reading the YAML of pipeline %s in project %s: %w", d.Name, p.Name, err)
		}
	}
	var names []string
	for _, r := range resources {
		if n := oneLine(r.Name); n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	putList(metadata, "resource_repositories", names)

	if !b.add(pipelineType, d.Name, m, "", d.Links.Web.Href, metadata, nil) {
		return nil
	}
	b.edge(projMRN, m, "CONTAINS")

	// The repository the pipeline builds feeds it.
	switch strings.ToLower(d.Repository.Type) {
	case "tfsgit":
		b.pending = append(b.pending, pendingEdge{repoID: d.Repository.ID, target: m, kind: "FEEDS"})
	case "github":
		if ref, ok := resolveResource(p.Name, "github", d.Repository.Name); ok {
			b.edge(ref.mrn, m, "FEEDS")
		}
	}
	// Repositories it checks out as resources are what it depends on.
	for _, r := range resources {
		if ref, ok := resolveResource(p.Name, r.Type, r.Name); ok {
			b.pending = append(b.pending, pendingEdge{from: ref, target: m, kind: "DEPENDS_ON"})
		}
	}
	return nil
}

// readResources reads the repositories a YAML pipeline declares, from its file on the default branch. A file that is not there, or does not parse, declares none: the pipeline itself cannot run then either.
func readResources(ctx context.Context, c *client, proj string, d *buildDefinition) ([]repoResource, error) {
	path := d.Process.YAMLFilename
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	it, err := c.getItem(ctx, proj, d.Repository.ID, path, branchOf(d.Repository.DefaultBranch), "branch")
	if isNotFound(err) {
		log.Warn().Str("pipeline", d.Name).Str("path", path).Msg("The pipeline's YAML file is not on its default branch")
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	parsed, err := parsePipeline(it.Content)
	if err != nil {
		log.Warn().Err(err).Str("pipeline", d.Name).Msg("The pipeline's YAML file does not parse")
		return nil, nil
	}
	return parsed.Resources.Repositories, nil
}

func (b *builder) addEnvironment(ctx context.Context, c *client, p *project, e *environment, projMRN string) error {
	m := b.mrn(environmentType, p.Name, e.Name)
	metadata := map[string]any{
		"organization":   b.config.Organization,
		"project":        p.Name,
		"environment_id": e.ID,
	}
	putIf(metadata, "created_at", e.CreatedOn)
	link := webURL(c, p.Name, "_environments", strconv.Itoa(e.ID))
	if !b.add(environmentType, e.Name, m, e.Description, link, metadata, nil) {
		return nil
	}
	b.edge(projMRN, m, "CONTAINS")
	records, err := c.recentDeployments(ctx, p.Name, e.ID)
	if err != nil {
		return fmt.Errorf("reading the deployments of environment %s in project %s: %w", e.Name, p.Name, err)
	}
	for _, r := range records {
		if pm, ok := b.pipelineMRN[p.ID+"/"+strconv.Itoa(r.Definition.ID)]; ok {
			b.edge(pm, m, "PRODUCES")
		}
	}
	return nil
}

func (b *builder) addRelease(c *client, p *project, d *releaseDefinition, projMRN string) {
	m := b.mrn(releaseType, p.Name, strconv.Itoa(d.ID))
	metadata := map[string]any{
		"organization":          b.config.Organization,
		"project":               p.Name,
		"release_definition_id": d.ID,
	}
	putIf(metadata, "folder", d.Path)
	putIf(metadata, "created_at", d.CreatedOn)
	putIf(metadata, "url", d.Links.Web.Href)
	var aliases []string
	for _, a := range d.Artifacts {
		if a.Alias != "" {
			aliases = append(aliases, a.Alias)
		}
	}
	putList(metadata, "artifacts", aliases)
	envs := slices.Clone(d.Environments)
	slices.SortStableFunc(envs, func(a, b struct {
		Name string `json:"name"`
		Rank int    `json:"rank"`
	}) int {
		return a.Rank - b.Rank
	})
	var stages []string
	for _, e := range envs {
		stages = append(stages, e.Name)
	}
	putList(metadata, "stages", stages)
	if !b.add(releaseType, d.Name, m, d.Description, d.Links.Web.Href, metadata, nil) {
		return
	}
	b.edge(projMRN, m, "CONTAINS")
	for _, a := range d.Artifacts {
		def := a.DefinitionReference["definition"].ID
		switch a.Type {
		case "Build":
			// A build artifact may come from another project, named by its reference.
			projID := a.DefinitionReference["project"].ID
			if projID == "" {
				projID = p.ID
			}
			if pm, ok := b.pipelineMRN[projID+"/"+def]; ok {
				b.edge(pm, m, "FEEDS")
			}
		case "Git":
			b.pending = append(b.pending, pendingEdge{repoID: def, target: m, kind: "FEEDS"})
		}
	}
}

type projectRef struct {
	p   *project
	mrn string
}

func (b *builder) addFeed(scope *projectRef, f *feed) {
	path := []string{f.Name}
	metadata := map[string]any{
		"organization":     b.config.Organization,
		"feed_id":          f.ID,
		"upstream_enabled": f.UpstreamEnabled,
	}
	if scope != nil {
		path = []string{scope.p.Name, f.Name}
		metadata["project"] = scope.p.Name
	}
	var upstreams []string
	for _, u := range f.UpstreamSources {
		if u.Name != "" {
			upstreams = append(upstreams, u.Name)
		}
	}
	putList(metadata, "upstream_sources", upstreams)
	m := b.mrn(feedType, path...)
	if b.add(feedType, f.Name, m, f.Description, "", metadata, nil) && scope != nil {
		b.edge(scope.mrn, m, "CONTAINS")
	}
}

func (b *builder) addWiki(ctx context.Context, c *client, p *project, w *wiki, projMRN string) error {
	m := b.mrn(wikiType, p.Name, w.Name)
	metadata := map[string]any{
		"organization": b.config.Organization,
		"project":      p.Name,
		"wiki_id":      w.ID,
		"wiki_type":    w.Type,
	}
	if w.Type == "codeWiki" && len(w.Versions) > 0 {
		metadata["version"] = w.Versions[0].Version
	}
	putIf(metadata, "url", w.RemoteURL)
	if !b.add(wikiType, w.Name, m, "", w.RemoteURL, metadata, nil) {
		return nil
	}
	b.edge(projMRN, m, "CONTAINS")

	root, err := c.wikiTree(ctx, p.Name, w)
	if err != nil {
		return fmt.Errorf("listing the pages of wiki %s in project %s: %w", w.Name, p.Name, err)
	}
	type node struct {
		page   *wikiPage
		parent string
	}
	var queue []node
	pushChildren := func(pg *wikiPage, parent string) []node {
		subs := slices.Clone(pg.SubPages)
		slices.SortStableFunc(subs, func(a, b wikiPage) int {
			if a.Order != b.Order {
				return a.Order - b.Order
			}
			return strings.Compare(a.Path, b.Path)
		})
		var out []node
		for i := range subs {
			out = append(out, node{page: &subs[i], parent: parent})
		}
		return out
	}
	// Pages are taken depth first in the order the wiki shows them, so the cap keeps the same pages on every run.
	queue = pushChildren(root, m)
	count := 0
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if count == b.config.MaxWikiPages {
			log.Warn().Str("wiki", w.Name).Int("max_wiki_pages", b.config.MaxWikiPages).Msg("The wiki has more pages than max_wiki_pages; the rest are not catalogued")
			break
		}
		count++
		pm, err := b.addPage(ctx, c, p, w, n.page, n.parent)
		if err != nil {
			return err
		}
		queue = append(pushChildren(n.page, pm), queue...)
	}
	return nil
}

func (b *builder) addPage(ctx context.Context, c *client, p *project, w *wiki, pg *wikiPage, parent string) (string, error) {
	m := b.mrn(pageType, p.Name, w.Name, strconv.Itoa(pg.ID))
	name := pg.Path
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	metadata := map[string]any{
		"organization": b.config.Organization,
		"project":      p.Name,
		"wiki":         w.Name,
		"page_id":      pg.ID,
		"path":         pg.Path,
	}
	putIf(metadata, "url", pg.RemoteURL)
	if !b.add(pageType, name, m, "", pg.RemoteURL, metadata, nil) {
		return m, nil
	}
	b.edge(parent, m, "CONTAINS")
	full, err := c.wikiPageContent(ctx, p.Name, w, pg.Path)
	if err != nil {
		return "", fmt.Errorf("reading wiki page %s of %s in project %s: %w", pg.Path, w.Name, p.Name, err)
	}
	if strings.TrimSpace(full.Content) != "" {
		b.document(m, capText(full.Content, maxDocBytes), p, w.RepositoryID, metadata)
	}
	return m, nil
}

func (b *builder) addPullRequest(c *client, p *project, pr *pullRequest, repoMRN string) {
	id := strconv.Itoa(pr.PullRequestID)
	m := b.mrn(pullRequestType, p.Name, pr.Repository.Name, id)
	labels := pr.activeLabels()
	var reviewers []string
	for _, r := range pr.Reviewers {
		if n := oneLine(r.DisplayName); n != "" && !slices.Contains(reviewers, n) {
			reviewers = append(reviewers, n)
		}
	}
	link := webURL(c, p.Name, "_git", pr.Repository.Name, "pullrequest", id)
	metadata := map[string]any{
		"organization":  b.config.Organization,
		"project":       p.Name,
		"repository":    pr.Repository.Name,
		"number":        pr.PullRequestID,
		"draft":         pr.IsDraft,
		"source_branch": branchOf(pr.SourceRefName),
		"target_branch": branchOf(pr.TargetRefName),
		"url":           link,
	}
	putIf(metadata, "author", oneLine(pr.CreatedBy.DisplayName))
	putIf(metadata, "created_at", pr.CreationDate)
	putList(metadata, "labels", labels)
	putList(metadata, "reviewers", reviewers)
	description, closed := pr.Description, !b.everybody(p, pr.Repository.ID)
	if closed {
		description = ""
	}
	if b.add(pullRequestType, oneLine(pr.Title), m, description, link, metadata, labels) {
		b.edge(repoMRN, m, "CONTAINS")
		if text := strings.TrimSpace(pr.Description); closed && text != "" {
			b.document(m, capText(text, maxDocBytes), p, pr.Repository.ID, metadata)
		}
	}
}

// resolveLineage sends the edges whose repository was waiting on every project being read. An edge to a repository nothing catalogued is dropped, so a repository outside the run never becomes a dangling edge.
func (b *builder) resolveLineage() {
	for _, e := range b.pending {
		var from string
		switch {
		case e.repoID != "":
			from = b.repoByID[e.repoID]
		case e.from.key != "":
			from = b.repoByKey[e.from.key]
		default:
			from = e.from.mrn
		}
		if from == "" {
			continue
		}
		// A repository that both builds and is a resource of a pipeline is one FEEDS edge.
		if e.kind == "DEPENDS_ON" && b.edges[from+" FEEDS "+e.target] {
			continue
		}
		b.edge(from, e.target, e.kind)
	}
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == "" || target == "" || source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any, extraTags []string) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	tags := pluginsdk.InterpolateTags(b.config.Tags, metadata)
	for _, t := range extraTags {
		if !slices.Contains(tags, t) {
			tags = append(tags, t)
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
	if d := strings.TrimSpace(capText(description, maxDescription)); d != "" {
		asset.Description = &d
	}
	if u, err := url.Parse(link); err == nil && u.Scheme == "https" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: "azuredevops", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func putList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}

// oneLine collapses whitespace so a name from Azure DevOps stays on one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// capText cuts text to at most max bytes on a rune boundary.
func capText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
