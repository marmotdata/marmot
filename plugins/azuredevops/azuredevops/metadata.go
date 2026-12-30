package azuredevops

// ProjectFields represents Azure DevOps project metadata fields
// +marmot:metadata
type ProjectFields struct {
	Organization    string   `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project         string   `json:"project" metadata:"project" description:"Project name"`
	ProjectID       string   `json:"project_id" metadata:"project_id" description:"Project ID"`
	Visibility      string   `json:"visibility" metadata:"visibility" description:"private or public"`
	State           string   `json:"state" metadata:"state" description:"Project state, such as wellFormed"`
	ProcessTemplate string   `json:"process_template" metadata:"process_template" description:"Work item process, such as Agile or Scrum"`
	DefaultTeam     string   `json:"default_team" metadata:"default_team" description:"The project's default team"`
	Teams           []string `json:"teams" metadata:"teams" description:"Every team in the project"`
	Owners          []string `json:"owners" metadata:"owners" description:"The default team, as the project's owner"`
	URL             string   `json:"url" metadata:"url" description:"Project web URL"`
}

// RepositoryFields represents Azure Repos repository metadata fields
// +marmot:metadata
type RepositoryFields struct {
	Organization     string `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project          string `json:"project" metadata:"project" description:"Project the repository belongs to"`
	Repository       string `json:"repository" metadata:"repository" description:"Repository name"`
	RepositoryID     string `json:"repository_id" metadata:"repository_id" description:"Repository ID"`
	FullName         string `json:"full_name" metadata:"full_name" description:"Organization, project and repository (organization/project/repository)"`
	DefaultBranch    string `json:"default_branch" metadata:"default_branch" description:"Default branch; absent for an empty repository"`
	Disabled         bool   `json:"disabled" metadata:"disabled" description:"Whether the repository is disabled and cannot be read"`
	Fork             bool   `json:"fork" metadata:"fork" description:"Whether the repository is a fork"`
	URL              string `json:"url" metadata:"url" description:"Repository web URL"`
	RemoteURL        string `json:"remote_url" metadata:"remote_url" description:"HTTPS clone URL"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the repository, and what opens it"`
}

// PipelineFields represents Azure Pipelines pipeline metadata fields
// +marmot:metadata
type PipelineFields struct {
	Organization         string   `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project              string   `json:"project" metadata:"project" description:"Project the pipeline belongs to"`
	PipelineID           int      `json:"pipeline_id" metadata:"pipeline_id" description:"Pipeline (build definition) ID"`
	Folder               string   `json:"folder" metadata:"folder" description:"Folder the pipeline is in, such as \\data"`
	Kind                 string   `json:"kind" metadata:"kind" description:"yaml for a YAML pipeline, classic for one built in the designer"`
	YAMLPath             string   `json:"yaml_path" metadata:"yaml_path" description:"Path of the YAML file in its repository"`
	Repository           string   `json:"repository" metadata:"repository" description:"Repository the pipeline builds"`
	RepositoryType       string   `json:"repository_type" metadata:"repository_type" description:"Type of that repository, such as TfsGit or GitHub"`
	DefaultBranch        string   `json:"default_branch" metadata:"default_branch" description:"Branch the pipeline builds by default"`
	QueueStatus          string   `json:"queue_status" metadata:"queue_status" description:"enabled, paused or disabled"`
	ResourceRepositories []string `json:"resource_repositories" metadata:"resource_repositories" description:"Repositories the YAML file declares as resources, by name"`
	CreatedAt            string   `json:"created_at" metadata:"created_at" description:"When the pipeline was created"`
	URL                  string   `json:"url" metadata:"url" description:"Pipeline web URL"`
}

// ReleaseFields represents classic release pipeline metadata fields
// +marmot:metadata
type ReleaseFields struct {
	Organization string   `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project      string   `json:"project" metadata:"project" description:"Project the release pipeline belongs to"`
	ReleaseID    int      `json:"release_definition_id" metadata:"release_definition_id" description:"Release definition ID"`
	Folder       string   `json:"folder" metadata:"folder" description:"Folder the release pipeline is in"`
	Artifacts    []string `json:"artifacts" metadata:"artifacts" description:"Aliases of the artifacts it deploys"`
	Stages       []string `json:"stages" metadata:"stages" description:"Its stages, in order"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When it was created"`
	URL          string   `json:"url" metadata:"url" description:"Release pipeline web URL"`
}

