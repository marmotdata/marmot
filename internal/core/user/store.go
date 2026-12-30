package user

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/marmot/internal/crypto"
)

type Repository interface {
	CreateUser(ctx context.Context, user *User, password string) error
	GetUser(ctx context.Context, id string) (*User, error)
	GetUserByUsername(ctx context.Context, email string) (*User, error)
	FindSimilarUsernames(ctx context.Context, searchTerm string, limit int) ([]string, error)
	GetUserByProviderID(ctx context.Context, provider string, providerUserID string) (*User, error)
	UpdateUser(ctx context.Context, id string, updates map[string]interface{}) error
	UpdatePreferences(ctx context.Context, userID string, preferences map[string]interface{}) error
	DeleteUser(ctx context.Context, id string) error
	ListUsers(ctx context.Context, filter Filter) ([]*User, int, error)

	CreateUserIdentity(ctx context.Context, identity *UserIdentity) error
	GetUserIdentities(ctx context.Context, userID string) ([]*UserIdentity, error)
	DeleteUserIdentity(ctx context.Context, userID string, provider string) error
	UpdateUserIdentityProviderData(ctx context.Context, provider string, providerUserID string, data map[string]interface{}) error

	CreateAPIKey(ctx context.Context, apiKey *APIKey, keyHash string) error
	GetAPIKey(ctx context.Context, id string) (*APIKey, error)
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*APIKey, error)
	UpdateAPIKeyLastUsed(ctx context.Context, id string) error
	DeleteAPIKey(ctx context.Context, id string) error
	ListAPIKeys(ctx context.Context, userID string) ([]*APIKey, error)
	RotateAPIKey(ctx context.Context, id, keyHash, keyLookup, keyPrefix string) error

	GetProfile(ctx context.Context, userID string) (*Profile, error)
	UpdateJobTitle(ctx context.Context, userID string, jobTitle string) error

	// UnknownRoles returns the names no role has, those of deleted roles included.
	UnknownRoles(ctx context.Context, roleNames []string) ([]string, error)
	AssignRoles(ctx context.Context, userID string, roleNames []string) error
	UpdateRoles(ctx context.Context, userID string, roleNames []string) error
	HasPermission(ctx context.Context, userID string, resourceType string, action string) (bool, error)
	GetPermissionsByRoleName(ctx context.Context, roleName string) ([]Permission, error)
	ValidatePassword(ctx context.Context, userID string, password string) error
	HasPassword(ctx context.Context, userID string) (bool, error)

	UsernameExists(ctx context.Context, username string) (bool, error)
	// UsernameExistsAnyCase reports whether a username equal to this one but for letter case exists.
	UsernameExistsAnyCase(ctx context.Context, username string) (bool, error)

	SaveInvite(ctx context.Context, userID, email, tokenHash string, createdBy *string, expiresAt time.Time) error
	GetInvite(ctx context.Context, userID string) (*Invite, error)
	GetInviteByTokenHash(ctx context.Context, tokenHash string) (*Invite, error)
	FindInviteByEmail(ctx context.Context, email string) (*Invite, error)
	AcceptInvite(ctx context.Context, userID, passwordHash, name string) error
	TouchLastSeen(ctx context.Context, userID string, minInterval time.Duration) error
	GetMemberStates(ctx context.Context, ids []string) (map[string]MemberState, error)
	CountIdentitiesByProvider(ctx context.Context) (map[string]int, error)
}

type PostgresRepository struct {
	db *pgxpool.Pool
}

func NewPostgresRepository(db *pgxpool.Pool) Repository {
	return &PostgresRepository{db: db}
}

