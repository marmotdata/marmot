package amundsen

import (
	"strings"
	"testing"
)

// TestDashboardQueryReadsGroupURLProperty checks the dashboard query reads the group URL from dashboard_group_url, the property Amundsen's databuilder writes on a Dashboardgroup node and its metadata service reads; the node has no url property, so reading that would always give null.
func TestDashboardQueryReadsGroupURLProperty(t *testing.T) {
	if !strings.Contains(dashboardQuery, "dbg.dashboard_group_url AS group_url") {
		t.Errorf("dashboardQuery does not read dbg.dashboard_group_url as group_url:\n%s", dashboardQuery)
	}
}
