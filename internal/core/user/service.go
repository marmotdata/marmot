package user

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/marmotdata/plugin-sdk/mrn"
	"slices"
	"time"

	validator "github.com/go-playground/validator/v10"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrUserNotFound      = errors.New("user not found")
	ErrRoleNotFound      = errors.New("role not found")
	ErrInvalidInput      = errors.New("invalid input")
	ErrAlreadyExists     = errors.New("user already exists")
	ErrReservedUsername  = errors.New("reserved username")
	ErrInvalidPassword   = errors.New("invalid password")
	ErrUnauthorized      = errors.New("unauthorized")
	ErrInvalidAPIKey     = errors.New("invalid API key")
	ErrUserInactive      = errors.New("user account is inactive")
	ErrPasswordRequired  = errors.New("password is required for non-OAuth users")
	ErrCannotDeleteSelf  = errors.New("user can't delete self")
	ErrCannotDeleteAdmin = errors.New("can't delete admin user")
)

type User struct {
	// MRN is mrn://user/<username>, derived from the name.
	MRN                string `json:"mrn,omitempty"`
	ID                 string `json:"id"`
	Username           string `json:"username"`
	Name               string `json:"name"`
	ProfilePicture     string `json:"profile_picture,omitempty"`
	Active             bool   `json:"active"`
	MustChangePassword bool   `json:"must_change_password"`
	// Tokens issued before this moment are rejected at validation, so setting it to now signs the user out of every session at once.
	SessionsInvalidatedAt *time.Time             `json:"sessions_invalidated_at,omitempty"`
	Preferences           map[string]interface{} `json:"preferences"`
	Roles                 []Role                 `json:"roles"`
	Identities            []UserIdentity         `json:"identities,omitempty"`
	CreatedAt             time.Time              `json:"created_at"`
	UpdatedAt             time.Time              `json:"updated_at"`
	// Status is active, invited or deactivated. An invited member has an account waiting for them but has not used their link yet.
	Status string `json:"status,omitempty"`
	// LastSeenAt is refreshed at most every LastSeenInterval, so it is accurate to a few minutes.
	LastSeenAt      *time.Time `json:"last_seen_at,omitempty"`
	InviteExpiresAt *time.Time `json:"invite_expires_at,omitempty"`
} // @name User

type Role struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Permissions []Permission `json:"permissions,omitempty"`
	// Named UserRole in the API docs, not Role: core/role.Role also declared
	// "@name Role", so swag emitted whichever it saw first and documented the
	// /roles endpoints with this summary shape instead of the fuller model they
	// actually return.
} // @name UserRole

type Permission struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	ResourceType string `json:"resource_type"`
	Action       string `json:"action"`
} // @name Permission

type CreateUserInput struct {
	Username       string   `json:"username" validate:"required,min=3,max=255"`
	Name           string   `json:"name" validate:"required"`
	Password       string   `json:"password" validate:"required_without=OAuthProvider,min=8"`
	ProfilePicture string   `json:"profile_picture,omitempty"`
	RoleNames      []string `json:"role_names" validate:"required,min=1"`

	OAuthProvider     string                 `json:"oauth_provider,omitempty"`
	OAuthProviderID   string                 `json:"oauth_provider_id,omitempty"`
	OAuthProviderData map[string]interface{} `json:"oauth_provider_data,omitempty"`
} // @name CreateUserInput

type UpdateUserInput struct {
	Name           *string                `json:"name,omitempty" extensions:"x-isnullable"`
	ProfilePicture *string                `json:"profile_picture,omitempty" extensions:"x-isnullable"`
	Password       *string                `json:"password,omitempty" validate:"omitempty,min=8" extensions:"x-isnullable"`
	Active         *bool                  `json:"active,omitempty" extensions:"x-isnullable"`
	Preferences    map[string]interface{} `json:"preferences,omitempty"`
	RoleNames      []string               `json:"role_names,omitempty" validate:"omitempty,min=1"`
} // @name UpdateUserInput

type Filter struct {
	Query   string
	RoleIDs []string
	Active  *bool
	// Status is active, invited or deactivated, and supersedes Active when set.
	Status string
	// NoTeam keeps only members who belong to no team.
	NoTeam bool
	Limit  int
	Offset int
}