// Helper function to scan a user from a row
func scanUser(row pgx.Row) (*User, error) {
	var user User
	var preferencesJSON, rolesJSON []byte
	var profilePicture *string

	err := row.Scan(
		&user.ID,
		&user.Username,
		&user.Name,
		&profilePicture,
		&user.Active,
		&user.MustChangePassword,
		&user.SessionsInvalidatedAt,
		&preferencesJSON,
		&user.CreatedAt,
		&user.UpdatedAt,
		&rolesJSON,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("scanning user: %w", err)
	}

	if profilePicture != nil {
		user.ProfilePicture = *profilePicture
	}

	user.Preferences = make(map[string]interface{})
	if preferencesJSON != nil {
		if err := json.Unmarshal(preferencesJSON, &user.Preferences); err != nil {
			return nil, fmt.Errorf("parsing preferences: %w", err)
		}
	}

	if err := json.Unmarshal(rolesJSON, &user.Roles); err != nil {
		return nil, fmt.Errorf("parsing roles: %w", err)
	}

	return &user, nil
}

// Helper function to scan multiple users from rows
func scanUsers(rows pgx.Rows) ([]*User, error) {
	users := []*User{}
	for rows.Next() {
		var user User
		var preferencesJSON, rolesJSON []byte
		var profilePicture *string
		err := rows.Scan(
			&user.ID,
			&user.Username,
			&user.Name,
			&profilePicture,
			&user.Active,
			&user.MustChangePassword,
			&user.SessionsInvalidatedAt,
			&preferencesJSON,
			&user.CreatedAt,
			&user.UpdatedAt,
			&rolesJSON,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning user: %w", err)
		}

		if profilePicture != nil {
			user.ProfilePicture = *profilePicture
		}

		user.Preferences = make(map[string]interface{})
		if preferencesJSON != nil {
			if err := json.Unmarshal(preferencesJSON, &user.Preferences); err != nil {
				return nil, fmt.Errorf("parsing preferences: %w", err)
			}
		}

		if err := json.Unmarshal(rolesJSON, &user.Roles); err != nil {
			return nil, fmt.Errorf("parsing roles: %w", err)
		}

		users = append(users, &user)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating users: %w", err)
	}

	return users, nil
}

func (r *PostgresRepository) UsernameExistsAnyCase(ctx context.Context, username string) (bool, error) {
	var exists bool
	if err := r.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE lower(username) = lower($1))", username).Scan(&exists); err != nil {
		return false, fmt.Errorf("checking username existence: %w", err)
	}
	return exists, nil
}

func (r *PostgresRepository) UsernameExists(ctx context.Context, username string) (bool, error) {
	var exists bool
	err := r.db.QueryRow(ctx,
		"SELECT EXISTS(SELECT 1 FROM users WHERE lower(username) = lower($1))",
		username,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("checking username existence: %w", err)
	}
	return exists, nil
}

func (r *PostgresRepository) CreateUser(ctx context.Context, user *User, passwordHash string) error {
	preferencesJSON, err := json.Marshal(user.Preferences)
	if err != nil {
		return fmt.Errorf("marshaling preferences: %w", err)
	}

	query := `
    INSERT INTO users (username, name, profile_picture, password_hash, active, must_change_password, preferences, created_at, updated_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
    RETURNING id`

	var profilePicture *string
	if user.ProfilePicture != "" {
		profilePicture = &user.ProfilePicture
	}

	err = r.db.QueryRow(ctx, query,
		user.Username,
		user.Name,
		profilePicture,
		passwordHash,
		user.Active,
		user.MustChangePassword,
		preferencesJSON,
		user.CreatedAt,
		user.UpdatedAt,
	).Scan(&user.ID)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrAlreadyExists
		}
		return fmt.Errorf("creating user: %w", err)
	}

	return nil
}