// EnvironmentFields represents Azure Pipelines environment metadata fields
// +marmot:metadata
type EnvironmentFields struct {
	Organization  string `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project       string `json:"project" metadata:"project" description:"Project the environment belongs to"`
	EnvironmentID int    `json:"environment_id" metadata:"environment_id" description:"Environment ID"`
	CreatedAt     string `json:"created_at" metadata:"created_at" description:"When it was created"`
}

// FeedFields represents Azure Artifacts feed metadata fields
// +marmot:metadata
type FeedFields struct {
	Organization    string   `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project         string   `json:"project" metadata:"project" description:"Project the feed is scoped to; absent for an organization feed"`
	FeedID          string   `json:"feed_id" metadata:"feed_id" description:"Feed ID"`
	UpstreamEnabled bool     `json:"upstream_enabled" metadata:"upstream_enabled" description:"Whether the feed serves packages from upstream sources"`
	UpstreamSources []string `json:"upstream_sources" metadata:"upstream_sources" description:"Names of its upstream sources"`
}

// WikiFields represents Azure DevOps wiki metadata fields
// +marmot:metadata
type WikiFields struct {
	Organization string `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project      string `json:"project" metadata:"project" description:"Project the wiki belongs to"`
	WikiID       string `json:"wiki_id" metadata:"wiki_id" description:"Wiki ID"`
	WikiType     string `json:"wiki_type" metadata:"wiki_type" description:"projectWiki or codeWiki"`
	Version      string `json:"version" metadata:"version" description:"Branch a code wiki is published from"`
	URL          string `json:"url" metadata:"url" description:"Wiki web URL"`
}

// PageFields represents Azure DevOps wiki page metadata fields
// +marmot:metadata
type PageFields struct {
	Organization     string `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project          string `json:"project" metadata:"project" description:"Project the wiki belongs to"`
	Wiki             string `json:"wiki" metadata:"wiki" description:"Wiki name"`
	PageID           int    `json:"page_id" metadata:"page_id" description:"Page ID"`
	Path             string `json:"path" metadata:"path" description:"Page path in the wiki, such as /Onboarding/Setup"`
	URL              string `json:"url" metadata:"url" description:"Page web URL"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the page, and what opens it"`
}

// PullRequestFields represents Azure Repos pull request metadata fields
// +marmot:metadata
type PullRequestFields struct {
	Organization string   `json:"organization" metadata:"organization" description:"Azure DevOps organization"`
	Project      string   `json:"project" metadata:"project" description:"Project of the repository"`
	Repository   string   `json:"repository" metadata:"repository" description:"Repository name"`
	Number       int      `json:"number" metadata:"number" description:"Pull request ID"`
	Author       string   `json:"author" metadata:"author" description:"Who opened it"`
	Draft        bool     `json:"draft" metadata:"draft" description:"Whether it is a draft"`
	SourceBranch string   `json:"source_branch" metadata:"source_branch" description:"Branch with the changes"`
	TargetBranch string   `json:"target_branch" metadata:"target_branch" description:"Branch it merges into"`
	Labels       []string `json:"labels" metadata:"labels" description:"Active labels, also added as tags"`
	Reviewers    []string `json:"reviewers" metadata:"reviewers" description:"Reviewers, by display name"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When it was opened"`
	URL          string   `json:"url" metadata:"url" description:"Pull request web URL"`
}
