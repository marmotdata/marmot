package dagster

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// The GraphQL documents the tools and the trigger send. Discovery never sends any of them.

// gqlError is a GraphQL union that resolved to one of Dagster's error members, such as RunNotFoundError or UnauthorizedError.
type gqlError struct {
	Typename string
	Message  string
}

func (e *gqlError) Error() string {
	if e.Message == "" {
		return "dagster returned " + e.Typename
	}
	return fmt.Sprintf("dagster returned %s: %s", e.Typename, e.Message)
}

func (e *gqlError) notFound() bool { return strings.HasSuffix(e.Typename, "NotFoundError") }

// unionResult is unionError for the tools: an error member becomes a gqlError so its kind decides the gRPC code.
func unionResult(typename, want, message string) error {
	if typename == want {
		return nil
	}
	if typename == "" {
		return fmt.Errorf("dagster returned no %s", want)
	}
	return &gqlError{Typename: typename, Message: message}
}

// RunOrigin is the code location and repository a run was launched from.
type RunOrigin struct {
	RepositoryLocationName string `json:"repositoryLocationName"`
	RepositoryName         string `json:"repositoryName"`
}

// runInfo is a run as the tools and the trigger read it. Times are epoch seconds.
type runInfo struct {
	RunID            string          `json:"runId"`
	JobName          string          `json:"jobName"`
	Status           string          `json:"status"`
	CreationTime     float64         `json:"creationTime"`
	StartTime        *float64        `json:"startTime"`
	EndTime          *float64        `json:"endTime"`
	UpdateTime       *float64        `json:"updateTime"`
	ParentRunID      *string         `json:"parentRunId"`
	RootRunID        *string         `json:"rootRunId"`
	CanTerminate     bool            `json:"canTerminate"`
	RunConfig        json.RawMessage `json:"runConfig"`
	RepositoryOrigin *RunOrigin      `json:"repositoryOrigin"`
	Tags             []Tag           `json:"tags"`
	StepStats        []StepStat      `json:"stepStats"`
}

const runFields = `runId
        jobName
        status
        creationTime
        startTime
        endTime
        updateTime
        parentRunId
        rootRunId
        canTerminate
        runConfig
        repositoryOrigin { repositoryLocationName repositoryName }
        tags { key value }
        stepStats { stepKey status startTime endTime }`

const toolRunsQuery = `query MarmotToolRuns($filter: RunsFilter!, $limit: Int!) {
  runsOrError(filter: $filter, limit: $limit) {
    __typename
    ... on Runs {
      results {
        ` + runFields + `
      }
    }
    ... on Error { message }
  }
}`

const toolRunQuery = `query MarmotToolRun($runId: ID!) {
  runOrError(runId: $runId) {
    __typename
    ... on Run {
      ` + runFields + `
    }
    ... on Error { message }
  }
}`

// runFilter narrows a list of runs. Empty fields do not filter.
type runFilter struct {
	Job          string
	Statuses     []string
	UpdatedAfter float64
}

// listRuns returns runs newest first.
func (c *Client) listRuns(ctx context.Context, f runFilter, limit int) ([]runInfo, error) {
	filter := map[string]any{}
	if f.Job != "" {
		filter["pipelineName"] = f.Job
	}
	if len(f.Statuses) > 0 {
		filter["statuses"] = f.Statuses
	}
	if f.UpdatedAfter > 0 {
		filter["updatedAfter"] = f.UpdatedAfter
	}
	var out struct {
		RunsOrError struct {
			Typename string    `json:"__typename"`
			Results  []runInfo `json:"results"`
			Message  string    `json:"message"`
		} `json:"runsOrError"`
	}
	if err := c.do(ctx, toolRunsQuery, map[string]any{"filter": filter, "limit": limit}, &out); err != nil {
		return nil, err
	}
	if err := unionResult(out.RunsOrError.Typename, "Runs", out.RunsOrError.Message); err != nil {
		return nil, err
	}
	return out.RunsOrError.Results, nil
}