type Service interface {
	Create(ctx context.Context, input CreateUserInput) (*User, error)
	Update(ctx context.Context, id string, input UpdateUserInput) (*User, error)
	Delete(ctx context.Context, currentUserId string, id string) error
	Get(ctx context.Context, id string) (*User, error)
	GetUserByUsername(ctx context.Context, username string) (*User, error)
	FindSimilarUsernames(ctx context.Context, searchTerm string, limit int) ([]string, error)
	List(ctx context.Context, filter Filter) ([]*User, int, error)

	// Authentication
	Authenticate(ctx context.Context, username, password string) (*User, error)
	ValidateAPIKey(ctx context.Context, apiKey string) (*User, error)
	HasPermission(ctx context.Context, userID string, resourceType string, action string) (bool, error)
	GetPermissionsByRoleName(ctx context.Context, roleName string) ([]Permission, error)

	// OAuth
	GetUserByProviderID(ctx context.Context, provider string, providerUserID string) (*User, error)
	AuthenticateOAuth(ctx context.Context, provider string, providerUserID string, userInfo map[string]interface{}) (*User, error)
	RefreshSSOProfile(ctx context.Context, u *User, provider string, providerUserID string, claims map[string]interface{}) (*User, error)
	LinkOAuthAccount(ctx context.Context, userID string, provider string, providerUserID string, userInfo map[string]interface{}) error
	UnlinkOAuthAccount(ctx context.Context, userID string, provider string) error

	// API Keys
	CreateAPIKey(ctx context.Context, userID string, name string, expiresIn *time.Duration) (*APIKey, error)
	DeleteAPIKey(ctx context.Context, userID string, keyID string) error
	ListAPIKeys(ctx context.Context, userID string) ([]*APIKey, error)
	RotateAPIKey(ctx context.Context, userID string, keyID string) (*APIKey, error)

	// Account profile
	GetProfile(ctx context.Context, userID string) (*Profile, error)
	UpdateJobTitle(ctx context.Context, userID string, jobTitle string) error

	UpdatePreferences(ctx context.Context, userID string, preferences map[string]interface{}) error
	UpdatePassword(ctx context.Context, userID string, currentPassword string, newPassword string, opts PasswordChangeOptions) (*User, error)
	RequirePasswordChange(ctx context.Context, userID string) error
	InvalidateSessions(ctx context.Context, userID string) error

	// Invitations
	GetMember(ctx context.Context, id string) (*User, error)
	Invite(ctx context.Context, input InviteInput, invitedBy string) (*Invitation, error)
	RenewInvite(ctx context.Context, userID, invitedBy string) (*Invitation, error)
	RevokeInvite(ctx context.Context, userID string) error
	GetInvite(ctx context.Context, token string) (*InviteInfo, error)
	AcceptInvite(ctx context.Context, token, password, name string) (*User, error)

	// Single sign-on provisioning
	SignInSettings(ctx context.Context) settings.SignIn
	ProvisionSSO(ctx context.Context, input CreateUserInput) (*User, bool, error)
	SetRolesFromSSO(ctx context.Context, userID string, roleNames []string) error
	CountIdentitiesByProvider(ctx context.Context) (map[string]int, error)
	// PasswordSignInAvailable reports whether the person can sign in with a password, under the same rules as Authenticate.
	PasswordSignInAvailable(ctx context.Context, userID string) (bool, error)
}

type service struct {
	repo      Repository
	validator *validator.Validate
	guard     limits.Guard
	settings  settings.Store
}

type ServiceOption func(*service)

