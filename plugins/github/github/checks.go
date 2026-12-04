package github

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
)

const (
	// maxCheckPages bounds how many pages of check runs are read, 100 a
	// page. A commit with more is reported as truncated, and never merged.
	maxCheckPages = 3
)

// checkResult is one check run or commit status on a commit, with its
// outcome reduced to success, pending or failure.
type checkResult struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Result string `json:"result"`
	// Conclusion is GitHub's own word for it, such as timed_out.
	Conclusion string `json:"conclusion"`
	URL        string `json:"url,omitempty"`
}

// checkSummary is every check on a commit. State is success when every one
// succeeded, failure when any failed, pending when any is still running and
// none failed, and none when there are no checks at all.
type checkSummary struct {
	State     string        `json:"state"`
	Checks    []checkResult `json:"checks"`
	Truncated bool          `json:"truncated,omitempty"`
}

// checkRunResult reduces a check run. Neutral and skipped count as
// success, as GitHub counts them for required checks.
func checkRunResult(c checkRun) string {
	if c.Status != "completed" {
		return "pending"
	}
	switch c.Conclusion {
	case "success", "neutral", "skipped":
		return "success"
	}
	return "failure"
}

func statusResult(s commitStatus) string {
	switch s.State {
	case "success":
		return "success"
	case "pending":
		return "pending"
	}
	return "failure"
}

// checksOf reads the check runs (Checks: read) and commit statuses (Commit
// statuses: read) on a commit.
func (e *engine) checksOf(ctx context.Context, r *repository, sha string) (*checkSummary, error) {
	repo := repoPath(e.config.Owner, r.Name)
	out := &checkSummary{Checks: []checkResult{}}
	read := 0
	for page := 1; page <= maxCheckPages; page++ {
		var p checkRunPage
		query := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := e.client.do(ctx, "GET", repo+"/commits/"+url.PathEscape(sha)+"/check-runs", query, nil, &p); err != nil {
			return nil, fmt.Errorf("reading the check runs of %s: %w", shortSHA(sha), err)
		}
		for _, c := range p.CheckRuns {
			out.Checks = append(out.Checks, checkResult{
				Name: capText(stripControl(c.Name), maxTitle), Kind: "check_run", Result: checkRunResult(c),
				Conclusion: stripControl(c.Conclusion), URL: c.HTMLURL,
			})
		}
		read += len(p.CheckRuns)
		if read >= p.TotalCount || len(p.CheckRuns) == 0 {
			break
		}
		if page == maxCheckPages {
			out.Truncated = true
		}
	}

	var combined combinedStatus
	if err := e.client.do(ctx, "GET", repo+"/commits/"+url.PathEscape(sha)+"/status", url.Values{"per_page": {"100"}}, nil, &combined); err != nil {
		return nil, fmt.Errorf("reading the commit statuses of %s: %w", shortSHA(sha), err)
	}
	for _, s := range combined.Statuses {
		out.Checks = append(out.Checks, checkResult{
			Name: capText(stripControl(s.Context), maxTitle), Kind: "status", Result: statusResult(s),
			Conclusion: stripControl(s.State), URL: s.TargetURL,
		})
	}
	if combined.TotalCount > len(combined.Statuses) {
		out.Truncated = true
	}

	out.State = "none"
	for _, c := range out.Checks {
		switch {
		case c.Result == "failure":
			out.State = "failure"
		case c.Result == "pending" && out.State != "failure":
			out.State = "pending"
		case out.State == "none":
			out.State = "success"
		}
	}
	return out, nil
}
