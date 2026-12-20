package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The triage tools label and assign issues and pull requests in the repositories of tools.repos, whoever opened them. They never create a label or touch anything but the one label or assignee they name.

const (
	// maxLabelName is GitHub's limit on a label's name.
	maxLabelName = 50
	// maxAssignees is GitHub's limit on an issue's assignees.
	maxAssignees = 10
)

var (
	triageNumberParam = pluginsdk.ToolParam{
		Name: "number", Description: "Number of the issue or pull request", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<31 - 1,
	}
	labelParam = pluginsdk.ToolParam{
		Name: "label", Description: "Name of a label that already exists in the repository, such as needs-triage. Case is ignored", Type: pluginsdk.ParamString, Required: true, MaxLength: maxLabelName,
	}
	assigneeParam = pluginsdk.ToolParam{
		Name: "assignee", Description: "GitHub login of the person, such as octocat", Type: pluginsdk.ParamString, Required: true, MaxLength: 39, Pattern: `[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})`,
	}
)

func issueTriageSpecs() []pluginsdk.ToolSpec {
	targets := []pluginsdk.TargetKind{kindIssue, kindPullRequest}
	params := func(p pluginsdk.ToolParam) []pluginsdk.ToolParam {
		return []pluginsdk.ToolParam{repoParam, triageNumberParam, p}
	}
	return []pluginsdk.ToolSpec{
		{
			Name:          toolAddLabel,
			Version:       1,
			Title:         "Add a label to an issue",
			Description:   "Adds a label that already exists in the repository to an issue or pull request. Labels are never created. Undone by removing the label.",
			Targets:       targets,
			Params:        params(labelParam),
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolRemoveLabel,
		},
		{
			Name:          toolRemoveLabel,
			Version:       1,
			Title:         "Remove a label from an issue",
			Description:   "Removes one label from an issue or pull request. The label itself stays in the repository. Undone by adding the label back.",
			Targets:       targets,
			Params:        params(labelParam),
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAddLabel,
		},
		{
			Name:          toolAssignIssue,
			Version:       1,
			Title:         "Assign an issue",
			Description:   "Adds a person who can be assigned in the repository to the assignees of an issue or pull request, keeping the ones already there. GitHub notifies them. Undone by removing them again.",
			Targets:       targets,
			Params:        params(assigneeParam),
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolUnassignIssue,
		},
		{
			Name:          toolUnassignIssue,
			Version:       1,
			Title:         "Unassign an issue",
			Description:   "Removes one person from the assignees of an issue or pull request, keeping the others. Undone by assigning them again.",
			Targets:       targets,
			Params:        params(assigneeParam),
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolAssignIssue,
		},
	}
}

// triageTarget reads the issue or pull request a triage tool names.
func (e *engine) triageTarget(ctx context.Context, r *repository, req pluginsdk.ToolRequest) (*issue, string, pluginsdk.TargetKind, error) {
	number, _ := req.IntParam("number")
	is, err := e.getIssue(ctx, r, number)
	if err != nil {
		return nil, "", "", err
	}
	kind := kindIssue
	if is.PullRequest != nil {
		kind = kindPullRequest
	}
	return is, fmt.Sprintf("%s/%s#%d", e.config.Owner, r.Name, number), kind, nil
}

func sortedLabels(is *issue) []string {
	names := make([]string, 0, len(is.Labels))
	for _, l := range is.Labels {
		names = append(names, l.Name)
	}
	slices.Sort(names)
	return names
}

func (e *engine) setLabel(ctx context.Context, r *repository, req pluginsdk.ToolRequest, add bool) (*prepared, error) {
	is, target, kind, err := e.triageTarget(ctx, r, req)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.StringParam("label"))
	if name == "" {
		return nil, fmt.Errorf("label is empty")
	}
	before := sortedLabels(is)
	i := slices.IndexFunc(before, func(l string) bool { return strings.EqualFold(l, name) })
	repo := repoPath(e.config.Owner, r.Name)
	issuePath := repo + "/issues/" + strconv.Itoa(is.Number)
	switch {
	case add && i >= 0:
		return nil, fmt.Errorf("%s already has the label %s", target, before[i])
	case !add && i < 0:
		return nil, fmt.Errorf("%s has no label %s", target, name)
	case !add:
		name = before[i]
	default:
		var l label
		if err := e.client.do(ctx, "GET", repo+"/labels/"+url.PathEscape(name), nil, nil, &l); err != nil {
			if isNotFound(err) {
				return nil, fmt.Errorf("%s has no label %s, and tools never create one", r.FullName, name)
			}
			return nil, fmt.Errorf("reading label %s: %w", name, err)
		}
		name = l.Name
	}
	after := slices.DeleteFunc(slices.Clone(before), func(l string) bool { return strings.EqualFold(l, name) })
	verb, inverse, diff := "Remove the label "+name+" from", toolAddLabel, "- label: "+strconv.Quote(name)+"\n"
	if add {
		after = append(after, name)
		slices.Sort(after)
		verb, inverse, diff = "Add the label "+name+" to", toolRemoveLabel, "+ label: "+strconv.Quote(name)+"\n"
	}
	number := int64(is.Number)
	return &prepared{
		target:  target,
		kind:    kind,
		summary: fmt.Sprintf("%s %s", verb, target),
		before:  map[string]any{"labels": before},
		after:   map[string]any{"labels": after},
		diff:    diff,
		// Label names may hold spaces and any character, and a precondition is printable ASCII, so the labels are hashed.
		precondition: labelsDigest(before) + "@" + is.UpdatedAt.UTC().Format(time.RFC3339),
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			var labels []label
			var err error
			if add {
				err = e.client.do(ctx, "POST", issuePath+"/labels", nil, map[string][]string{"labels": {name}}, &labels)
			} else {
				err = e.client.do(ctx, "DELETE", issuePath+"/labels/"+url.PathEscape(name), nil, nil, &labels)
			}
			if err != nil {
				return nil, nil, fmt.Errorf("changing the labels of %s: %w", target, err)
			}
			now := make([]string, 0, len(labels))
			for _, l := range labels {
				now = append(now, l.Name)
			}
			slices.Sort(now)
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number, "label": name}}
			return map[string]any{"labels": now}, undo, nil
		},
	}, nil
}

