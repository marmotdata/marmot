package harness

import (
	"net/http"
	"testing"
)

// AssertRunError checks that Marmot shows want as the error of one recorded run of an asset, and shows the run failed.
func AssertRunError(t testing.TB, c *Client, mrn, runID, want string) {
	t.Helper()
	a := c.AssetByMRN(t, mrn)
	if a == nil {
		t.Errorf("asset %s is not in Marmot", mrn)
		return
	}
	var got struct {
		RunHistory []struct {
			RunID        string `json:"run_id"`
			Status       string `json:"status"`
			ErrorMessage string `json:"error_message"`
		} `json:"run_history"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/run-history/"+a.ID, nil, http.StatusOK, &got)
	for _, r := range got.RunHistory {
		if r.RunID != runID {
			continue
		}
		if r.Status != "FAIL" || r.ErrorMessage != want {
			t.Errorf("%s: run %s has status %s and error %q, want FAIL and %q", mrn, runID, r.Status, r.ErrorMessage, want)
		}
		return
	}
	t.Errorf("%s: run %s is not in its run history: %+v", mrn, runID, got.RunHistory)
}
