package gitlab

// GroupFields represents GitLab group metadata fields
// +marmot:metadata
type GroupFields struct {
	GroupID    int    `json:"group_id" metadata:"group_id" description:"GitLab group ID"`
	FullPath   string `json:"full_path" metadata:"full_path" description:"Full path of the group, such as acme/data"`
	Visibility string `json:"visibility" metadata:"visibility" description:"Visibility (public, internal, private)"`
	URL        string `json:"url" metadata:"url" description:"Group web URL"`
	CreatedAt  string `json:"created_at" metadata:"created_at" description:"When the group was created"`
}

// ProjectFields represents GitLab project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID      int      `json:"project_id" metadata:"project_id" description:"GitLab project ID"`
	FullPath       string   `json:"full_path" metadata:"full_path" description:"Full path of the project, such as acme/data/pipelines"`
	Namespace      string   `json:"namespace" metadata:"namespace" description:"Group or user the project belongs to"`
	DefaultBranch  string   `json:"default_branch" metadata:"default_branch" description:"Default branch"`
	Visibility     string   `json:"visibility" metadata:"visibility" description:"Visibility (public, internal, private)"`
	Archived       bool     `json:"archived" metadata:"archived" description:"Whether the project is archived and read-only"`
	ForkedFrom     string   `json:"forked_from" metadata:"forked_from" description:"Project this one was forked from"`
	Topics         []string `json:"topics" metadata:"topics" description:"Project topics"`
	URL            string   `json:"url" metadata:"url" description:"Project web URL"`
	Stars          int      `json:"stars" metadata:"stars" description:"Number of stars"`
	Forks          int      `json:"forks" metadata:"forks" description:"Number of forks"`
	OpenIssues     int      `json:"open_issues" metadata:"open_issues" description:"Open issues"`
	Owner          string   `json:"owner" metadata:"owner" description:"First default code owner, from the catch-all rule in CODEOWNERS"`
	Owners         []string `json:"owners" metadata:"owners" description:"Default code owners, from the catch-all rule in CODEOWNERS"`
	CreatedAt      string   `json:"created_at" metadata:"created_at" description:"When the project was created"`
	LastActivityAt string   `json:"last_activity_at" metadata:"last_activity_at" description:"When anything last happened in the project"`
}

// BranchFields represents GitLab branch metadata fields
// +marmot:metadata
type BranchFields struct {
	Project     string `json:"project" metadata:"project" description:"Full path of the project"`
	Branch      string `json:"branch" metadata:"branch" description:"Branch name"`
	Default     bool   `json:"default" metadata:"default" description:"Whether this is the project's default branch"`
	Protected   bool   `json:"protected" metadata:"protected" description:"Whether the branch is protected"`
	Merged      bool   `json:"merged" metadata:"merged" description:"Whether the branch is merged into the default branch"`
	CommitSHA   string `json:"commit_sha" metadata:"commit_sha" description:"Commit the branch points at"`
	CommittedAt string `json:"committed_at" metadata:"committed_at" description:"When that commit was made"`
	URL         string `json:"url" metadata:"url" description:"Branch web URL"`
}

// MergeRequestFields represents GitLab merge request metadata fields
// +marmot:metadata
type MergeRequestFields struct {
	Project      string   `json:"project" metadata:"project" description:"Full path of the project"`
	IID          int      `json:"iid" metadata:"iid" description:"Merge request number within the project"`
	Title        string   `json:"title" metadata:"title" description:"Title"`
	State        string   `json:"state" metadata:"state" description:"State"`
	Draft        bool     `json:"draft" metadata:"draft" description:"Whether it is a draft"`
	SourceBranch string   `json:"source_branch" metadata:"source_branch" description:"Branch with the changes"`
	TargetBranch string   `json:"target_branch" metadata:"target_branch" description:"Branch it merges into"`
	FromFork     bool     `json:"from_fork" metadata:"from_fork" description:"Whether the changes come from a fork"`
	Author       string   `json:"author" metadata:"author" description:"Username of who opened it"`
	Assignees    []string `json:"assignees" metadata:"assignees" description:"Usernames of assignees"`
	Reviewers    []string `json:"reviewers" metadata:"reviewers" description:"Usernames of reviewers"`
	Owner        string   `json:"owner" metadata:"owner" description:"Owner: the first assignee"`
	Owners       []string `json:"owners" metadata:"owners" description:"Owners: the assignees"`
	Labels       []string `json:"labels" metadata:"labels" description:"Labels"`
	URL          string   `json:"url" metadata:"url" description:"Merge request web URL"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When it was opened"`
	UpdatedAt    string   `json:"updated_at" metadata:"updated_at" description:"When it was last updated"`
}

// IssueFields represents GitLab issue metadata fields
// +marmot:metadata
type IssueFields struct {
	Project   string   `json:"project" metadata:"project" description:"Full path of the project"`
	IID       int      `json:"iid" metadata:"iid" description:"Issue number within the project"`
	Title     string   `json:"title" metadata:"title" description:"Title"`
	State     string   `json:"state" metadata:"state" description:"State"`
	Author    string   `json:"author" metadata:"author" description:"Username of who opened it"`
	Assignees []string `json:"assignees" metadata:"assignees" description:"Usernames of assignees"`
	Owner     string   `json:"owner" metadata:"owner" description:"Owner: the first assignee"`
	Owners    []string `json:"owners" metadata:"owners" description:"Owners: the assignees"`
	Labels    []string `json:"labels" metadata:"labels" description:"Labels"`
	Milestone string   `json:"milestone" metadata:"milestone" description:"Milestone"`
	DueDate   string   `json:"due_date" metadata:"due_date" description:"Due date"`
	Comments  int      `json:"comments" metadata:"comments" description:"Number of comments"`
	URL       string   `json:"url" metadata:"url" description:"Issue web URL"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When it was opened"`
	UpdatedAt string   `json:"updated_at" metadata:"updated_at" description:"When it was last updated"`
}
