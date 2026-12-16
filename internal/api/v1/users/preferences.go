package users

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/rs/zerolog/log"
)

// languagePattern accepts BCP 47 style tags such as en, es or pt-BR without coupling the backend to the list of locales built into the frontend
var languagePattern = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})*$`)

// swagger type alias
var _ = user.User{}

// @Summary Get current user profile
// @Description Get detailed information about the currently authenticated user
// @Tags users
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} CurrentUserResponse
// @Failure 401 {object} common.ErrorResponse
// @ID getUsersMe
// @Router /api/v1/users/me [get]
func (h *Handler) getCurrentUser(w http.ResponseWriter, r *http.Request) {
	usr, ok := common.GetAuthenticatedUser(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	fullUser, err := h.userService.Get(r.Context(), usr.ID)
	if err != nil {
		log.Error().Err(err).Str("user_id", usr.ID).Msg("Failed to get user details")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get user details")
		return
	}

	common.RespondJSON(w, http.StatusOK, h.withProfile(r, fullUser))
}

// UpdatePreferencesRequest is the body of a preferences update. Only the settings named change; the rest stay as they are.
type UpdatePreferencesRequest struct {
	Preferences PreferencesUpdate `json:"preferences" validate:"required"`
}

// PreferencesUpdate is the settings a preferences update can name. Other keys the web app keeps for itself, such as the tour's progress, are stored as sent.
type PreferencesUpdate struct {
	// Theme is the colour theme: light or dark, or auto to follow the device
	Theme string `json:"theme,omitempty" enums:"light,dark,auto" example:"dark"`
	// Language is a BCP 47 language tag such as en or pt-BR
	Language string `json:"language,omitempty" example:"en"`
	// Notifications turns each kind of notification on or off; kinds left out keep their setting
	Notifications map[string]bool `json:"notifications,omitempty"`
}

// preferencesShape is the body the handler takes, written out for people and agents who sent another one.
const preferencesShape = `the body must be {"preferences": {...}} with the settings to change, such as {"preferences": {"theme": "dark"}}`

// @Summary Update user preferences
// @Description Update preferences for the current user. Only the settings named change. theme is light, dark or auto; language is a tag such as en; notifications maps each kind to true or false.
// @Tags users
// @Accept json
// @Produce json
// @Param preferences body UpdatePreferencesRequest true "The settings to change"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 "OK"
// @Failure 400 {object} common.ErrorResponse
// @ID putUsersPreferences
// @Router /api/v1/users/preferences [put]
func (h *Handler) updatePreferences(w http.ResponseWriter, r *http.Request) {
	usr, ok := common.GetAuthenticatedUser(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	// A body in another shape, such as {"theme": "dark"}, used to decode to no preferences at all and answer 200 having changed nothing
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body: "+preferencesShape)
		return
	}
	for name := range fields {
		if name != "preferences" {
			common.RespondError(w, http.StatusBadRequest, fmt.Sprintf("Unknown field %q: %s", name, preferencesShape))
			return
		}
	}
	raw, ok := fields["preferences"]
	if !ok || string(raw) == "null" {
		common.RespondError(w, http.StatusBadRequest, "Missing preferences: "+preferencesShape)
		return
	}
	var preferences map[string]interface{}
	if err := json.Unmarshal(raw, &preferences); err != nil {
		common.RespondError(w, http.StatusBadRequest, "preferences must be an object: "+preferencesShape)
		return
	}
	if len(preferences) == 0 {
		common.RespondError(w, http.StatusBadRequest, "preferences is empty: "+preferencesShape)
		return
	}

	if theme, ok := preferences["theme"]; ok {
		if value, isString := theme.(string); !isString || (value != "light" && value != "dark" && value != "auto") {
			common.RespondError(w, http.StatusBadRequest, "Invalid theme value: theme is light, dark or auto")
			return
		}
	}

	if language, ok := preferences["language"]; ok {
		tag, isString := language.(string)
		if !isString || !languagePattern.MatchString(tag) {
			common.RespondError(w, http.StatusBadRequest, "Invalid language value")
			return
		}
	}

	if notifications, ok := preferences["notifications"]; ok {
		notifPrefs, isObject := notifications.(map[string]interface{})
		if !isObject {
			common.RespondError(w, http.StatusBadRequest, "notifications must be an object of notification types to true or false")
			return
		}
		validTypes := map[string]bool{
			notification.TypeSystem:                 true,
			notification.TypeSchemaChange:           true,
			notification.TypeAssetChange:            true,
			notification.TypeTeamInvite:             true,
			notification.TypeMention:                true,
			notification.TypeJobComplete:            true,
			notification.TypeUpstreamSchemaChange:   true,
			notification.TypeDownstreamSchemaChange: true,
			notification.TypeLineageChange:          true,
			notification.TypeAssetDeleted:           true,
			notification.TypeAccessExpiry:           true,
			notification.TypeAccessRequest:          true,
		}
		for key, val := range notifPrefs {
			if !validTypes[key] {
				common.RespondError(w, http.StatusBadRequest, fmt.Sprintf("Invalid notification type: %s", key))
				return
			}
			if _, ok := val.(bool); !ok {
				common.RespondError(w, http.StatusBadRequest, fmt.Sprintf("Notification preference '%s' must be a boolean", key))
				return
			}
		}

		// Saved preferences merge one level deep, so turning one kind off would otherwise drop every other kind's setting
		current, err := h.userService.Get(r.Context(), usr.ID)
		if err != nil {
			log.Error().Err(err).Str("user_id", usr.ID).Msg("Failed to get user preferences")
			common.RespondError(w, http.StatusInternalServerError, "Failed to update preferences")
			return
		}
		if saved, ok := current.Preferences["notifications"].(map[string]interface{}); ok {
			merged := make(map[string]interface{}, len(saved)+len(notifPrefs))
			for key, val := range saved {
				merged[key] = val
			}
			for key, val := range notifPrefs {
				merged[key] = val
			}
			preferences["notifications"] = merged
		}
	}

	if err := h.userService.UpdatePreferences(r.Context(), usr.ID, preferences); err != nil {
		log.Error().Err(err).Str("user_id", usr.ID).Msg("Failed to update preferences")
		common.RespondError(w, http.StatusInternalServerError, "Failed to update preferences")
		return
	}

	w.WriteHeader(http.StatusOK)
}
