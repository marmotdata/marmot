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

func TestABoardOfTheMainWorkspaceIsKept(t *testing.T) {
	f := newFake(t)
	f.board("2002")["workspace_id"] = nil
	assetByMRN(t, discover(t, f, pluginsdk.RawConfig{"token": testToken}), mrnDatasets)
}
