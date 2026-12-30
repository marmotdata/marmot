package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// replacedRoutes are for whoever may edit the table. Models take what is said here for a fact, so only a person on the page may say it.
func (h *Handler) replacedRoutes(withAuth, view, manage func(http.HandlerFunc) http.HandlerFunc) []common.Route {
	may := h.byPerson(withAuth, view, manage)
	return []common.Route{
		{Path: "/api/v1/assets/replaced-by/{id}", Method: http.MethodPut, Handler: h.sayReplaced, Middleware: may},
		{Path: "/api/v1/assets/replaced-by/{id}", Method: http.MethodDelete, Handler: h.takeBackReplaced, Middleware: may},
	}
}

// replaced is what whoever asks is told of the table that replaces one.
func (h *Handler) replaced(r *http.Request, a *asset.Asset) (*asset.Replaced, error) {
	found, err := h.measured.Replaced(r.Context(), h.sees(r), a.ID)
	is := found[a.ID]
	if err != nil || is == nil {
		return nil, err
	}
	if p, ok := common.PrincipalFromContext(r.Context()); ok && common.HasPermission(r.Context(), "assets", "manage") {
		is.CanConfirm, err = h.measured.MayConfirm(r.Context(), a.ID, p.ID(), is)
	}
	return is, err
}

// ReplacedByRequest names the table that replaces another.
type ReplacedByRequest struct {
	// AssetID is the ID or the MRN of the new table.
	AssetID string `json:"asset_id"`
} // @name ReplacedByRequest

// @Summary Say which table replaces this one
// @Description Says that another table replaces this one. People, Ask Marmot, agents and MCP clients that may view the other are told so wherever they come across this one, with who said it and when. Once an owner of this table has said it, or a second person where it has no owner, lists and searches put the other table before it. Whoever says what somebody else said already confirms it. Its owners are told when somebody else says it. Takes a person's own sign-in: no API key, app or agent may do it. Refused with 409 where people said the opposite. Returns what is told of the table now.
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "ID of the table that is replaced"
// @Param by body ReplacedByRequest true "The new table"
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putAssetsReplacedByID
// @Router /api/v1/assets/replaced-by/{id} [put]
func (h *Handler) sayReplaced(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	var in ReplacedByRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.AssetID == "" {
		common.RespondError(w, http.StatusBadRequest, "Name the table that replaces this one")
		return
	}
	by, ok := h.assetNamed(w, r, in.AssetID)
	if !ok {
		return
	}
	if by.MRN != nil {
		seen, err := h.sees(r)(r.Context(), []string{*by.MRN})
		if err != nil {
			h.changedFacts(w, r, a, err)
			return
		}
		if !seen[*by.MRN] {
			common.RespondError(w, http.StatusNotFound, "Asset not found")
			return
		}
	}
	person, _ := common.PrincipalFromContext(r.Context())
	news, err := h.measured.SayReplaced(r.Context(), a, by, person.ID(), person.DisplayName())
	switch {
	case errors.Is(err, tablefacts.ErrNotATable):
		common.RespondError(w, http.StatusBadRequest, "Only another table or view can replace a table")
		return
	case errors.Is(err, tablefacts.ErrSaidOpposite):
		common.RespondError(w, http.StatusConflict, "Somebody said the opposite, that this table replaces the other. Undo that on the other table's page first.")
		return
	case errors.Is(err, asset.ErrAssetNotFound):
		common.RespondError(w, http.StatusNotFound, "Asset not found")
		return
	case err == nil:
		log.Info().Str("asset_id", a.ID).Str("by", person.DisplayName()).Str("replaced_by", by.ID).Msg("Somebody said that a table is replaced")
		if news {
			h.tellOwnersReplaced(r.Context(), a, person.ID(), person.DisplayName())
		}
	}
	h.changedFacts(w, r, a, err)
}

// tellOwnersReplaced asks a table's owners to look at what somebody else said of it. It doesn't name the new table, which not all of them may view.
func (h *Handler) tellOwnersReplaced(ctx context.Context, a *asset.Asset, personID, person string) {
	if h.notices == nil || h.teamService == nil {
		return
	}
	owners, err := h.teamService.ListAssetOwners(ctx, a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Could not read whom to tell that a table is said to be replaced")
		return
	}
	var to []notification.Recipient
	for _, o := range owners {
		if o.ID != personID {
			to = append(to, notification.Recipient{Type: o.Type, ID: o.ID})
		}
	}
	if len(to) == 0 {
		return
	}
	name := "A table you own"
	if a.Name != nil && len(*a.Name) < 200 {
		name = *a.Name
	}
	if err := h.notices.Create(ctx, notification.CreateNotificationInput{
		Recipients: to, Type: notification.TypeSystem, Title: name + " is said to be replaced", Message: person + " said that another table replaces it. Open it to confirm that or undo it.",
		Data: map[string]any{"asset_id": a.ID, "asset_mrn": *a.MRN},
	}); err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Telling the owners that a table is said to be replaced failed")
	}
}

// @Summary Take back that a table is replaced
// @Description Forgets which table replaces this one, at once and wherever it was told. Takes the same rights as saying it. Returns what is told of the table now.
// @Tags assets
// @Produce json
// @Param id path string true "ID of the table that is replaced"
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteAssetsReplacedByID
// @Router /api/v1/assets/replaced-by/{id} [delete]
func (h *Handler) takeBackReplaced(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	// One that leads to a table this person may not view is not theirs to know of
	is, err := h.replaced(r, a)
	if err == nil && is != nil {
		if err = h.measured.TakeBackReplaced(r.Context(), a.ID); err == nil {
			person, _ := common.PrincipalFromContext(r.Context())
			log.Info().Str("asset_id", a.ID).Str("by", person.DisplayName()).Msg("Somebody took back that a table is replaced")
		}
	}
	h.changedFacts(w, r, a, err)
}