func (r *PostgresRepository) GetUser(ctx context.Context, id string) (*User, error) {
	query := `
		WITH user_roles AS (
			SELECT ur.user_id,
				   json_agg(json_build_object(
					   'id', r.id,
					   'name', r.name,
					   'description', r.description,
					   'permissions', (
						   SELECT json_agg(json_build_object(
							   'id', p.id,
							   'name', p.name,
							   'description', p.description,
							   'resource_type', p.resource_type,
							   'action', p.action
						   ))
						   FROM permissions p
						   JOIN role_permissions rp ON rp.permission_id = p.id
						   WHERE rp.role_id = r.id
					   )
				   )) as roles
			FROM user_roles ur
			JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = $1
			GROUP BY ur.user_id
		)
		SELECT u.id, u.username, u.name, u.profile_picture, u.active, u.must_change_password, u.sessions_invalidated_at, u.preferences, u.created_at, u.updated_at,
			   COALESCE(ur.roles, '[]'::json)
		FROM users u
		LEFT JOIN user_roles ur ON ur.user_id = u.id
		WHERE u.id = $1`

	return scanUser(r.db.QueryRow(ctx, query, id))
}

func (r *PostgresRepository) ListUsers(ctx context.Context, filter Filter) ([]*User, int, error) {
	conditions := []string{"1=1"}
	args := []interface{}{}
	argNum := 1

	if filter.Query != "" {
		conditions = append(conditions, fmt.Sprintf("(username ILIKE $%d OR name ILIKE $%d)", argNum, argNum))
		args = append(args, "%"+filter.Query+"%")
		argNum++
	}

	if len(filter.RoleIDs) > 0 {
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM user_roles WHERE user_id = u.id AND role_id = ANY($%d))", argNum))
		args = append(args, filter.RoleIDs)
		argNum++
	}

	const invited = "EXISTS (SELECT 1 FROM user_invites ui WHERE ui.user_id = u.id)"
	switch filter.Status {
	case StatusInvited:
		conditions = append(conditions, invited)
	case StatusActive:
		conditions = append(conditions, "u.active AND NOT "+invited)
	case StatusDeactivated:
		conditions = append(conditions, "NOT u.active AND NOT "+invited)
	default:
		if filter.Active != nil {
			conditions = append(conditions, fmt.Sprintf("active = $%d", argNum))
			args = append(args, *filter.Active)
			argNum++
		}
	}

	if filter.NoTeam {
		conditions = append(conditions, "NOT EXISTS (SELECT 1 FROM team_members tm WHERE tm.user_id = u.id)")
	}

	countQuery := fmt.Sprintf(`
		SELECT COUNT(DISTINCT u.id)
		FROM users u
		WHERE %s`, strings.Join(conditions, " AND "))

	var total int
	err := r.db.QueryRow(ctx, countQuery, args...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("counting users: %w", err)
	}

	query := fmt.Sprintf(`
		WITH user_roles AS (
			SELECT ur.user_id,
				   json_agg(json_build_object(
					   'id', r.id,
					   'name', r.name,
					   'description', r.description
				   )) as roles
			FROM user_roles ur
			JOIN roles r ON r.id = ur.role_id
			GROUP BY ur.user_id
		)
		SELECT u.id, u.username, u.name, u.profile_picture, u.active, u.must_change_password, u.sessions_invalidated_at, u.preferences, u.created_at, u.updated_at,
			   COALESCE(ur.roles, '[]'::json)
		FROM users u
		LEFT JOIN user_roles ur ON ur.user_id = u.id
		WHERE %s
		ORDER BY u.created_at DESC
		LIMIT $%d OFFSET $%d`, strings.Join(conditions, " AND "), argNum, argNum+1)

	args = append(args, filter.Limit, filter.Offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("querying users: %w", err)
	}
	defer rows.Close()

	users, err := scanUsers(rows)
	if err != nil {
		return nil, 0, fmt.Errorf("scanning users: %w", err)
	}

	return users, total, nil
}

