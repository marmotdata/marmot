package monday

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestABoardForItsSubscribersIsLeftOut(t *testing.T) {
	for name, kind := range map[string]any{"private": "private", "shareable": "share", "not sent": nil, "not known here": "secret"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.board("2002")["board_kind"] = kind
			for _, config := range []pluginsdk.RawConfig{{"token": testToken}, {"token": testToken, "workspaces": []any{"1001"}}} {
				raw, err := json.Marshal(discover(t, f, config))
				require.NoError(t, err)
				assert.Contains(t, string(raw), "Pipeline incidents")
				assert.NotContains(t, string(raw), "2002", "nothing says which board the others link to")
				assert.NotContains(t, string(raw), "Service tier")
			}
		})
	}
}

func TestAWorkspaceThatIsNotOpenIsReadOnlyWhenNamed(t *testing.T) {
	for name, kind := range map[string]any{"closed": "closed", "not sent": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.workspaces[1]["kind"] = kind
			r := discover(t, f, pluginsdk.RawConfig{"token": testToken})
			require.Len(t, r.Assets, 3)
			for _, a := range r.Assets {
				assert.NotContains(t, []string{mrnMarketWS, mrnCalendar}, *a.MRN)
			}
			assert.Len(t, discover(t, f, pluginsdk.RawConfig{"token": testToken, "workspaces": []any{"1002"}}).Assets, 2)
		})
	}
}

// mainWorkspaces are what monday.com sends as the main workspace's ID while it doesn't list that workspace.
var mainWorkspaces = map[string]any{"no ID": nil, "-1": "-1", "an ID": "1999"}

func TestABoardOfTheMainWorkspaceIsKept(t *testing.T) {
	config := pluginsdk.RawConfig{"token": testToken}
	for name, id := range mainWorkspaces {
		t.Run(name+" alone", func(t *testing.T) {
			f := newFake(t)
			f.workspaces = nil
			for _, b := range f.boards {
				b["workspace_id"] = id
			}
			f.board("2003")["board_kind"] = "private"
			r := discover(t, f, config)
			assetByMRN(t, r, mrnIncidents)
			assetByMRN(t, r, mrnDatasets)
			for _, a := range r.Assets {
				assert.NotContains(t, a.Metadata, "workspace")
				assert.NotEqual(t, "-1", a.Metadata["workspace_id"])
				assert.False(t, *a.MRN == mrnCalendar && !a.AttachOnly, "a private board is left out all the same")
			}
		})
		t.Run(name+" beside another", func(t *testing.T) {
			f := newFake(t)
			f.board("2002")["workspace_id"] = id
			r := discover(t, f, config)
			require.Len(t, r.Assets, 5)
			assetByMRN(t, r, mrnDatasets)
			assert.Empty(t, r.NotRead)
		})
	}
}
