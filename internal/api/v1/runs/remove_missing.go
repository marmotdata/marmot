package runs

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/rs/zerolog/log"
)

// answerRemovalAfter keeps the answer within the time clients wait for one.
var answerRemovalAfter = 15 * time.Second

// @Summary Remove what a run didn't find
// @Description Remove what a run kept because it found nothing where there was something, as listed in its summary's missing, once a person knows that it is gone. Only the latest run of a pipeline can be asked: when a later one has looked again, or is looking now, nothing is removed and the answer is 409. Later runs of the pipeline wait until it is done. The answer is 202 when it takes longer than some seconds: read the run until missing no longer says removing. It has removed_at once all is done, and otherwise asking again goes on with the rest. Asking again after that changes nothing. An asset comes back when a run finds it again.
// @Tags runs
// @Produce json
// @Param id path string true "Run ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} runs.RemoveMissingResponse
// @Success 202 {object} runs.RemoveMissingResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.CodedError "The code is later_run: a later run has looked again or is looking now"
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
	type outcome struct {
		removed *runs.RemoveMissingResponse
		err     error
	}
	ended := make(chan outcome, 1)
	// It goes on when the caller has left, as half a removal helps nobody.
	ctx := context.WithoutCancel(r.Context())
	go func() {
		var removed *runs.RemoveMissingResponse
		err := fault.Try(fault.About{"run_id": runID}, "Removing what a run didn't find failed", func() (err error) {
			removed, err = h.runService.RemoveMissing(ctx, runID, principal.DisplayName())
			return err
		})
		if err != nil && !errors.Is(err, runs.ErrNotLatest) && !errors.Is(err, runs.ErrInvalidInput) && !errors.Is(err, runs.ErrNotFound) {
			log.Error().Err(err).Str("run_id", runID).Msg("Failed to remove what a run didn't find")
		}
		ended <- outcome{removed, err}
	}()
	var end outcome
	select {
	case end = <-ended:
	case <-time.After(answerRemovalAfter):
		run, err := h.runService.GetRun(ctx, runID)
		if err == nil && run.Summary != nil && run.Summary.Missing != nil && run.Summary.Missing.Removing {
			common.RespondJSON(w, http.StatusAccepted, runs.RemoveMissingResponse{AssetsDeleted: run.Summary.Missing.Removed, Missing: run.Summary.Missing})
			return
		}
		end = <-ended
	}
	if errors.Is(end.err, runs.ErrNotLatest) {
		common.RespondCoded(w, http.StatusConflict, "later_run", "A later run has looked again or is looking now, so nothing was removed. See what the latest run says")
		return
	}
	if end.err != nil {
		respondRunError(w, r, "Failed to remove what the run didn't find", end.err)
		return
	}
	code := http.StatusOK
	if end.removed.Missing != nil && end.removed.Missing.Removing {
		code = http.StatusAccepted
	}
	common.RespondJSON(w, code, end.removed)
}
