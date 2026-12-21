package prefect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog/log"
)

// The calls the tools, the trigger and the asset event lineage make. Paths are the same on a self-hosted server and on Prefect Cloud, below the workspace URL.

// deploymentDetail is what the tools read about one deployment: whether it is paused and the parameters a run may set.
type deploymentDetail struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	FlowID                 string         `json:"flow_id"`
	Paused                 bool           `json:"paused"`
	Updated                string         `json:"updated"`
	ParameterOpenAPISchema map[string]any `json:"parameter_openapi_schema"`
}

// flowRunState is the state object on a flow run, with the message Prefect or the flow wrote.
type flowRunState struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Timestamp string `json:"timestamp"`
	Message   string `json:"message"`
}

// flowRunDetail is one flow run as the tools and the trigger read it. Parameters are decoded only for their names, since values can hold secrets.
type flowRunDetail struct {
	ID                string                     `json:"id"`
	Name              string                     `json:"name"`
	FlowID            string                     `json:"flow_id"`
	DeploymentID      *string                    `json:"deployment_id"`
	StateType         string                     `json:"state_type"`
	StateName         string                     `json:"state_name"`
	State             *flowRunState              `json:"state"`
	ExpectedStartTime string                     `json:"expected_start_time"`
	StartTime         *string                    `json:"start_time"`
	EndTime           *string                    `json:"end_time"`
	TotalRunTime      float64                    `json:"total_run_time"`
	RunCount          int                        `json:"run_count"`
	Tags              []string                   `json:"tags"`
	WorkQueueName     *string                    `json:"work_queue_name"`
	WorkPoolName      *string                    `json:"work_pool_name"`
	Parameters        map[string]json.RawMessage `json:"parameters"`
}

func (r *flowRunDetail) stateID() string {
	if r.State == nil {
		return ""
	}
	return r.State.ID
}

func (r *flowRunDetail) stateMessage() string {
	if r.State == nil {
		return ""
	}
	return r.State.Message
}

func (r *flowRunDetail) deploymentID() string {
	if r.DeploymentID == nil {
		return ""
	}
	return *r.DeploymentID
}

// setStateResult is Prefect's answer to a state change: whether its orchestration rules accepted it, and why not.
type setStateResult struct {
	Status  string `json:"status"`
	Details struct {
		Reason string `json:"reason"`
	} `json:"details"`
	State *flowRunState `json:"state"`
}

