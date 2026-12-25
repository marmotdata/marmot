package trello

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyBoardsForTheWholeWorkspaceAreKept(t *testing.T) {
	for name, tc := range map[string]struct {
		prefs any
		kept  bool
	}{
		"workspace": {map[string]any{"permissionLevel": "org"}, true}, "enterprise": {map[string]any{"permissionLevel": "enterprise"}, true}, "public": {map[string]any{"permissionLevel": "public"}, true},
		"private": {map[string]any{"permissionLevel": "private"}, false}, "board": {map[string]any{"permissionLevel": "board"}, false}, "no level": {map[string]any{}, false}, "no preferences": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.boards[1]["prefs"] = tc.prefs
			raw, err := json.Marshal(discover(t, f, nil))
			require.NoError(t, err)
			assert.Equal(t, tc.kept, strings.Contains(string(raw), bData))
			assert.Contains(t, string(raw), bInc)
		})
	}
}