// getRun reads one run.
func (c *Client) getRun(ctx context.Context, runID string) (*runInfo, error) {
	var out struct {
		RunOrError struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
			runInfo
		} `json:"runOrError"`
	}
	if err := c.do(ctx, toolRunQuery, map[string]any{"runId": runID}, &out); err != nil {
		return nil, err
	}
	if err := unionResult(out.RunOrError.Typename, "Run", out.RunOrError.Message); err != nil {
		return nil, err
	}
	r := out.RunOrError.runInfo
	return &r, nil
}

// latestRunID is the ID of a job's newest run, or "" when it has none.
func (c *Client) latestRunID(ctx context.Context, job string) (string, error) {
	runs, err := c.listRuns(ctx, runFilter{Job: job}, 1)
	if err != nil || len(runs) == 0 {
		return "", err
	}
	return runs[0].RunID, nil
}

// runEvent is one entry of a run's event log.
type runEvent struct {
	Typename  string  `json:"__typename"`
	Message   string  `json:"message"`
	Timestamp string  `json:"timestamp"`
	Level     string  `json:"level"`
	EventType *string `json:"eventType"`
	StepKey   *string `json:"stepKey"`
	Error     *struct {
		Message   string  `json:"message"`
		ClassName *string `json:"className"`
		// Cause is the exception the op raised when Message is Dagster's wrapper around it.
		Cause *struct {
			Message   string  `json:"message"`
			ClassName *string `json:"className"`
		} `json:"cause"`
	} `json:"error"`
}

const logsQuery = `query MarmotRunLogs($runId: ID!, $afterCursor: String, $limit: Int) {
  logsForRun(runId: $runId, afterCursor: $afterCursor, limit: $limit) {
    __typename
    ... on EventConnection {
      cursor
      hasMore
      events {
        __typename
        ... on MessageEvent { message timestamp level eventType }
        ... on StepEvent { stepKey }
        ... on ExecutionStepFailureEvent { error { message className cause { message className } } }
        ... on RunFailureEvent { error { message className cause { message className } } }
      }
    }
    ... on Error { message }
  }
}`

// runLogPage reads one page of a run's event log, oldest first.
func (c *Client) runLogPage(ctx context.Context, runID, cursor string, limit int) ([]runEvent, string, bool, error) {
	vars := map[string]any{"runId": runID, "limit": limit}
	if cursor != "" {
		vars["afterCursor"] = cursor
	}
	var out struct {
		LogsForRun struct {
			Typename string     `json:"__typename"`
			Message  string     `json:"message"`
			Cursor   string     `json:"cursor"`
			HasMore  bool       `json:"hasMore"`
			Events   []runEvent `json:"events"`
		} `json:"logsForRun"`
	}
	if err := c.do(ctx, logsQuery, vars, &out); err != nil {
		return nil, "", false, err
	}
	if err := unionResult(out.LogsForRun.Typename, "EventConnection", out.LogsForRun.Message); err != nil {
		return nil, "", false, err
	}
	return out.LogsForRun.Events, out.LogsForRun.Cursor, out.LogsForRun.HasMore, nil
}

// materialization is one recorded materialization of an asset. Timestamp is epoch milliseconds as a string.
type materialization struct {
	RunID           string  `json:"runId"`
	Timestamp       string  `json:"timestamp"`
	Partition       *string `json:"partition"`
	StepKey         *string `json:"stepKey"`
	MetadataEntries []struct {
		Typename string `json:"__typename"`
		Label    string `json:"label"`
	} `json:"metadataEntries"`
}

const materializationsQuery = `query MarmotMaterializations($assetKey: AssetKeyInput!, $limit: Int!) {
  assetOrError(assetKey: $assetKey) {
    __typename
    ... on Asset {
      hasDefinitionOrRecord
      assetMaterializations(limit: $limit) {
        runId
        timestamp
        partition
        stepKey
        metadataEntries { __typename label }
      }
    }
    ... on Error { message }
  }
}`