// getDeploymentByName reads a deployment by its flow's name and its own, the way Prefect's CLI names one.
func (c *Client) getDeploymentByName(ctx context.Context, flowName, deploymentName string) (*deploymentDetail, error) {
	var d deploymentDetail
	path := "/deployments/name/" + url.PathEscape(flowName) + "/" + url.PathEscape(deploymentName)
	if err := c.do(ctx, http.MethodGet, path, nil, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// getDeployment reads a deployment by id.
func (c *Client) getDeployment(ctx context.Context, id string) (*deploymentDetail, error) {
	var d deploymentDetail
	if err := c.do(ctx, http.MethodGet, "/deployments/"+url.PathEscape(id), nil, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// getFlow reads a flow by id.
func (c *Client) getFlow(ctx context.Context, id string) (*Flow, error) {
	var f Flow
	if err := c.do(ctx, http.MethodGet, "/flows/"+url.PathEscape(id), nil, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// setDeploymentPaused pauses or resumes a deployment's schedules.
func (c *Client) setDeploymentPaused(ctx context.Context, id string, paused bool) error {
	action := "resume_deployment"
	if paused {
		action = "pause_deployment"
	}
	return c.do(ctx, http.MethodPost, "/deployments/"+url.PathEscape(id)+"/"+action, map[string]any{}, nil)
}

// createFlowRun creates a run of a deployment with the given parameters, scheduled now, for a worker to pick up.
func (c *Client) createFlowRun(ctx context.Context, deploymentID string, parameters map[string]any) (*flowRunDetail, error) {
	var r flowRunDetail
	body := map[string]any{"parameters": parameters}
	if err := c.do(ctx, http.MethodPost, "/deployments/"+url.PathEscape(deploymentID)+"/create_flow_run", body, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// getFlowRun reads one flow run.
func (c *Client) getFlowRun(ctx context.Context, id string) (*flowRunDetail, error) {
	var r flowRunDetail
	if err := c.do(ctx, http.MethodGet, "/flow_runs/"+url.PathEscape(id), nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// setFlowRunState asks Prefect to move a flow run to a state, through its orchestration rules.
func (c *Client) setFlowRunState(ctx context.Context, id, stateType, message string) (*setStateResult, error) {
	var out setStateResult
	body := map[string]any{"state": map[string]any{"type": stateType, "message": message}}
	if err := c.do(ctx, http.MethodPost, "/flow_runs/"+url.PathEscape(id)+"/set_state", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// failedRunQuery filters the flow runs the trigger reads.
type failedRunQuery struct {
	// DeploymentIDs limits the runs to these deployments; empty means every run started from a deployment.
	DeploymentIDs []string
	EndedAfter    time.Time
	Limit         int
}

// listFailedRuns returns the runs of deployments that ended Failed or Crashed after a time, newest ended first. Prefect files TimedOut as a Failed state.
func (c *Client) listFailedRuns(ctx context.Context, q failedRunQuery) ([]flowRunDetail, error) {
	deployment := map[string]any{"is_null_": false}
	if len(q.DeploymentIDs) > 0 {
		deployment = map[string]any{"any_": q.DeploymentIDs}
	}
	var runs []flowRunDetail
	err := c.do(ctx, http.MethodPost, "/flow_runs/filter", map[string]any{
		"flow_runs": map[string]any{
			"state":         map[string]any{"type": map[string]any{"any_": []string{"FAILED", "CRASHED"}}},
			"end_time":      map[string]any{"after_": q.EndedAfter.UTC().Format(time.RFC3339Nano)},
			"deployment_id": deployment,
		},
		"sort":   "END_TIME_DESC",
		"limit":  q.Limit,
		"offset": 0,
	}, &runs)
	return runs, err
}

// Asset event names. Prefect 3.4 and later emit them from a @materialize task: a materialization names the asset written and, as related resources in the asset role, the assets it was built from; a reference names an asset read.
const (
	eventAssetMaterialized = "prefect.asset.materialization.succeeded"
	eventAssetReferenced   = "prefect.asset.referenced"
)

// assetEvent is one asset event, with only the fields lineage needs.
type assetEvent struct {
	Event    string            `json:"event"`
	Resource map[string]string `json:"resource"`
	Related  []map[string]string
}

// UnmarshalJSON keeps only the string labels of each related resource.
func (e *assetEvent) UnmarshalJSON(data []byte) error {
	var raw struct {
		Event    string                       `json:"event"`
		Resource map[string]any               `json:"resource"`
		Related  []map[string]json.RawMessage `json:"related"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.Event = raw.Event
	e.Resource = stringLabels(raw.Resource)
	e.Related = nil
	for _, r := range raw.Related {
		labels := map[string]string{}
		for k, v := range r {
			var s string
			if json.Unmarshal(v, &s) == nil {
				labels[k] = s
			}
		}
		e.Related = append(e.Related, labels)
	}
	return nil
}

func stringLabels(m map[string]any) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// eventPage is one page of /events/filter.
type eventPage struct {
	Events   []assetEvent `json:"events"`
	NextPage *string      `json:"next_page"`
}

// eventPageSize is the largest page /events/filter serves.
const eventPageSize = 50

// maxEventPages bounds how many pages of asset events one flow reads. Events come newest first and a flow's runs repeat the same assets, so the newest thousand name every asset its recent runs touched.
const maxEventPages = 20

// assetEventWindow is how far back asset events are read. Prefect drops events after its retention period, seven days by default on a self-hosted server.
const assetEventWindow = 30 * 24 * time.Hour

// listAssetEvents returns the asset events of one flow's runs within the window, newest first. The next page is read through its page token on the configured server, never through the address the server sends.
func (c *Client) listAssetEvents(ctx context.Context, flowID string, now time.Time) ([]assetEvent, error) {
	var page eventPage
	err := c.do(ctx, http.MethodPost, "/events/filter", map[string]any{
		"filter": map[string]any{
			"occurred": map[string]any{"since": now.Add(-assetEventWindow).UTC().Format(time.RFC3339), "until": now.UTC().Format(time.RFC3339)},
			"event":    map[string]any{"name": []string{eventAssetMaterialized, eventAssetReferenced}},
			"related":  map[string]any{"id": []string{"prefect.flow." + flowID}},
			"order":    "DESC",
		},
		"limit": eventPageSize,
	}, &page)
	if err != nil {
		return nil, err
	}
	events := page.Events
	for i := 1; i < maxEventPages && page.NextPage != nil; i++ {
		token, err := pageToken(*page.NextPage)
		if err != nil || token == "" {
			return nil, fmt.Errorf("reading the next page of asset events: %w", err)
		}
		page = eventPage{}
		if err := c.do(ctx, http.MethodGet, "/events/filter/next?page-token="+url.QueryEscape(token), nil, &page); err != nil {
			return nil, err
		}
		events = append(events, page.Events...)
	}
	if page.NextPage != nil {
		log.Debug().Str("flow_id", flowID).Int("events", len(events)).Msg("Read the newest asset events only")
	}
	return events, nil
}

// pageToken reads the page token out of the next-page address Prefect sends.
func pageToken(next string) (string, error) {
	u, err := url.Parse(next)
	if err != nil {
		return "", err
	}
	token := u.Query().Get("page-token")
	if token == "" {
		return "", fmt.Errorf("the next page address carries no page token")
	}
	return token, nil
}
