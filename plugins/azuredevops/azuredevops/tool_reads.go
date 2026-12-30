package azuredevops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxReadFileBytes keeps a file read well under the SDK's cap on a read's output.
	maxReadFileBytes = 200 << 10
	// maxReadText caps one description or comment in a read.
	maxReadText = 8 << 10
	// maxReadComments caps the comments a pull request read returns.
	maxReadComments = 50
	// maxFailedSteps caps the failed steps a run read returns.
	maxFailedSteps  = 20
	defaultRunLimit = 10
)

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// read runs a read tool; ok is false for a write.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, bool, error) {
	var (
		out *pluginsdk.ToolResult
		err error
	)
	switch req.Tool {
	case toolReadFile:
		out, err = e.readFile(ctx, req)
	case toolReadPullRequest:
		out, err = e.readPullRequest(ctx, req)
	case toolReadWorkItem:
		out, err = e.readWorkItem(ctx, req)
	case toolGetRun:
		out, err = e.readRun(ctx, req)
	case toolListRuns:
		out, err = e.listRuns(ctx, req)
	default:
		return nil, false, nil
	}
	return out, true, err
}

func output(target string, kind pluginsdk.TargetKind, summary string, v any) (*pluginsdk.ToolResult, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding the result: %w", err)
	}
	// Everything a read returns can be written by people with access to the project.
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

func (e *engine) readFile(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	proj, repoName, path := req.StringParam("project"), req.StringParam("repo"), req.StringParam("path")
	if err := checkPath(path); err != nil {
		return nil, err
	}
	repo, err := e.c.getRepository(ctx, proj, repoName)
	if err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", proj, repoName, err)
	}
	if err := e.readable(ctx, proj, repo); err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", proj, repoName, err)
	}
	ref := req.StringParam("ref")
	kind := "branch"
	switch {
	case ref == "":
		ref = branchOf(repo.DefaultBranch)
		if ref == "" {
			return nil, refuse("repository %s/%s is empty", proj, repoName)
		}
	case commitPattern.MatchString(ref):
		kind = "commit"
	default:
		if err := checkRef(ref); err != nil {
			return nil, err
		}
	}
	it, err := e.c.getItem(ctx, proj, repo.ID, "/"+path, ref, kind)
	if err != nil {
		return nil, fmt.Errorf("reading %s at %s in %s/%s: %w", path, ref, proj, repoName, err)
	}
	if it.IsFolder || (it.ContentMetadata != nil && it.ContentMetadata.IsBinary) || !utf8.ValidString(it.Content) {
		return nil, refuse("%s at %s is not a text file", path, ref)
	}
	content, truncated := it.Content, false
	if len(content) > maxReadFileBytes {
		content, truncated = capText(content, maxReadFileBytes), true
	}
	return output(fmt.Sprintf("%s/%s:%s", proj, repoName, path), kindFile, fmt.Sprintf("%s at %s in %s/%s", path, ref, proj, repoName), map[string]any{
		"project": proj, "repository": repoName, "path": path, "ref": ref, "object_id": it.ObjectID,
		"content": content, "truncated": truncated,
	})
}

func (e *engine) readPullRequest(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	proj, repoName, number := req.StringParam("project"), req.StringParam("repo"), intParam(req, "number")
	repo, err := e.c.getRepository(ctx, proj, repoName)
	if err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", proj, repoName, err)
	}
	if err := e.readable(ctx, proj, repo); err != nil {
		return nil, fmt.Errorf("reading repository %s/%s: %w", proj, repoName, err)
	}
	pr, err := e.c.getPullRequest(ctx, proj, repo.ID, number)
	if err != nil {
		return nil, fmt.Errorf("reading pull request %d: %w", number, err)
	}
	threads, err := e.c.listThreads(ctx, proj, repo.ID, number)
	if err != nil {
		return nil, fmt.Errorf("reading the comments of pull request %d: %w", number, err)
	}
	var comments []map[string]any
	for _, t := range threads {
		for _, c := range t.Comments {
			// System comments record votes and pushes, which the pull request already shows.
			if c.IsDeleted || c.CommentType == "system" || len(comments) == maxReadComments {
				continue
			}
			comments = append(comments, map[string]any{
				"thread_id": t.ID, "comment_id": c.ID, "thread_status": t.Status,
				"author": c.Author.DisplayName, "content": capText(c.Content, maxReadText),
			})
		}
	}
	reviewers := []map[string]any{}
	for _, r := range pr.Reviewers {
		reviewers = append(reviewers, map[string]any{"name": r.DisplayName, "vote": voteName(r.Vote), "required": r.IsRequired})
	}
	return output(fmt.Sprintf("%s/%s!%d", proj, repoName, number), kindPullRequest, fmt.Sprintf("Pull request %d in %s/%s", number, proj, repoName), map[string]any{
		"number": pr.PullRequestID, "title": pr.Title, "status": pr.Status, "draft": pr.IsDraft,
		"author": pr.CreatedBy.DisplayName, "created_at": pr.CreationDate, "closed_at": pr.ClosedDate,
		"source_branch": branchOf(pr.SourceRefName), "target_branch": branchOf(pr.TargetRefName),
		"source_commit": pr.sourceCommit(), "merge_status": pr.MergeStatus, "labels": nonNil(pr.activeLabels()),
		"reviewers": reviewers, "description": capText(pr.Description, maxReadText), "comments": nonNil(comments),
		"from_fork": pr.ForkSource != nil,
	})
}

