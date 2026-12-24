package dagster

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestARefusedKindIsNamedAsUnread(t *testing.T) {
	assert.Empty(t, discover(t, newFakeDagster(), nil).NotRead)

	fake := newFakeDagster()
	fake.assetNodes = nil
	result := discover(t, fake, nil)
	assert.Contains(t, result.NotRead, pluginsdk.NotRead{Type: "Dataset", Reason: "The assets of some code locations could not be listed. The login may lack the right to list them."})
}

func TestACodeLocationDagsterCouldNotLoadIsNamed(t *testing.T) {
	fake := newFakeDagster()
	fake.locations = `{"data": {"workspaceOrError": {"__typename": "Workspace", "locationEntries": [
		{"name": "defs.py", "locationOrLoadError": {"__typename": "RepositoryLocation"}},
		{"name": "ml", "locationOrLoadError": {"__typename": "PythonError", "message": "No module named 'torch'"}},
		{"name": "crm", "locationOrLoadError": null}]}}}`
	var want []pluginsdk.NotRead
	for _, name := range []string{"ml", "crm"} {
		for _, kind := range []string{"Pipeline", "Task", "Dataset"} {
			want = append(want, pluginsdk.NotRead{Type: kind, Reason: "Dagster could not load the code location " + name + "."})
		}
	}
	result := discover(t, fake, nil)
	assert.Equal(t, want, result.NotRead)
	assert.NotEmpty(t, result.Assets, "the ones it loaded are still sent")
	assert.Empty(t, discover(t, fake, map[string]any{"code_locations": []any{"defs.py"}}).NotRead, "only the chosen ones count")

	fake.locations = `{"errors": [{"message": "refused"}]}`
	assert.Len(t, discover(t, fake, nil).NotRead, 3)
}
