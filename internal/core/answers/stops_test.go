package answers

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStopOf(t *testing.T) {
	for _, c := range []struct {
		relation, source, provider, target string
		want                               Stop
	}{
		{"FEEDS", "Table", "PostgreSQL", "Dashboard", StopsTarget},
		{" feeds", "Table", "PostgreSQL", "Dashboard", StopsTarget},
		{"FEEDS", "GitRepository", "Kubernetes", "Kustomization", InstallsTarget},
		{"DEPLOYS", "Kustomization", "Kubernetes", "Deployment", InstallsTarget},
		{"DEPENDS_ON", "Kustomization", "Kubernetes", "Kustomization", InstallsFirst},
		{"DEPENDS_ON", "Pipeline", "Azure Data Factory", "Table", StopsSource},
		{"EXPOSES", "Service", "Kubernetes", "Deployment", StopsSourceWithAll},
		{"CONTAINS", "Dashboard", "Grafana", "Panel", StopsPart},
		{"FOREIGN_KEY", "Table", "PostgreSQL", "Table", NoStop},
		{"SOMETHING_ELSE", "Table", "PostgreSQL", "Table", NoStop},
		{"AGENT_LOOKUP", "Table", "PostgreSQL", "Agent", OnlyLooked},
		{"DATA_QUERY", "Table", "PostgreSQL", "User", OnlyLooked},
	} {
		assert.Equal(t, c.want, StopOf(c.relation, c.source, []string{c.provider}, c.target), c.relation+" of "+c.source)
	}
	assert.True(t, ShowsParts("dashboard"))
	assert.False(t, ShowsParts("Table"))
}
