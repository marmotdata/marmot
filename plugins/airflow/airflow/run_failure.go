package airflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/rs/zerolog/log"
)

// maxErrorRuns is how many of a DAG's newest failed runs are asked for their error, as each needs two requests of its own.
const maxErrorRuns = 3

const (
	taskFailedLine  = "Task failed with exception"
	tracebackHeader = "Traceback (most recent call last):"
	errorLevel      = " ERROR - "
)

// logRecord is how a line of an Airflow 2 log begins, unlike the lines of a traceback.
var logRecord = regexp.MustCompile(`^\[\d{4}-\d\d-\d\d[T ]`)

// readRunErrors reads the error of a DAG's newest failed runs from the log of the task that failed, the only place where Airflow keeps it. An account that may not read them is asked once.
func (s *Source) readRunErrors(ctx context.Context, dagID string, runs []DAGRun) {
	asked := 0
	for i := range runs {
		if s.logsRefused {
			return
		}
		if runs[i].State != "failed" {
			continue
		}
		if asked++; asked > maxErrorRuns {
			return
		}
		message, err := s.client.runFailure(ctx, dagID, runs[i].DagRunID)
		if err != nil {
			var refused *httpError
			s.logsRefused = errors.As(err, &refused) && refused.Status == http.StatusForbidden
			log.Debug().Err(err).Str("dag_id", dagID).Str("run_id", runs[i].DagRunID).Msg("Failed to read why a run failed")
			continue
		}
		runs[i].Error = message
	}
}

// runFailure is the error of the first task that failed in a run, or "" when no task did or its log has none.
func (c *Client) runFailure(ctx context.Context, dagID, runID string) (string, error) {
	path, err := c.apiPath(ctx, "/dags/%s/dagRuns/%s/taskInstances", dagID, runID)
	if err != nil {
		return "", err
	}
	body, err := c.doRequest(ctx, http.MethodGet, path, url.Values{"state": {"failed"}, "limit": {"100"}})
	if err != nil {
		return "", err
	}
	var page struct {
		TaskInstances []taskInstance `json:"task_instances"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return "", fmt.Errorf("parsing task instances response: %w", err)
	}
	var first *taskInstance
	for i, ti := range page.TaskInstances {
		if ti.State != nil && *ti.State == "failed" && (first == nil || endedBefore(ti, *first)) {
			first = &page.TaskInstances[i]
		}
	}
	if first == nil {
		return "", nil
	}
	text, content, err := c.taskLogContent(ctx, dagID, runID, first.TaskID, max(first.TryNumber, 1), first.MapIndex)
	if err != nil {
		return "", err
	}
	if content != nil {
		return structuredFailure(content), nil
	}
	return textFailure(text), nil
}

func endedBefore(a, b taskInstance) bool {
	return a.EndDate != nil && (b.EndDate == nil || *a.EndDate < *b.EndDate)
}

// structuredFailure is the exception an Airflow 3 log says the task failed with, or else the last error in it.
func structuredFailure(content json.RawMessage) string {
	var items []json.RawMessage
	_ = json.Unmarshal(content, &items)
	failure := ""
	for _, item := range items {
		var line struct {
			Event string `json:"event"`
			Level string `json:"level"`
			// ErrorDetail begins with the exception that was raised, before the ones that caused it.
			ErrorDetail []struct {
				Type  string `json:"exc_type"`
				Value string `json:"exc_value"`
			} `json:"error_detail"`
		}
		if json.Unmarshal(item, &line) != nil || !strings.EqualFold(line.Level, "error") && !strings.EqualFold(line.Level, "critical") {
			continue
		}
		if len(line.ErrorDetail) > 0 {
			failure = line.ErrorDetail[0].Type + ": " + line.ErrorDetail[0].Value
			if line.Event == taskFailedLine {
				return failure
			}
			continue
		}
		if line.Event != "" {
			failure = line.Event
		}
	}
	if failure == "" {
		return textFailure(strings.Join(logLines(content), "\n"))
	}
	return failure
}

// textFailure is the exception an Airflow 2 log says the task failed with, which ends its traceback, or else the last error in it.
func textFailure(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.Contains(line, taskFailedLine) {
			end := i + 1
			for end < len(lines) && !logRecord.MatchString(lines[end]) {
				end++
			}
			if failure := raised(lines[i:end]); failure != "" {
				return failure
			}
		}
	}
	if failure := raised(lines); failure != "" {
		return failure
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if _, message, ok := strings.Cut(lines[i], errorLevel); ok {
			return message
		}
	}
	return ""
}

// raised is what the last traceback in the lines ends with: the first line after its header that isn't indented.
func raised(lines []string) string {
	failure, inside := "", false
	for i, line := range lines {
		switch {
		case strings.TrimSpace(line) == tracebackHeader:
			inside = true
		case inside && line != "" && line[0] != ' ' && line[0] != '\t':
			failure, inside = strings.Join(lines[i:min(i+3, len(lines))], "\n"), false
		}
	}
	return failure
}
