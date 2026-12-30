// Package answers serves what Marmot counts across the catalog about one asset.
package answers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	answers     *answers.Service
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(answers *answers.Service, userService user.Service, authService auth.Service, config *config.Config) *Handler {
	return &Handler{answers: answers, userService: userService, authService: authService, config: config}
}

func (h *Handler) Routes() []common.Route {
	return []common.Route{
		{
			Path:    "/api/v1/answers",
			Method:  http.MethodGet,
			Handler: h.getAnswer,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "assets", "view"),
			},
		},
	}
}

// NotFoundResponse is returned for an asset that isn't there and for one the caller may not view alike.
type NotFoundResponse struct {
	common.ErrorResponse
	// Near are assets with a name close to the one asked for. None of them is what was asked about.
	Near []answers.Thing `json:"near"`
} // @name AnswerNotFound

// @Summary Answer a question about an asset
// @Description Ask what stops working when an asset stops (stops), what it is and hangs together with (what), where it is changed, such as the release or repository it is installed from, and not what changed lately (where_changed), what is installed after it (waits) or what failed or stopped on the way to it (why). The answer is data: codes, counts and lists of assets, with where it comes from and what wasn't looked at. A name matches as a whole or by its last part, whatever its case. When unrelated assets have the same name the answer has no about and lists them, so that you can ask again with the id of one. Every answer counts only what you may view.
// @Tags answers
// @Produce json
// @Param question query string true "What to ask" Enums(stops, what, where_changed, waits, why)
// @Param about query string true "ID, MRN or name of an asset"
// @Param shown query int false "How many assets each list names; its total counts all" default(20) minimum(1) maximum(500)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} answers.Answer
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} NotFoundResponse
// @Failure 429 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAnswers
// @Router /api/v1/answers [get]
func (h *Handler) getAnswer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	shown := answers.DefaultShown
	if s := q.Get("shown"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > answers.MaxShown {
			common.RespondError(w, http.StatusBadRequest, "shown must be a number from 1 to "+strconv.Itoa(answers.MaxShown))
			return
		}
		shown = n
	}
	if q.Get("about") == "" {
		common.RespondError(w, http.StatusBadRequest, "about is required: the ID, MRN or name of an asset")
		return
	}
	viewer, _ := common.PrincipalFromContext(r.Context())
	answer, err := h.answers.Ask(answers.From(r.Context(), common.ClientAddress(r)), viewer, answers.Question(q.Get("question")), q.Get("about"), shown)
	var missing *answers.NotFound
	switch {
	case errors.Is(err, answers.ErrQuestion):
		common.RespondError(w, http.StatusBadRequest, "question must be stops, what, where_changed, waits or why")
	case errors.As(err, &missing):
		near := missing.Near
		if near == nil {
			near = []answers.Thing{}
		}
		common.RespondJSON(w, http.StatusNotFound, NotFoundResponse{ErrorResponse: common.ErrorResponse{Error: "Nothing here is called that", RequestID: w.Header().Get(common.RequestIDHeader)}, Near: near})
	case errors.Is(err, answers.ErrBusy):
		w.Header().Set("Retry-After", "2")
		common.RespondError(w, http.StatusTooManyRequests, "Too many questions at once. Try again in a moment.")
	case err != nil:
		if r.Context().Err() == nil {
			log.Error().Err(err).Msg("Failed to answer a question")
		}
		common.RespondError(w, http.StatusInternalServerError, "Failed to answer")
	default:
		common.RespondJSON(w, http.StatusOK, answer)
	}
}