// assetMaterializations returns an asset's newest materializations, newest first, and whether Dagster knows the asset at all.
func (c *Client) assetMaterializations(ctx context.Context, path []string, limit int) ([]materialization, bool, error) {
	var out struct {
		AssetOrError struct {
			Typename              string            `json:"__typename"`
			Message               string            `json:"message"`
			HasDefinitionOrRecord bool              `json:"hasDefinitionOrRecord"`
			AssetMaterializations []materialization `json:"assetMaterializations"`
		} `json:"assetOrError"`
	}
	if err := c.do(ctx, materializationsQuery, map[string]any{"assetKey": map[string]any{"path": path}, "limit": limit}, &out); err != nil {
		return nil, false, err
	}
	if err := unionResult(out.AssetOrError.Typename, "Asset", out.AssetOrError.Message); err != nil {
		return nil, false, err
	}
	return out.AssetOrError.AssetMaterializations, out.AssetOrError.HasDefinitionOrRecord, nil
}

const configValidQuery = `query MarmotConfigValid($pipeline: PipelineSelector!, $runConfigData: RunConfigData) {
  isPipelineConfigValid(pipeline: $pipeline, mode: "default", runConfigData: $runConfigData) {
    __typename
    ... on RunConfigValidationInvalid { errors { message } }
    ... on Error { message }
  }
}`

// configErrors asks Dagster to check a run config against the job's config schema and returns its complaints, none when the config is valid.
func (c *Client) configErrors(ctx context.Context, sel PipelineSelector, runConfig map[string]any) ([]string, error) {
	var out struct {
		Result struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
			Errors   []struct {
				Message string `json:"message"`
			} `json:"errors"`
		} `json:"isPipelineConfigValid"`
	}
	if err := c.do(ctx, configValidQuery, map[string]any{"pipeline": sel, "runConfigData": runConfig}, &out); err != nil {
		return nil, err
	}
	if out.Result.Typename == "RunConfigValidationInvalid" {
		msgs := make([]string, 0, len(out.Result.Errors))
		for _, e := range out.Result.Errors {
			msgs = append(msgs, e.Message)
		}
		if len(msgs) == 0 {
			msgs = []string{"the run config does not match the job's config schema"}
		}
		return msgs, nil
	}
	return nil, unionResult(out.Result.Typename, "PipelineConfigValidationValid", out.Result.Message)
}

const launchRunMutation = `mutation MarmotLaunchRun($executionParams: ExecutionParams!) {
  launchRun(executionParams: $executionParams) {
    __typename
    ... on LaunchRunSuccess { run { runId status } }
    ... on RunConfigValidationInvalid { errors { message } }
    ... on Error { message }
  }
}`

const reexecuteMutation = `mutation MarmotReexecute($reexecutionParams: ReexecutionParams!) {
  launchRunReexecution(reexecutionParams: $reexecutionParams) {
    __typename
    ... on LaunchRunSuccess { run { runId status } }
    ... on RunConfigValidationInvalid { errors { message } }
    ... on Error { message }
  }
}`

// launched is the run a launch or re-execution created.
type launched struct {
	RunID  string `json:"runId"`
	Status string `json:"status"`
}

