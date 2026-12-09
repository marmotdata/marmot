package users

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/rs/zerolog/log"
)

type ListUsersResponse struct {
	Users  []*user.User `json:"users"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
} // @name ListUsersResponse

type UserSearchResult struct {
	ID             string  `json:"id"`
	Username       string  `json:"username"`
	Name           string  `json:"name"`
	ProfilePicture *string `json:"profile_picture,omitempty"`
}

type SearchUsersResponse struct {
	Users []UserSearchResult `json:"users"`
}

// @Summary List users
// @Description Get a list of users with optional filtering
// @Tags users
// @Accept json
// @Produce json
// @Param limit query int false "Number of items to return" default(50)
// @Param offset query int false "Number of items to skip" default(0)
// @Param query query string false "Search query for username or email"
// @Param role_ids query []string false "Filter by role IDs"
// @Param active query bool false "Filter by active status"
// @Param status query string false "Filter by member status: active, invited or deactivated" Enums(active, invited, deactivated)
// @Param team query string false "Pass none to keep only members who belong to no team"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ListUsersResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getUsers
// @Router /api/v1/users [get]
func (h *Handler) listUsers(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	filter := user.Filter{
		Limit:  limit,
		Offset: offset,
		Query:  r.URL.Query().Get("query"),
	}

	if roleIDs := r.URL.Query()["role_ids"]; len(roleIDs) > 0 {
		filter.RoleIDs = roleIDs
	}

	if activeStr := r.URL.Query().Get("active"); activeStr != "" {
		active := activeStr == "true"
		filter.Active = &active
	}

	switch status := r.URL.Query().Get("status"); status {
	case "", user.StatusActive, user.StatusInvited, user.StatusDeactivated:
		filter.Status = status
	default:
		common.RespondError(w, http.StatusBadRequest, "status must be active, invited or deactivated")
		return
	}

	switch team := r.URL.Query().Get("team"); team {
	case "":
	case "none":
		filter.NoTeam = true
	default:
		common.RespondError(w, http.StatusBadRequest, "team only accepts none")
		return
	}

	users, total, err := h.userService.List(r.Context(), filter)
	if err != nil {
		log.Error().
			Err(err).
			Str("endpoint", r.URL.Path).
			Str("method", r.Method).
			Msg("Failed to list users")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list users")
		return
	}

	response := ListUsersResponse{
		Users:  users,
		Total:  total,
		Limit:  filter.Limit,
		Offset: filter.Offset,
	}

	common.RespondJSON(w, http.StatusOK, response)
}

// @Summary Create a new user
// @Description Create a new user in the system
// @Tags users
// @Accept json
// @Produce json
// @Param user body user.CreateUserInput true "User creation request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} user.User
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @ID postUsers
// @Router /api/v1/users [post]
func (h *Handler) createUser(w http.ResponseWriter, r *http.Request) {
	var input user.CreateUserInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	newUser, err := h.userService.Create(r.Context(), input)
	if err != nil {
		if limitErr, ok := limits.AsLimitExceeded(err); ok {
			common.RespondLimitExceeded(w, limitErr)
			return
		}
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Msg("Failed to create user")
		common.RespondError(w, http.StatusInternalServerError, "Failed to create user")
		return
	}

	common.RespondJSON(w, http.StatusOK, newUser)
}

// @Summary Get a user by ID
// @Description Get detailed information about a specific user
// @Tags users
// @Accept json
// @Produce json
// @Param id path string true "User ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} user.User
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getUsersID
// @Router /api/v1/users/{id} [get]
func (h *Handler) getUser(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/users/")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	result, err := h.userService.GetMember(r.Context(), id)
	if err != nil {
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Str("id", id).Msg("Failed to get user")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get user")
		return
	}

	common.RespondJSON(w, http.StatusOK, result)
}

// @Summary Update a user
// @Description Update user information
// @Tags users
// @Accept json
// @Produce json
// @Param id path string true "User ID"
// @Param user body user.UpdateUserInput true "User update request"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} user.User
// @Failure 400 {object} common.ValidationErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @ID putUsersID
// @Router /api/v1/users/{id} [put]
func (h *Handler) updateUser(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/users/")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	var input user.UpdateUserInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	// A password the app chose would keep working after the app is revoked
	if input.Password != nil && apiauth.IssuedToApp(r, h.authService) {
		apiauth.RespondAppCannotCreateCredentials(w)
		return
	}

	updatedUser, err := h.userService.Update(r.Context(), id, input)
	if err != nil {
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Str("id", id).Msg("Failed to update user")
		common.RespondError(w, http.StatusInternalServerError, "Failed to update user")
		return
	}

	common.RespondJSON(w, http.StatusOK, updatedUser)
}

// @Summary Delete a user
// @Description Delete a user from the system
// @Tags users
// @Accept json
// @Produce json
// @Param id path string true "User ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204 "No Content"
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteUsersID
// @Router /api/v1/users/{id} [delete]
func (h *Handler) deleteUser(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/users/")
	if id == "" {
		http.NotFound(w, r)
		return
	}

	usr, ok := common.GetAuthenticatedUser(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	err := h.userService.Delete(r.Context(), usr.ID, id)
	if err != nil {
		if respondUserError(w, err) {
			return
		}
		log.Error().Err(err).Str("id", id).Msg("Failed to delete user")
		common.RespondError(w, http.StatusInternalServerError, "Failed to delete user")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) searchUsers(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		common.RespondJSON(w, http.StatusOK, SearchUsersResponse{Users: []UserSearchResult{}})
		return
	}

	limit := 10
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := json.Number(l).Int64(); err == nil && parsed > 0 && parsed <= 20 {
			limit = int(parsed)
		}
	}

	filter := user.Filter{
		Query:  query,
		Limit:  limit,
		Offset: 0,
	}

	active := true
	filter.Active = &active

	users, _, err := h.userService.List(r.Context(), filter)
	if err != nil {
		log.Error().Err(err).Msg("Failed to search users")
		common.RespondError(w, http.StatusInternalServerError, "Failed to search users")
		return
	}

	results := make([]UserSearchResult, 0, len(users))
	for _, u := range users {
		var profilePic *string
		if u.ProfilePicture != "" {
			profilePic = &u.ProfilePicture
		}
		results = append(results, UserSearchResult{
			ID:             u.ID,
			Username:       u.Username,
			Name:           u.Name,
			ProfilePicture: profilePic,
		})
	}

	common.RespondJSON(w, http.StatusOK, SearchUsersResponse{Users: results})
}
