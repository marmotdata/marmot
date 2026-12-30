package runs

import (
	"errors"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/runs"
)

// @Summary Remove what a run didn't find
// @Description Remove the assets a run kept because it found none of their type, as listed in its summary's missing, once a person knows that they are really gone. Only the latest run of a pipeline can be asked: when a later one has looked again, or is looking now, nothing is removed and the answer is 409. Asking again after they were removed changes nothing. An asset comes back when a run finds it again.
// @Tags runs
// @Produce json
// @Param id path string true "Run ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} runs.RemoveMissingResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postRunsIDRemoveMissing
// @Router /api/v1/runs/{id}/remove-missing [post]
func (h *Handler) removeMissing(w http.ResponseWriter, r *http.Request) {
	runID, ok := runIDFromPath(w, r)
	if !ok {
		return
	}
	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	removed, err := h.runService.RemoveMissing(r.Context(), runID, principal.DisplayName())
	if errors.Is(err, runs.ErrNotLatest) {
		common.RespondError(w, http.StatusConflict, "A later run has looked again or is looking now, so nothing was removed. See what the latest run says")
		return
	}
	if err != nil {
		respondRunError(w, r, "Failed to remove what the run didn't find", err)
		return
	}
	common.RespondJSON(w, http.StatusOK, removed)
}