// voteName names a reviewer's vote as the web UI does.
func voteName(v int) string {
	switch {
	case v >= 10:
		return "approved"
	case v > 0:
		return "approved with suggestions"
	case v <= -10:
		return "rejected"
	case v < 0:
		return "waiting for author"
	}
	return "no vote"
}

var workItemFields = []string{
	"System.TeamProject", "System.WorkItemType", "System.State", "System.Reason", "System.Title", "System.Tags",
	"System.AssignedTo", "System.AreaPath", "System.IterationPath", "System.CreatedBy", "System.CreatedDate",
	"System.ChangedDate", "System.Description",
}

func (e *engine) readWorkItem(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	proj, id := req.StringParam("project"), intParam(req, "id")
	w, err := e.c.getWorkItem(ctx, proj, id, workItemFields)
	if err != nil {
		return nil, fmt.Errorf("reading work item %d: %w", id, err)
	}
	if !strings.EqualFold(w.field("System.TeamProject"), proj) {
		return nil, refuse("work item %d is not in project %s", id, proj)
	}
	return output(fmt.Sprintf("%s#%d", proj, id), kindWorkItem, fmt.Sprintf("Work item %d in %s", id, proj), map[string]any{
		"id": w.ID, "rev": w.Rev, "type": w.field("System.WorkItemType"), "state": w.field("System.State"),
		"reason": w.field("System.Reason"), "title": w.field("System.Title"), "tags": nonNil(splitTags(w.field("System.Tags"))),
		"assigned_to": w.field("System.AssignedTo"), "area_path": w.field("System.AreaPath"),
		"iteration_path": w.field("System.IterationPath"), "created_by": w.field("System.CreatedBy"),
		"created_at": w.field("System.CreatedDate"), "changed_at": w.field("System.ChangedDate"),
		"description_html": capText(w.field("System.Description"), maxReadText), "url": w.Links.HTML.Href,
	})
}

func runSummary(b *build) map[string]any {
	return map[string]any{
		"run_id": b.ID, "build_number": b.BuildNumber, "status": b.Status, "result": b.Result, "reason": b.Reason,
		"pipeline_id": b.Definition.ID, "pipeline": b.Definition.Name, "source_branch": branchOf(b.SourceBranch),
		"source_version": b.SourceVersion, "requested_for": b.RequestedFor.DisplayName,
		"queued_at": b.QueueTime, "started_at": b.StartTime, "finished_at": b.FinishTime, "url": b.Links.Web.Href,
	}
}

func (e *engine) readRun(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	proj, id := req.StringParam("project"), intParam(req, "run_id")
	b, err := e.c.getBuild(ctx, proj, id)
	if err != nil {
		return nil, fmt.Errorf("reading run %d: %w", id, err)
	}
	out := runSummary(b)
	failed := []map[string]any{}
	if b.Result == "failed" || b.Result == "partiallySucceeded" {
		records, err := e.c.buildTimeline(ctx, proj, id)
		if err != nil {
			return nil, fmt.Errorf("reading the steps of run %d: %w", id, err)
		}
		for _, r := range records {
			if r.Result != "failed" || len(failed) == maxFailedSteps {
				continue
			}
			var errs []string
			for _, is := range r.Issues {
				if is.Type == "error" && len(errs) < 5 {
					errs = append(errs, capText(is.Message, 1024))
				}
			}
			failed = append(failed, map[string]any{"name": r.Name, "type": r.Type, "errors": nonNil(errs)})
		}
	}
	out["failed_steps"] = failed
	return output(fmt.Sprintf("%s/run/%d", proj, id), kindRun, fmt.Sprintf("Run %d of %s: %s %s", id, b.Definition.Name, b.Status, b.Result), out)
}

func (e *engine) listRuns(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	proj, id := req.StringParam("project"), intParam(req, "pipeline_id")
	limit := defaultRunLimit
	if n := intParam(req, "limit"); n > 0 {
		limit = n
	}
	q := url.Values{"definitions": {strconv.Itoa(id)}, "$top": {strconv.Itoa(limit)}, "queryOrder": {"queueTimeDescending"}}
	if br := req.StringParam("branch"); br != "" {
		if err := checkRef(br); err != nil {
			return nil, err
		}
		q.Set("branchName", "refs/heads/"+br)
	}
	builds, err := e.c.listBuilds(ctx, proj, q)
	if err != nil {
		return nil, fmt.Errorf("listing the runs of pipeline %d: %w", id, err)
	}
	if len(builds) > limit {
		builds = builds[:limit]
	}
	runs := []map[string]any{}
	for i := range builds {
		runs = append(runs, runSummary(&builds[i]))
	}
	return output(fmt.Sprintf("%s/pipeline/%d", proj, id), kindPipeline, fmt.Sprintf("Last %d runs of pipeline %d in %s", len(runs), id, proj), map[string]any{"pipeline_id": id, "runs": runs})
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