type launchResult struct {
	Typename string   `json:"__typename"`
	Message  string   `json:"message"`
	Run      launched `json:"run"`
	Errors   []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (r launchResult) result() (*launched, error) {
	if r.Typename == "RunConfigValidationInvalid" && len(r.Errors) > 0 {
		return nil, &gqlError{Typename: r.Typename, Message: r.Errors[0].Message}
	}
	if err := unionResult(r.Typename, "LaunchRunSuccess", r.Message); err != nil {
		return nil, err
	}
	return &r.Run, nil
}

// launchRun starts a run of one job with a run config and tags.
func (c *Client) launchRun(ctx context.Context, sel PipelineSelector, runConfig map[string]any, tags []Tag) (*launched, error) {
	params := map[string]any{
		"selector":          map[string]any{"jobName": sel.PipelineName, "repositoryName": sel.RepositoryName, "repositoryLocationName": sel.RepositoryLocationName},
		"runConfigData":     runConfig,
		"executionMetadata": map[string]any{"tags": tags},
	}
	var out struct {
		LaunchRun launchResult `json:"launchRun"`
	}
	if err := c.do(ctx, launchRunMutation, map[string]any{"executionParams": params}, &out); err != nil {
		return nil, err
	}
	return out.LaunchRun.result()
}

// reexecuteFromFailure starts a new run of a failed run's job that runs its failed steps and the steps after them.
func (c *Client) reexecuteFromFailure(ctx context.Context, runID string, tags []Tag) (*launched, error) {
	params := map[string]any{"parentRunId": runID, "strategy": "FROM_FAILURE", "extraTags": tags}
	var out struct {
		Result launchResult `json:"launchRunReexecution"`
	}
	if err := c.do(ctx, reexecuteMutation, map[string]any{"reexecutionParams": params}, &out); err != nil {
		return nil, err
	}
	return out.Result.result()
}

const terminateMutation = `mutation MarmotTerminate($runId: String!) {
  terminateRun(runId: $runId, terminatePolicy: SAFE_TERMINATE) {
    __typename
    ... on TerminateRunSuccess { run { status } }
    ... on TerminateRunFailure { message }
    ... on Error { message }
  }
}`

// terminateRun asks Dagster to stop a run that has not finished.
func (c *Client) terminateRun(ctx context.Context, runID string) error {
	var out struct {
		Result struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
		} `json:"terminateRun"`
	}
	if err := c.do(ctx, terminateMutation, map[string]any{"runId": runID}, &out); err != nil {
		return err
	}
	return unionResult(out.Result.Typename, "TerminateRunSuccess", out.Result.Message)
}

// instigator is a schedule or a sensor: its state and the jobs it launches.
type instigator struct {
	Name    string
	StateID string
	Status  string
	Jobs    []string
}

const scheduleQuery = `query MarmotSchedule($selector: ScheduleSelector!) {
  scheduleOrError(scheduleSelector: $selector) {
    __typename
    ... on Schedule { name pipelineName scheduleState { id status } }
    ... on Error { message }
  }
}`

const sensorQuery = `query MarmotSensor($selector: SensorSelector!) {
  sensorOrError(sensorSelector: $selector) {
    __typename
    ... on Sensor { name targets { pipelineName } sensorState { id status } }
    ... on Error { message }
  }
}`

// getSchedule reads one schedule of a repository.
func (c *Client) getSchedule(ctx context.Context, repo RepositorySelector, name string) (*instigator, error) {
	sel := map[string]any{"repositoryName": repo.RepositoryName, "repositoryLocationName": repo.RepositoryLocationName, "scheduleName": name}
	var out struct {
		Result struct {
			Typename      string `json:"__typename"`
			Message       string `json:"message"`
			Name          string `json:"name"`
			PipelineName  string `json:"pipelineName"`
			ScheduleState struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"scheduleState"`
		} `json:"scheduleOrError"`
	}
	if err := c.do(ctx, scheduleQuery, map[string]any{"selector": sel}, &out); err != nil {
		return nil, err
	}
	r := out.Result
	if err := unionResult(r.Typename, "Schedule", r.Message); err != nil {
		return nil, err
	}
	return &instigator{Name: r.Name, StateID: r.ScheduleState.ID, Status: r.ScheduleState.Status, Jobs: []string{r.PipelineName}}, nil
}

// getSensor reads one sensor of a repository.
func (c *Client) getSensor(ctx context.Context, repo RepositorySelector, name string) (*instigator, error) {
	sel := map[string]any{"repositoryName": repo.RepositoryName, "repositoryLocationName": repo.RepositoryLocationName, "sensorName": name}
	var out struct {
		Result struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
			Name     string `json:"name"`
			Targets  []struct {
				PipelineName string `json:"pipelineName"`
			} `json:"targets"`
			SensorState struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"sensorState"`
		} `json:"sensorOrError"`
	}
	if err := c.do(ctx, sensorQuery, map[string]any{"selector": sel}, &out); err != nil {
		return nil, err
	}
	r := out.Result
	if err := unionResult(r.Typename, "Sensor", r.Message); err != nil {
		return nil, err
	}
	in := &instigator{Name: r.Name, StateID: r.SensorState.ID, Status: r.SensorState.Status}
	for _, t := range r.Targets {
		in.Jobs = append(in.Jobs, t.PipelineName)
	}
	return in, nil
}

