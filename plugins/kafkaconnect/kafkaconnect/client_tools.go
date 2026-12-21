package kafkaconnect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
)

// The calls the tools and triggers make. They read and change only a connector's runtime state, never its config.

// connectorStatuses returns the status of every connector, keyed by name. It asks for the status alone, so no config, which can hold credentials, is read. A worker older than Kafka 2.3 answers the bare list of names, and each connector's status is read in turn.
func (c *client) connectorStatuses(ctx context.Context) (map[string]connectorStatus, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/connectors", url.Values{"expand": {"status"}}, nil, &raw); err != nil {
		return nil, err
	}
	if isJSONArray(raw) {
		var names []string
		if err := json.Unmarshal(raw, &names); err != nil {
			return nil, fmt.Errorf("decoding connector names: %w", err)
		}
		sort.Strings(names)
		out := make(map[string]connectorStatus, len(names))
		for _, name := range names {
			s, err := c.connectorStatus(ctx, name)
			if err != nil {
				return nil, err
			}
			out[name] = *s
		}
		return out, nil
	}
	var expanded map[string]struct {
		Status *connectorStatus `json:"status"`
	}
	if err := json.Unmarshal(raw, &expanded); err != nil {
		return nil, fmt.Errorf("decoding connector statuses: %w", err)
	}
	out := make(map[string]connectorStatus, len(expanded))
	for name, entry := range expanded {
		if entry.Status == nil {
			s, err := c.connectorStatus(ctx, name)
			if err != nil {
				return nil, err
			}
			out[name] = *s
			continue
		}
		out[name] = *entry.Status
	}
	return out, nil
}

func connectorPath(name string) string {
	return "/connectors/" + url.PathEscape(name)
}

// pauseConnector asks the workers to pause a connector and its tasks. Connect answers at once and pauses them shortly after.
func (c *client) pauseConnector(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodPut, connectorPath(name)+"/pause", nil, nil, nil)
}

// resumeConnector asks the workers to resume a paused connector and its tasks.
func (c *client) resumeConnector(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodPut, connectorPath(name)+"/resume", nil, nil, nil)
}

// restartConnector restarts a connector instance and, when asked, its tasks or only the failed ones (KIP-745, Kafka 3.0). It returns the state Connect reports for what it is restarting, and whether the worker took the two flags: a worker older than 3.0 ignores them, restarts the connector instance alone and answers 204.
func (c *client) restartConnector(ctx context.Context, name string, includeTasks, onlyFailed bool) (*connectorStatus, bool, error) {
	query := url.Values{
		"includeTasks": {strconv.FormatBool(includeTasks)},
		"onlyFailed":   {strconv.FormatBool(onlyFailed)},
	}
	var status connectorStatus
	code, err := c.call(ctx, http.MethodPost, connectorPath(name)+"/restart", query, nil, &status)
	if err != nil {
		return nil, false, err
	}
	if code == http.StatusNoContent {
		return nil, !includeTasks && !onlyFailed, nil
	}
	return &status, true, nil
}

// restartTask restarts one task of a connector.
func (c *client) restartTask(ctx context.Context, name string, task int) error {
	return c.do(ctx, http.MethodPost, connectorPath(name)+"/tasks/"+strconv.Itoa(task)+"/restart", nil, nil, nil)
}
