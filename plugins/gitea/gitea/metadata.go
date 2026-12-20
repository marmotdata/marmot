package gitea

// OrganizationFields represents Gitea organisation metadata fields
// +marmot:metadata
type OrganizationFields struct {
	Name       string `json:"name" metadata:"name" description:"Organisation name, as it appears in URLs"`
	FullName   string `json:"full_name" metadata:"full_name" description:"Display name"`
	Website    string `json:"website" metadata:"website" description:"Website"`
	Location   string `json:"location" metadata:"location" description:"Location"`
	Visibility string `json:"visibility" metadata:"visibility" description:"Visibility (public, limited, private)"`
	URL        string `json:"url" metadata:"url" description:"Organisation web URL"`
}

// RepositoryFields represents Gitea repository metadata fields
// +marmot:metadata
type RepositoryFields struct {
	Owner         string   `json:"owner" metadata:"owner" description:"Organisation or user that owns the repository"`
	Repository    string   `json:"repository" metadata:"repository" description:"Repository name"`
	FullName      string   `json:"full_name" metadata:"full_name" description:"Owner and name (owner/repository)"`
	DefaultBranch string   `json:"default_branch" metadata:"default_branch" description:"Default branch"`
	Language      string   `json:"language" metadata:"language" description:"Primary language, as Gitea detects it"`
	Languages     []string `json:"languages" metadata:"languages" description:"Every language Gitea detects in the repository, in alphabetical order"`
	Visibility    string   `json:"visibility" metadata:"visibility" description:"Visibility (public, private)"`
	Archived      bool     `json:"archived" metadata:"archived" description:"Whether the repository is archived and read-only"`
	Fork          bool     `json:"fork" metadata:"fork" description:"Whether the repository is a fork"`
	Parent        string   `json:"parent" metadata:"parent" description:"Owner and name of the repository it was forked from"`
	Mirror        bool     `json:"mirror" metadata:"mirror" description:"Whether the repository is a pull mirror of another"`
	Template      bool     `json:"template" metadata:"template" description:"Whether the repository is a template"`
	Topics        []string `json:"topics" metadata:"topics" description:"Repository topics"`
	Licenses      []string `json:"licenses" metadata:"licenses" description:"Licenses Gitea detects in the repository"`
	Website       string   `json:"website" metadata:"website" description:"Website"`
	URL           string   `json:"url" metadata:"url" description:"Repository web URL"`
	CreatedAt     string   `json:"created_at" metadata:"created_at" description:"When the repository was created"`
	Owners        []string `json:"owners" metadata:"owners" description:"Teams of the organisation that can write to the repository's code, apart from teams that hold every repository"`
}

// BranchFields represents Gitea branch metadata fields
// +marmot:metadata
type BranchFields struct {
	Repository string `json:"repository" metadata:"repository" description:"Owner and name of the repository (owner/repository)"`
	Branch     string `json:"branch" metadata:"branch" description:"Branch name"`
	Default    bool   `json:"default" metadata:"default" description:"Whether this is the repository's default branch"`
	Protected  bool   `json:"protected" metadata:"protected" description:"Whether a branch protection rule covers the branch"`
	CommitSHA  string `json:"commit_sha" metadata:"commit_sha" description:"Commit the branch points at"`
	URL        string `json:"url" metadata:"url" description:"Branch web URL"`
}

// PullRequestFields represents Gitea pull request metadata fields
// +marmot:metadata
type PullRequestFields struct {
	Repository     string   `json:"repository" metadata:"repository" description:"Owner and name of the repository (owner/repository)"`
	Number         int      `json:"number" metadata:"number" description:"Pull request number"`
	Title          string   `json:"title" metadata:"title" description:"Title"`
	Author         string   `json:"author" metadata:"author" description:"Login of who opened it"`
	Draft          bool     `json:"draft" metadata:"draft" description:"Whether it is a draft (work in progress)"`
	HeadBranch     string   `json:"head_branch" metadata:"head_branch" description:"Branch with the changes"`
	BaseBranch     string   `json:"base_branch" metadata:"base_branch" description:"Branch it merges into"`
	HeadRepo       string   `json:"head_repository" metadata:"head_repository" description:"Owner and name of the repository the changes come from; another one for a fork"`
	Labels         []string `json:"labels" metadata:"labels" description:"Labels"`
	Assignees      []string `json:"assignees" metadata:"assignees" description:"Logins of assignees"`
	Reviewers      []string `json:"reviewers" metadata:"reviewers" description:"Logins of requested reviewers"`
	URL            string   `json:"url" metadata:"url" description:"Pull request web URL"`
	State          string   `json:"state" metadata:"state" description:"open, closed or merged. Closed and merged pull requests are catalogued only when Marmot opened them"`
	OpenedByMarmot bool     `json:"opened_by_marmot" metadata:"opened_by_marmot" description:"Whether the plugin opened it: its head is a tools.branch_prefix branch in this repository, never a fork's"`
	CreatedAt      string   `json:"created_at" metadata:"created_at" description:"When it was opened"`
	ClosedAt       string   `json:"closed_at" metadata:"closed_at" description:"When it was closed or merged"`
	MergedAt       string   `json:"merged_at" metadata:"merged_at" description:"When it was merged"`
}

// IssueFields represents Gitea issue metadata fields
// +marmot:metadata
type IssueFields struct {
	Repository string   `json:"repository" metadata:"repository" description:"Owner and name of the repository (owner/repository)"`
	Number     int      `json:"number" metadata:"number" description:"Issue number"`
	Title      string   `json:"title" metadata:"title" description:"Title"`
	Author     string   `json:"author" metadata:"author" description:"Login of who opened it"`
	Labels     []string `json:"labels" metadata:"labels" description:"Labels"`
	Assignees  []string `json:"assignees" metadata:"assignees" description:"Logins of assignees"`
	URL        string   `json:"url" metadata:"url" description:"Issue web URL"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When it was opened"`
}

// WorkflowFields represents Gitea Actions workflow metadata fields
// +marmot:metadata
type WorkflowFields struct {
	Repository string `json:"repository" metadata:"repository" description:"Owner and name of the repository (owner/repository)"`
	Workflow   string `json:"workflow" metadata:"workflow" description:"Workflow name, from its file, or the file name when it has none"`
	Path       string `json:"path" metadata:"path" description:"Path of the workflow file on the default branch"`
	State      string `json:"state" metadata:"state" description:"active, or disabled when someone turned it off; absent on a server that does not say"`
	URL        string `json:"url" metadata:"url" description:"Workflow file web URL"`
}

// PackageFields represents Gitea package metadata fields
// +marmot:metadata
type PackageFields struct {
	Owner       string `json:"owner" metadata:"owner" description:"Organisation or user that owns the package"`
	PackageType string `json:"package_type" metadata:"package_type" description:"Package type, such as container, npm, pypi or generic"`
	Package     string `json:"package" metadata:"package" description:"Package name"`
	Repository  string `json:"repository" metadata:"repository" description:"Owner and name of the repository the package is linked to"`
	URL         string `json:"url" metadata:"url" description:"Package web URL"`
}