const startScheduleMutation = `mutation MarmotStartSchedule($selector: ScheduleSelector!) {
  startSchedule(scheduleSelector: $selector) {
    __typename
    ... on ScheduleStateResult { scheduleState { status } }
    ... on Error { message }
  }
}`

const stopScheduleMutation = `mutation MarmotStopSchedule($id: String!) {
  stopRunningSchedule(id: $id) {
    __typename
    ... on ScheduleStateResult { scheduleState { status } }
    ... on Error { message }
  }
}`

const startSensorMutation = `mutation MarmotStartSensor($selector: SensorSelector!) {
  startSensor(sensorSelector: $selector) {
    __typename
    ... on Sensor { sensorState { status } }
    ... on Error { message }
  }
}`

const stopSensorMutation = `mutation MarmotStopSensor($id: String!) {
  stopSensor(id: $id) {
    __typename
    ... on StopSensorMutationResult { instigationState { status } }
    ... on Error { message }
  }
}`

// setScheduleRunning starts or stops a schedule.
func (c *Client) setScheduleRunning(ctx context.Context, repo RepositorySelector, s *instigator, running bool) error {
	var out struct {
		Start *struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
		} `json:"startSchedule"`
		Stop *struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
		} `json:"stopRunningSchedule"`
	}
	if running {
		sel := map[string]any{"repositoryName": repo.RepositoryName, "repositoryLocationName": repo.RepositoryLocationName, "scheduleName": s.Name}
		if err := c.do(ctx, startScheduleMutation, map[string]any{"selector": sel}, &out); err != nil {
			return err
		}
		if out.Start == nil {
			return fmt.Errorf("dagster returned no startSchedule result")
		}
		return unionResult(out.Start.Typename, "ScheduleStateResult", out.Start.Message)
	}
	if err := c.do(ctx, stopScheduleMutation, map[string]any{"id": s.StateID}, &out); err != nil {
		return err
	}
	if out.Stop == nil {
		return fmt.Errorf("dagster returned no stopRunningSchedule result")
	}
	return unionResult(out.Stop.Typename, "ScheduleStateResult", out.Stop.Message)
}

// setSensorRunning starts or stops a sensor.
func (c *Client) setSensorRunning(ctx context.Context, repo RepositorySelector, s *instigator, running bool) error {
	var out struct {
		Start *struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
		} `json:"startSensor"`
		Stop *struct {
			Typename string `json:"__typename"`
			Message  string `json:"message"`
		} `json:"stopSensor"`
	}
	if running {
		sel := map[string]any{"repositoryName": repo.RepositoryName, "repositoryLocationName": repo.RepositoryLocationName, "sensorName": s.Name}
		if err := c.do(ctx, startSensorMutation, map[string]any{"selector": sel}, &out); err != nil {
			return err
		}
		if out.Start == nil {
			return fmt.Errorf("dagster returned no startSensor result")
		}
		return unionResult(out.Start.Typename, "Sensor", out.Start.Message)
	}
	if err := c.do(ctx, stopSensorMutation, map[string]any{"id": s.StateID}, &out); err != nil {
		return err
	}
	if out.Stop == nil {
		return fmt.Errorf("dagster returned no stopSensor result")
	}
	return unionResult(out.Stop.Typename, "StopSensorMutationResult", out.Stop.Message)
}
