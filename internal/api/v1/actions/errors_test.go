package actions

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	core "github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
)

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
		shown  string
	}{
		{core.ErrNotFound, http.StatusNotFound, "not_found", ""},
		// It wraps ErrPlanAgain, which asks for something else.
		{core.ErrPlanChanged, http.StatusConflict, "plan_changed", ""},
		{fmt.Errorf("%w: its settings changed", core.ErrPlanAgain), http.StatusConflict, "plan_again", ""},
		{fmt.Errorf("%w: %w", core.ErrNotUndoable, core.ErrPipelineDeleted), http.StatusConflict, "not_undoable", ""},
		{core.ErrReauthRequired, http.StatusForbidden, "reauth_required", ""},
		{core.ErrBusy, http.StatusServiceUnavailable, "busy", ""},
		{pipelinetools.ErrNotEligible, http.StatusConflict, "not_eligible", ""},
		{&core.Refusal{Message: "The plugin said no"}, http.StatusConflict, "refused", "The plugin said no"},
		{&core.Refusal{Message: "You may not", Denied: true}, http.StatusForbidden, "denied", "You may not"},
		{errors.Join(core.ErrPaused, errors.New("dial tcp 10.0.0.1:5432: refused")), http.StatusConflict, "paused", core.ErrPaused.Error()},
		{errors.New("dial tcp 10.0.0.1:5432: refused"), http.StatusInternalServerError, "failed", "Marmot could not do this. Its log says why"},
	} {
		status, code, message, _ := classify(tc.err)
		assert.Equal(t, tc.status, status, "%v", tc.err)
		assert.Equal(t, tc.code, code, "%v", tc.err)
		if tc.shown != "" {
			assert.Equal(t, tc.shown, message)
		}
	}
}
