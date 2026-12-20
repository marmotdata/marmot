package azuredevops

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// repoKey identifies an Azure Repos repository by project and name, without case, as Azure DevOps compares them.
func repoKey(project, repo string) string {
	return strings.ToLower(project) + "/" + strings.ToLower(repo)
}

// resourceRef is a repository a pipeline reads, resolved to the asset that names it.
type resourceRef struct {
	// key is set for an Azure Repos repository and resolved against the catalogued repositories.
	key string
	// mrn is set for a repository another plugin catalogues.
	mrn string
}

// resolveResource is the single place a pipeline's repository resource becomes an MRN or a repository to look up. An Azure Repos repository named "repo" is in the pipeline's own project and "project/repo" in another; a GitHub repository is the MRN the GitHub plugin gives it, mrn://asset/repository/github/<owner>.<repo>, with no zone, since the plugin cannot know the zone that pipeline uses. Bitbucket and other types are not resolved.
func resolveResource(pipelineProject, typ, name string) (resourceRef, bool) {
	switch strings.ToLower(typ) {
	case "git", "tfsgit":
		proj, repo, ok := strings.Cut(name, "/")
		if !ok {
			proj, repo = pipelineProject, name
		}
		if proj == "" || repo == "" || strings.Contains(repo, "/") {
			return resourceRef{}, false
		}
		return resourceRef{key: repoKey(proj, repo)}, true
	case "github":
		owner, repo, ok := strings.Cut(name, "/")
		if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
			return resourceRef{}, false
		}
		return resourceRef{mrn: mrn.Asset(repositoryType, "GitHub", owner, repo).String()}, true
	}
	return resourceRef{}, false
}