func (r *PostgresRepository) UpdateUser(ctx context.Context, id string, updates map[string]interface{}) error {
	if len(updates) == 0 {
		return nil
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	for field := range updates {
		var exists bool
		err := tx.QueryRow(ctx,
			"SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'users' AND column_name = $1)",
			field).Scan(&exists)
		if err != nil {
			return fmt.Errorf("validating column: %w", err)
		}
		if !exists {
			return fmt.Errorf("invalid column name: %s", field)
		}
	}

	setStatements := make([]string, 0, len(updates))
	args := make([]interface{}, 0, len(updates)+1)
	argNum := 1

	for field, value := range updates {
		setStatements = append(setStatements, fmt.Sprintf("%s = $%d", field, argNum))
		args = append(args, value)
		argNum++
	}

	if _, ok := updates["updated_at"]; !ok {
		setStatements = append(setStatements, "updated_at = NOW()")
	}

	query := fmt.Sprintf(`
        UPDATE users
        SET %s
        WHERE id = $%d`,
		strings.Join(setStatements, ", "),
		argNum,
	)

	args = append(args, id)

	commandTag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrAlreadyExists
		}
		return fmt.Errorf("updating user: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return tx.Commit(ctx)
}

func (r *PostgresRepository) UpdatePreferences(ctx context.Context, userID string, preferences map[string]interface{}) error {
	var currentPrefsJSON []byte
	err := r.db.QueryRow(ctx,
		"SELECT COALESCE(preferences, '{}'::jsonb) FROM users WHERE id = $1",
		userID,
	).Scan(&currentPrefsJSON)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("getting current preferences: %w", err)
	}

	var currentPrefs map[string]interface{}
	if err := json.Unmarshal(currentPrefsJSON, &currentPrefs); err != nil {
		return fmt.Errorf("unmarshaling current preferences: %w", err)
	}

	if currentPrefs == nil {
		currentPrefs = make(map[string]interface{})
	}

	for k, v := range preferences {
		currentPrefs[k] = v
	}

	prefsJSON, err := json.Marshal(currentPrefs)
	if err != nil {
		return fmt.Errorf("marshaling preferences: %w", err)
	}

	commandTag, err := r.db.Exec(ctx,
		"UPDATE users SET preferences = $1::jsonb, updated_at = NOW() WHERE id = $2",
		prefsJSON, userID,
	)
	if err != nil {
		return fmt.Errorf("updating preferences: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return nil
}

func (r *PostgresRepository) DeleteUser(ctx context.Context, id string) error {
	commandTag, err := r.db.Exec(ctx, "DELETE FROM users WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("deleting user: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return nil
}

func (r *PostgresRepository) UnknownRoles(ctx context.Context, roleNames []string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT n FROM unnest($1::text[]) AS n
		WHERE NOT EXISTS (SELECT 1 FROM roles WHERE name = n AND deleted_at IS NULL)
		ORDER BY n`, roleNames)
	if err != nil {
		return nil, fmt.Errorf("checking roles: %w", err)
	}
	unknown, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("checking roles: %w", err)
	}
	return unknown, nil
}

func (r *PostgresRepository) AssignRoles(ctx context.Context, userID string, roleNames []string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, "DELETE FROM user_roles WHERE user_id = $1", userID); err != nil {
		return fmt.Errorf("deleting existing roles: %w", err)
	}

	query := `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE name = ANY($2) AND deleted_at IS NULL`

	if _, err := tx.Exec(ctx, query, userID, roleNames); err != nil {
		return fmt.Errorf("assigning roles: %w", err)
	}

	return tx.Commit(ctx)
}

func (r *PostgresRepository) HasPermission(ctx context.Context, userID string, resourceType string, action string) (bool, error) {
	query := `
		SELECT EXISTS (
			SELECT 1
			FROM user_roles ur
			JOIN role_permissions rp ON rp.role_id = ur.role_id
			JOIN permissions p ON p.id = rp.permission_id
			WHERE ur.user_id = $1
			AND p.resource_type = $2
			AND p.action = $3
		)`

	var hasPermission bool
	err := r.db.QueryRow(ctx, query, userID, resourceType, action).Scan(&hasPermission)
	if err != nil {
		return false, fmt.Errorf("checking permission: %w", err)
	}

	return hasPermission, nil
}

func (r *PostgresRepository) ValidatePassword(ctx context.Context, userID string, password string) error {
	var storedHash string
	err := r.db.QueryRow(ctx,
		"SELECT COALESCE(password_hash, '') FROM users WHERE id = $1",
		userID,
	).Scan(&storedHash)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("getting password hash: %w", err)
	}

	// Someone created by single sign-on has no password, and refusing them at once would show the account exists.
	if storedHash == "" {
		comparePlaceholder(password)
		return ErrInvalidPassword
	}

	if err := comparePassword([]byte(storedHash), []byte(password)); err != nil {
		return ErrInvalidPassword
	}

	return nil
}

func (r *PostgresRepository) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	query := `
		WITH role_perms AS (
			SELECT rp.role_id,
				   json_agg(json_build_object(
					   'id', p.id,
					   'name', p.name,
					   'description', p.description,
					   'resource_type', p.resource_type,
					   'action', p.action
				   )) as permissions
			FROM role_permissions rp
			JOIN permissions p ON p.id = rp.permission_id
			GROUP BY rp.role_id
		),
		user_roles AS (
			SELECT ur.user_id,
				   json_agg(json_build_object(
					   'id', r.id,
					   'name', r.name,
					   'description', r.description,
					   'permissions', COALESCE(rp.permissions, '[]'::json)
				   )) as roles
			FROM user_roles ur
			JOIN roles r ON r.id = ur.role_id
			LEFT JOIN role_perms rp ON rp.role_id = r.id
			GROUP BY ur.user_id
		)
		SELECT u.id, u.username, u.name, u.profile_picture, u.active, u.must_change_password, u.sessions_invalidated_at, u.preferences, u.created_at, u.updated_at,
			   COALESCE(ur.roles, '[]'::json)
		FROM users u
		LEFT JOIN user_roles ur ON ur.user_id = u.id
		WHERE u.username = $1`

	user, err := scanUser(r.db.QueryRow(ctx, query, username))
	if err == nil {
		return user, nil
	}

	if !errors.Is(err, ErrUserNotFound) {
		return nil, err
	}

	queryAnyCase := `
		WITH role_perms AS (
			SELECT rp.role_id,
				   json_agg(json_build_object(
					   'id', p.id,
					   'name', p.name,
					   'description', p.description,
					   'resource_type', p.resource_type,
					   'action', p.action
				   )) as permissions
			FROM role_permissions rp
			JOIN permissions p ON p.id = rp.permission_id
			GROUP BY rp.role_id
		),
		user_roles AS (
			SELECT ur.user_id,
				   json_agg(json_build_object(
					   'id', r.id,
					   'name', r.name,
					   'description', r.description,
					   'permissions', COALESCE(rp.permissions, '[]'::json)
				   )) as roles
			FROM user_roles ur
			JOIN roles r ON r.id = ur.role_id
			LEFT JOIN role_perms rp ON rp.role_id = r.id
			GROUP BY ur.user_id
		)
		SELECT u.id, u.username, u.name, u.profile_picture, u.active, u.must_change_password, u.sessions_invalidated_at, u.preferences, u.created_at, u.updated_at,
			   COALESCE(ur.roles, '[]'::json)
		FROM users u
		LEFT JOIN user_roles ur ON ur.user_id = u.id
		WHERE lower(u.username) = lower($1)
		  AND (SELECT count(*) FROM users other WHERE lower(other.username) = lower($1)) = 1`

	// The fallback ignores case only: it is an equality, so pattern characters in the name match only themselves, and a spelling that fits two accounts names neither.
	return scanUser(r.db.QueryRow(ctx, queryAnyCase, username))
}

// FindSimilarUsernames finds usernames similar to the given search term, for "did you mean", so without closed accounts
func (r *PostgresRepository) FindSimilarUsernames(ctx context.Context, searchTerm string, limit int) ([]string, error) {
	if limit == 0 {
		limit = 5
	}

	query := `
		SELECT username
		FROM users u
		WHERE username ILIKE $1 AND NOT ` + ownership.ClosedSQL + `
		ORDER BY username
		LIMIT $2`

	pattern := "%" + searchTerm + "%"
	rows, err := r.db.Query(ctx, query, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to find similar users: %w", err)
	}
	defer rows.Close()

	usernames := []string{}
	for rows.Next() {
		var username string
		if err := rows.Scan(&username); err != nil {
			return nil, fmt.Errorf("failed to scan username: %w", err)
		}
		usernames = append(usernames, username)
	}

	return usernames, rows.Err()
}

func (r *PostgresRepository) GetUserByProviderID(ctx context.Context, provider string, providerUserID string) (*User, error) {
	query := `
		WITH role_perms AS (
			SELECT rp.role_id,
				   json_agg(json_build_object(
					   'id', p.id,
					   'name', p.name,
					   'description', p.description,
					   'resource_type', p.resource_type,
					   'action', p.action
				   )) as permissions
			FROM role_permissions rp
			JOIN permissions p ON p.id = rp.permission_id
			GROUP BY rp.role_id
		),
		user_roles AS (
			SELECT ur.user_id,
				   json_agg(json_build_object(
					   'id', r.id,
					   'name', r.name,
					   'description', r.description,
					   'permissions', COALESCE(rp.permissions, '[]'::json)
				   )) as roles
			FROM user_roles ur
			JOIN roles r ON r.id = ur.role_id
			LEFT JOIN role_perms rp ON rp.role_id = r.id
			GROUP BY ur.user_id
		)
		SELECT u.id, u.username, u.name, u.profile_picture, u.active, u.must_change_password, u.sessions_invalidated_at, u.preferences, u.created_at, u.updated_at,
			   COALESCE(ur.roles, '[]'::json)
		FROM users u
		JOIN user_identities ui ON ui.user_id = u.id
		LEFT JOIN user_roles ur ON ur.user_id = u.id
		WHERE ui.provider = $1 AND ui.provider_user_id = $2`

	return scanUser(r.db.QueryRow(ctx, query, provider, providerUserID))
}

func (r *PostgresRepository) UpdateRoles(ctx context.Context, userID string, roleNames []string) error {
	return r.AssignRoles(ctx, userID, roleNames)
}

func (r *PostgresRepository) CreateUserIdentity(ctx context.Context, identity *UserIdentity) error {
	providerDataJSON, err := json.Marshal(identity.ProviderData)
	if err != nil {
		return fmt.Errorf("marshaling provider data: %w", err)
	}

	query := `
        INSERT INTO user_identities (
            user_id, provider, provider_user_id, provider_email, provider_data,
            created_at, updated_at
        )
        VALUES ($1, $2, $3, $4, $5, $6, $7)
        RETURNING id`

	err = r.db.QueryRow(ctx, query,
		identity.UserID,
		identity.Provider,
		identity.ProviderUserID,
		identity.ProviderEmail,
		providerDataJSON,
		identity.CreatedAt,
		identity.UpdatedAt,
	).Scan(&identity.ID)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrAlreadyExists
		}
		return fmt.Errorf("creating user identity: %w", err)
	}

	return nil
}

func (r *PostgresRepository) GetUserIdentities(ctx context.Context, userID string) ([]*UserIdentity, error) {
	query := `
        SELECT id, user_id, provider, provider_user_id, provider_email, 
               provider_data, created_at, updated_at
        FROM user_identities
        WHERE user_id = $1`

	rows, err := r.db.Query(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("querying user identities: %w", err)
	}
	defer rows.Close()

	identities := []*UserIdentity{}
	for rows.Next() {
		var identity UserIdentity
		var providerDataJSON []byte

		err := rows.Scan(
			&identity.ID,
			&identity.UserID,
			&identity.Provider,
			&identity.ProviderUserID,
			&identity.ProviderEmail,
			&providerDataJSON,
			&identity.CreatedAt,
			&identity.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning user identity: %w", err)
		}

		identity.ProviderData = make(map[string]interface{})

		if len(providerDataJSON) > 0 {
			if err := json.Unmarshal(providerDataJSON, &identity.ProviderData); err != nil {
				return nil, fmt.Errorf("parsing provider data: %w", err)
			}
		}

		identities = append(identities, &identity)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating user identities: %w", err)
	}

	return identities, nil
}

func (r *PostgresRepository) DeleteUserIdentity(ctx context.Context, userID string, provider string) error {
	commandTag, err := r.db.Exec(ctx,
		"DELETE FROM user_identities WHERE user_id = $1 AND provider = $2",
		userID, provider)
	if err != nil {
		return fmt.Errorf("deleting user identity: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return nil
}

func (r *PostgresRepository) CreateAPIKey(ctx context.Context, apiKey *APIKey, keyHash string) error {
	query := `
		INSERT INTO api_keys (
			user_id, name, key_hash, key_lookup, key_prefix, expires_at, created_at
		)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7)
		RETURNING id`

	err := r.db.QueryRow(ctx, query,
		apiKey.UserID,
		apiKey.Name,
		keyHash,
		APIKeyLookup(apiKey.Key),
		apiKey.Prefix,
		apiKey.ExpiresAt,
		apiKey.CreatedAt,
	).Scan(&apiKey.ID)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrAlreadyExists
		}
		return fmt.Errorf("creating API key: %w", err)
	}

	return nil
}

func (r *PostgresRepository) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	var apiKey APIKey
	err := r.db.QueryRow(ctx, `
		SELECT id, user_id, name, COALESCE(key_prefix, ''), expires_at, last_used_at, created_at
		FROM api_keys
		WHERE id = $1`,
		id,
	).Scan(
		&apiKey.ID,
		&apiKey.UserID,
		&apiKey.Name,
		&apiKey.Prefix,
		&apiKey.ExpiresAt,
		&apiKey.LastUsedAt,
		&apiKey.CreatedAt,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("getting API key: %w", err)
	}

	return &apiKey, nil
}

// APIKeyLookup is the indexed handle for a key: a SHA-256 of the key itself.
//
// Duplicated from core/serviceaccount rather than shared, because core/user must
// not depend on it. The two must agree, which is easy: both are a plain SHA-256
// of the key. A fast hash is right here and wrong for a password, since the
// input is 32 bytes from crypto/rand and there is no dictionary to attack.
// bcrypt still does the verifying.
func APIKeyLookup(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (r *PostgresRepository) GetAPIKeyByHash(ctx context.Context, keyToValidate string) (*APIKey, error) {
	// Fast path: one indexed lookup, one bcrypt comparison. WithAuth tries user
	// keys before service-account keys, so every authenticated request reaches
	// this, and it has to be O(1) rather than a scan of the whole table.
	var found APIKey
	var foundHash string
	err := r.db.QueryRow(ctx, `
        SELECT id, user_id, name, key_hash, expires_at, last_used_at, created_at
        FROM api_keys
        WHERE key_lookup = $1 AND (expires_at IS NULL OR expires_at > NOW())`,
		APIKeyLookup(keyToValidate)).
		Scan(&found.ID, &found.UserID, &found.Name, &foundHash,
			&found.ExpiresAt, &found.LastUsedAt, &found.CreatedAt)
	switch {
	case err == nil:
		if crypto.CompareAPIKey(foundHash, keyToValidate) == nil {
			return &found, nil
		}
		// A lookup hit whose bcrypt does not verify means the row was tampered
		// with. Refuse rather than falling through to the scan.
		return nil, ErrInvalidAPIKey
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, fmt.Errorf("looking up API key: %w", err)
	}

	if crypto.HasAPIKeyScheme(keyToValidate) {
		return nil, ErrUserNotFound
	}

	// Slow path, for keys issued before key_lookup existed. It cannot be
	// backfilled: deriving the lookup needs the key, and only the bcrypt hash
	// was kept. The set only shrinks as those keys are rotated.
	rows, err := r.db.Query(ctx, `
        SELECT id, user_id, name, key_hash, expires_at, last_used_at, created_at
        FROM api_keys
        WHERE key_lookup IS NULL AND (expires_at IS NULL OR expires_at > NOW())`)
	if err != nil {
		return nil, fmt.Errorf("querying API keys: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var apiKey APIKey
		var keyHash string
		err := rows.Scan(
			&apiKey.ID,
			&apiKey.UserID,
			&apiKey.Name,
			&keyHash,
			&apiKey.ExpiresAt,
			&apiKey.LastUsedAt,
			&apiKey.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning API key: %w", err)
		}

		if err := crypto.CompareAPIKey(keyHash, keyToValidate); err == nil {
			return &apiKey, nil
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating API keys: %w", err)
	}

	return nil, ErrUserNotFound
}

func (r *PostgresRepository) UpdateAPIKeyLastUsed(ctx context.Context, id string) error {
	_, err := r.db.Exec(ctx,
		"UPDATE api_keys SET last_used_at = NOW() WHERE id = $1",
		id)
	if err != nil {
		return fmt.Errorf("updating API key last used: %w", err)
	}
	return nil
}

func (r *PostgresRepository) DeleteAPIKey(ctx context.Context, id string) error {
	commandTag, err := r.db.Exec(ctx,
		"DELETE FROM api_keys WHERE id = $1",
		id,
	)
	if err != nil {
		return fmt.Errorf("deleting API key: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrUserNotFound
	}

	return nil
}

// RotateAPIKey swaps the secret behind a key. last_used_at is cleared because it described the old secret, and key_lookup moves with the hash so the old secret no longer finds the row.
func (r *PostgresRepository) RotateAPIKey(ctx context.Context, id, keyHash, keyLookup, keyPrefix string) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE api_keys
		   SET key_hash = $2, key_lookup = $3, key_prefix = NULLIF($4, ''), last_used_at = NULL
		 WHERE id = $1`,
		id, keyHash, keyLookup, keyPrefix)
	if err != nil {
		return fmt.Errorf("rotating API key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrUserNotFound
	}
	return nil
}

func (r *PostgresRepository) ListAPIKeys(ctx context.Context, userID string) ([]*APIKey, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, user_id, name, COALESCE(key_prefix, ''), expires_at, last_used_at, created_at
		FROM api_keys
		WHERE user_id = $1
		ORDER BY created_at DESC`,
		userID)
	if err != nil {
		return nil, fmt.Errorf("querying API keys: %w", err)
	}
	defer rows.Close()

	keys := []*APIKey{}
	for rows.Next() {
		var key APIKey
		err := rows.Scan(
			&key.ID,
			&key.UserID,
			&key.Name,
			&key.Prefix,
			&key.ExpiresAt,
			&key.LastUsedAt,
			&key.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning API key: %w", err)
		}
		keys = append(keys, &key)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating API keys: %w", err)
	}

	return keys, nil
}

func (r *PostgresRepository) GetPermissionsByRoleName(ctx context.Context, roleName string) ([]Permission, error) {
	query := `
		SELECT p.id, p.name, p.description, p.resource_type, p.action
		FROM permissions p
		JOIN role_permissions rp ON p.id = rp.permission_id
		JOIN roles r ON rp.role_id = r.id
		WHERE r.name = $1 AND r.deleted_at IS NULL`

	rows, err := r.db.Query(ctx, query, roleName)
	if err != nil {
		return nil, fmt.Errorf("querying permissions by role name: %w", err)
	}
	defer rows.Close()

	permissions := []Permission{}
	for rows.Next() {
		var permission Permission
		err := rows.Scan(
			&permission.ID,
			&permission.Name,
			&permission.Description,
			&permission.ResourceType,
			&permission.Action,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning permission: %w", err)
		}
		permissions = append(permissions, permission)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating permissions: %w", err)
	}

	return permissions, nil
}