func NewService(repo Repository, opts ...ServiceOption) Service {
	s := &service{
		repo:      repo,
		validator: newValidator(),
		guard:     limits.NoopGuard{},
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

// WithGuard installs a resource-count Guard consulted before each Create.
// Passing NoopGuard (the default) disables enforcement.
func WithGuard(g limits.Guard) ServiceOption {
	return func(s *service) {
		if g != nil {
			s.guard = g
		}
	}
}

func (s *service) GetPermissionsByRoleName(ctx context.Context, roleName string) ([]Permission, error) {
	return s.repo.GetPermissionsByRoleName(ctx, roleName)
}

func (s *service) UpdatePreferences(ctx context.Context, userID string, preferences map[string]interface{}) error {
	if err := s.repo.UpdatePreferences(ctx, userID, preferences); err != nil {
		return fmt.Errorf("updating user preferences: %w", err)
	}

	return nil
}

// checkRoles refuses role names that no role has, before anything is written, since assigning them would leave the person with no role.
func (s *service) checkRoles(ctx context.Context, roleNames []string) error {
	if len(roleNames) == 0 {
		return nil
	}
	unknown, err := s.repo.UnknownRoles(ctx, roleNames)
	if err != nil {
		return err
	}
	if len(unknown) > 0 {
		return &InvalidInputError{Fields: []FieldError{{Field: "role_names", Message: "names a role that does not exist"}}}
	}
	return nil
}

// Create adds a user with the roles named, all of which must exist.
func (s *service) Create(ctx context.Context, input CreateUserInput) (*User, error) {
	return s.create(ctx, input, true)
}

// createFromSSO adds a user who signed in with single sign-on. A role deleted since it was chosen is left out rather than refused, so new people can still sign in, with no role when none is left: another role would give them access nobody chose.
func (s *service) createFromSSO(ctx context.Context, input CreateUserInput) (*User, error) {
	wanted := input.RoleNames
	known, missing, err := s.existingRoles(ctx, wanted)
	if err != nil {
		return nil, err
	}
	input.RoleNames = known
	u, err := s.create(ctx, input, false)
	if err != nil {
		return nil, err
	}
	switch {
	case len(wanted) == 0:
		log.Warn().Str("user_id", u.ID).Msg("A new member signed in with no role, because no default role is set. Set one under Settings, Authentication, and give this member a role under Settings, Members")
	case len(missing) > 0:
		log.Warn().Str("user_id", u.ID).Strs("missing_roles", missing).Strs("roles", known).Msg("A new member signed in without the default role, because it no longer exists. Choose another under Settings, Authentication, and give this member a role under Settings, Members")
	}
	return u, nil
}

// existingRoles splits role names into those a role has and those none has, because it was deleted or never existed.
func (s *service) existingRoles(ctx context.Context, roleNames []string) (known, missing []string, err error) {
	known = []string{}
	if len(roleNames) == 0 {
		return known, nil, nil
	}
	missing, err = s.repo.UnknownRoles(ctx, roleNames)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range roleNames {
		if !slices.Contains(missing, n) {
			known = append(known, n)
		}
	}
	return known, missing, nil
}

func (s *service) create(ctx context.Context, input CreateUserInput, knownRoles bool) (*User, error) {
	if input.OAuthProvider == "" {
		if err := s.validator.Struct(input); err != nil {
			return nil, invalidInput(err)
		}
	} else {
		// s.validator, not a fresh one, so the json field names survive here. Someone signing in may have no role, see createFromSSO.
		except := []string{"Password"}
		if !knownRoles {
			except = append(except, "RoleNames")
		}
		if err := s.validator.StructExcept(input, except...); err != nil {
			return nil, invalidInput(err)
		}
	}

	if knownRoles {
		if err := s.checkRoles(ctx, input.RoleNames); err != nil {
			return nil, err
		}
	}

	if err := s.guard.CheckCreate(ctx, limits.ResourceUsers); err != nil {
		return nil, err
	}

	exists, err := s.repo.UsernameExists(ctx, input.Username)
	if err != nil {
		return nil, fmt.Errorf("checking username existence: %w", err)
	}
	if exists {
		return nil, fmt.Errorf("%w: username already taken", ErrAlreadyExists)
	}

	switch input.Username {
	case "anonymous", "operator", "scheduler", "system":
		return nil, fmt.Errorf("%w: cannot create user with reserved username", ErrReservedUsername)
	}

	var passwordHash string
	if input.OAuthProvider == "" {
		if input.Password == "" {
			return nil, ErrPasswordRequired
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
		if err != nil {
			return nil, fmt.Errorf("hashing password: %w", err)
		}
		passwordHash = string(hash)
	}

	user := &User{
		Username: input.Username,
		Name:     input.Name,
		Active:   true,
		// A password chosen by whoever created the account is only a way in, as it is after a reset, so the member picks their own at the first sign-in.
		MustChangePassword: passwordHash != "",
		CreatedAt:          time.Now(),
		UpdatedAt:          time.Now(),
		Preferences:        make(map[string]interface{}),
	}

	if err := s.repo.CreateUser(ctx, user, passwordHash); err != nil {
		return nil, fmt.Errorf("creating user: %w", err)
	}

	if err := s.repo.AssignRoles(ctx, user.ID, input.RoleNames); err != nil {
		_ = s.repo.DeleteUser(ctx, user.ID)
		return nil, fmt.Errorf("assigning roles: %w", err)
	}

	if input.OAuthProvider != "" {
		identity := &UserIdentity{
			UserID:         user.ID,
			Provider:       input.OAuthProvider,
			ProviderUserID: input.OAuthProviderID,
			ProviderEmail:  input.Username,
			ProviderData:   input.OAuthProviderData,
			CreatedAt:      time.Now(),
			UpdatedAt:      time.Now(),
		}

		if err := s.repo.CreateUserIdentity(ctx, identity); err != nil {
			_ = s.repo.DeleteUser(ctx, user.ID)
			return nil, fmt.Errorf("creating user identity: %w", err)
		}
	}

	return s.Get(ctx, user.ID)
}

func (s *service) Update(ctx context.Context, id string, input UpdateUserInput) (*User, error) {
	if err := s.validator.Struct(input); err != nil {
		return nil, invalidInput(err)
	}
	if err := s.checkRoles(ctx, input.RoleNames); err != nil {
		return nil, err
	}

	updates := make(map[string]interface{})

	if input.Name != nil {
		updates["name"] = *input.Name
	}

	if input.ProfilePicture != nil {
		updates["profile_picture"] = *input.ProfilePicture
	}

	if input.Password != nil {
		hash, err := bcrypt.GenerateFromPassword([]byte(*input.Password), bcrypt.DefaultCost)
		if err != nil {
			return nil, fmt.Errorf("hashing password: %w", err)
		}
		updates["password_hash"] = string(hash)
		// A password someone else has set is only a way back in, so the member picks their own at the next sign-in and any session started with the old password ends.
		updates["must_change_password"] = true
		updates["sessions_invalidated_at"] = time.Now()
	}

	if input.Active != nil {
		updates["active"] = *input.Active
	}

	updates["updated_at"] = time.Now()

	if err := s.repo.UpdateUser(ctx, id, updates); err != nil {
		return nil, fmt.Errorf("updating user: %w", err)
	}

	if len(input.RoleNames) > 0 {
		if err := s.repo.UpdateRoles(ctx, id, input.RoleNames); err != nil {
			return nil, fmt.Errorf("updating roles: %w", err)
		}
	}

	return s.Get(ctx, id)
}

func (s *service) Delete(ctx context.Context, currentUserId string, id string) error {
	if currentUserId == id {
		return ErrCannotDeleteSelf
	}

	user, err := s.repo.GetUser(ctx, id)
	if err != nil {
		return fmt.Errorf("getting user for deletion: %w", err)
	}

	if user.Username == "admin" {
		return ErrCannotDeleteAdmin
	}

	if err := s.repo.DeleteUser(ctx, id); err != nil {
		return fmt.Errorf("deleting user: %w", err)
	}
	return nil
}

func (s *service) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	user, err := s.repo.GetUserByUsername(ctx, username)
	if err != nil {
		return nil, err
	}
	return user, nil
}

func (s *service) GetUserByProviderID(ctx context.Context, provider string, providerUserID string) (*User, error) {
	user, err := s.repo.GetUserByProviderID(ctx, provider, providerUserID)
	if err != nil {
		return nil, err
	}
	return user, nil
}

func (s *service) FindSimilarUsernames(ctx context.Context, searchTerm string, limit int) ([]string, error) {
	return s.repo.FindSimilarUsernames(ctx, searchTerm, limit)
}

func (s *service) Get(ctx context.Context, id string) (*User, error) {
	user, err := s.repo.GetUser(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("getting user: %w", err)
	}

	identities, err := s.repo.GetUserIdentities(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("getting user identities: %w", err)
	}

	for _, identity := range identities {
		user.Identities = append(user.Identities, *identity)
	}

	return user, nil
}

func (s *service) List(ctx context.Context, filter Filter) ([]*User, int, error) {
	if filter.Limit == 0 {
		filter.Limit = 50 // Default limit
	}

	users, total, err := s.repo.ListUsers(ctx, filter)
	if err != nil {
		return nil, 0, fmt.Errorf("listing users: %w", err)
	}

	for _, user := range users {
		identities, err := s.repo.GetUserIdentities(ctx, user.ID)
		if err != nil {
			return nil, 0, fmt.Errorf("getting user identities: %w", err)
		}
		for _, identity := range identities {
			user.Identities = append(user.Identities, *identity)
		}
	}

	if err := s.attachMemberStates(ctx, users...); err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

func (s *service) Authenticate(ctx context.Context, username, password string) (*User, error) {
	user, err := s.repo.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			comparePlaceholder(password)
			return nil, ErrInvalidPassword
		}
		return nil, fmt.Errorf("getting user: %w", err)
	}

	if !user.Active {
		comparePlaceholder(password)
		return nil, ErrUnauthorized
	}

	if err := s.repo.ValidatePassword(ctx, user.ID, password); err != nil {
		return nil, ErrInvalidPassword
	}

	// Checked only after the password, so the refusal reveals nothing to someone guessing. Administrators keep password sign-in so an outage at the identity provider cannot lock everyone out.
	if !s.SignInSettings(ctx).AllowPasswordSignIn && !isAdmin(user) {
		return nil, ErrPasswordSignInDisabled
	}

	return user, nil
}

func (s *service) HasPermission(ctx context.Context, userID string, resourceType string, action string) (bool, error) {
	hasPermission, err := s.repo.HasPermission(ctx, userID, resourceType, action)
	if err != nil {
		return false, fmt.Errorf("checking permission: %w", err)
	}

	return hasPermission, nil
}

// PasswordChangeOptions describes how a voluntary password change was authorised other than by the current password.
type PasswordChangeOptions struct {
	// RecentSignIn is set by a caller that has checked the session was signed in recently. It stands in for the current password on an account that has one, because the sign-in has just proved who the person is.
	RecentSignIn bool
}

func (s *service) UpdatePassword(ctx context.Context, userID string, currentPassword string, newPassword string, opts PasswordChangeOptions) (*User, error) {
	// Var validation has no struct field, so the name comes from the request
	// body rather than being left blank.
	if err := s.validator.Var(newPassword, "required,min=8"); err != nil {
		return nil, &InvalidInputError{Fields: []FieldError{{
			Field:   "new_password",
			Message: "is required and must be at least 8 characters",
		}}}
	}

	existing, err := s.repo.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	// A forced change follows a sign-in that has just proved the password. A voluntary one needs the current password or a recent sign-in, which stops a stolen old session token from being turned into a permanent account takeover. A recent sign-in only counts for an account that already has a password, so it cannot add one to an account that signs in through single sign-on.
	if !existing.MustChangePassword {
		recent := false
		if opts.RecentSignIn && currentPassword == "" {
			has, err := s.repo.HasPassword(ctx, userID)
			if err != nil {
				return nil, fmt.Errorf("checking password: %w", err)
			}
			recent = has
		}
		if !recent {
			if currentPassword == "" {
				return nil, &InvalidInputError{Fields: []FieldError{{
					Field:   "current_password",
					Message: "is required",
				}}}
			}
			if err := s.repo.ValidatePassword(ctx, userID, currentPassword); err != nil {
				if errors.Is(err, ErrInvalidPassword) {
					return nil, &InvalidInputError{Fields: []FieldError{{
						Field:   "current_password",
						Message: "is incorrect",
					}}}
				}
				return nil, fmt.Errorf("checking current password: %w", err)
			}
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hashing password: %w", err)
	}

	updates := map[string]interface{}{
		"password_hash":           string(hash),
		"must_change_password":    false,
		"sessions_invalidated_at": time.Now(),
		"updated_at":              time.Now(),
	}

	if err := s.repo.UpdateUser(ctx, userID, updates); err != nil {
		return nil, fmt.Errorf("updating user password: %w", err)
	}

	return s.Get(ctx, userID)
}

func (s *service) RequirePasswordChange(ctx context.Context, userID string) error {
	now := time.Now()
	return s.repo.UpdateUser(ctx, userID, map[string]interface{}{
		"must_change_password":    true,
		"sessions_invalidated_at": now,
		"updated_at":              now,
	})
}

// InvalidateSessions signs the user out everywhere by rejecting every token
func (s *service) InvalidateSessions(ctx context.Context, userID string) error {
	return s.repo.UpdateUser(ctx, userID, map[string]interface{}{
		"sessions_invalidated_at": time.Now(),
	})
}

// MarshalJSON adds the user's MRN, which follows its name, to every response that carries one.
func (v User) MarshalJSON() ([]byte, error) {
	type plain User
	p := plain(v)
	p.MRN = mrn.User(v.Username).String()
	return json.Marshal(p)
}