func labelsDigest(names []string) string {
	sum := sha256.Sum256([]byte(strings.Join(names, "\n")))
	return "labels:" + hex.EncodeToString(sum[:])[:16]
}

func assigneeLogins(is *issue) []string {
	logins := make([]string, 0, len(is.Assignees))
	for _, a := range is.Assignees {
		logins = append(logins, a.Login)
	}
	slices.Sort(logins)
	return logins
}

func (e *engine) setAssignee(ctx context.Context, r *repository, req pluginsdk.ToolRequest, add bool) (*prepared, error) {
	is, target, kind, err := e.triageTarget(ctx, r, req)
	if err != nil {
		return nil, err
	}
	login := req.StringParam("assignee")
	if !ownerPattern.MatchString(login) {
		return nil, fmt.Errorf("%q is not a GitHub login", login)
	}
	before := assigneeLogins(is)
	i := slices.IndexFunc(before, func(l string) bool { return strings.EqualFold(l, login) })
	repo := repoPath(e.config.Owner, r.Name)
	switch {
	case add && i >= 0:
		return nil, fmt.Errorf("%s is already assigned to %s", target, before[i])
	case !add && i < 0:
		return nil, fmt.Errorf("%s is not assigned to %s", target, login)
	case !add:
		login = before[i]
	case len(before) >= maxAssignees:
		return nil, fmt.Errorf("%s already has %d assignees, GitHub's limit", target, maxAssignees)
	default:
		// GitHub answers 204 for someone who can be assigned and 404 for anyone else, whom it would silently leave out.
		switch err := e.client.do(ctx, "GET", repo+"/assignees/"+url.PathEscape(login), nil, nil, nil); {
		case statusOf(err) == http.StatusNotFound:
			return nil, fmt.Errorf("%s cannot be assigned in %s", login, r.FullName)
		case err != nil:
			return nil, fmt.Errorf("checking whether %s can be assigned: %w", login, err)
		}
	}
	after := slices.DeleteFunc(slices.Clone(before), func(l string) bool { return strings.EqualFold(l, login) })
	verb, inverse, diff := "Unassign "+login+" from", toolAssignIssue, "- assignee: "+login+"\n"
	var warnings []string
	if add {
		after = append(after, login)
		slices.Sort(after)
		verb, inverse, diff = "Assign "+login+" to", toolUnassignIssue, "+ assignee: "+login+"\n"
		warnings = []string{login + " is notified when assigned, and unassigning later does not recall that"}
	}
	number := int64(is.Number)
	path := repo + "/issues/" + strconv.Itoa(is.Number) + "/assignees"
	return &prepared{
		target:       target,
		kind:         kind,
		summary:      fmt.Sprintf("%s %s", verb, target),
		before:       map[string]any{"assignees": before},
		after:        map[string]any{"assignees": after},
		diff:         diff,
		precondition: strings.Join(before, ",") + "@" + is.UpdatedAt.UTC().Format(time.RFC3339),
		warnings:     warnings,
		run: func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
			method := "POST"
			if !add {
				method = "DELETE"
			}
			var updated issue
			if err := e.client.do(ctx, method, path, nil, map[string][]string{"assignees": {login}}, &updated); err != nil {
				return nil, nil, fmt.Errorf("changing the assignees of %s: %w", target, err)
			}
			now := assigneeLogins(&updated)
			if has := slices.ContainsFunc(now, func(l string) bool { return strings.EqualFold(l, login) }); has != add {
				return nil, nil, fmt.Errorf("GitHub did not change whether %s is assigned to %s", login, target)
			}
			undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"repo": r.Name, "number": number, "assignee": login}}
			return map[string]any{"assignees": now}, undo, nil
		},
	}, nil
}
