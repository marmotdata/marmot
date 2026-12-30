//go:build e2e

package harness

import (
	"fmt"
	"net/http"
	"testing"
)

// CreateQueryable creates an unscheduled pipeline that answers queries and returns it, deleted when the test ends.
func (c *Client) CreateQueryable(t testing.TB, pluginID string, config map[string]any) *Pipeline {
	t.Helper()
	p := &Pipeline{}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": UniqueName("e2e-" + pluginID + "-query"), "plugin_id": pluginID, "config": config, "cron_expression": "", "enabled": false, "queryable": true,
	}, http.StatusCreated, p)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	return p
}

// Query runs a statement through Marmot and returns its rows as fmt prints them, or the message of the error it answered with.
func (c *Client) Query(t testing.TB, source, statement string) (rows, failure string) {
	t.Helper()
	r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": source, "statement": statement})
	if r.Status != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		r.Decode(t, &e)
		return "", e.Error
	}
	var res struct {
		Rows [][]any `json:"rows"`
	}
	r.Decode(t, &res)
	return fmt.Sprint(res.Rows), ""
}
