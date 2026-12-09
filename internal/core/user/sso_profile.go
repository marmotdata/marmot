package user

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// SSODisplayName works out a display name from identity provider claims: name when the provider sent one, otherwise given_name and family_name joined, and "" when it sent none of them.
func SSODisplayName(claims map[string]interface{}) string {
	if name, _ := claims["name"].(string); strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	given, _ := claims["given_name"].(string)
	family, _ := claims["family_name"].(string)
	return strings.TrimSpace(strings.TrimSpace(given) + " " + strings.TrimSpace(family))
}

// RefreshSSOProfile brings a returning member's name and stored provider claims up to date with what their identity provider sent at this sign-in, since the profile page says the name comes from single sign-on. Username and email are left alone, an inactive member is left as they are for the caller to refuse, and a provider that sends no name leaves the stored one.
func (s *service) RefreshSSOProfile(ctx context.Context, u *User, provider string, providerUserID string, claims map[string]interface{}) (*User, error) {
	if u == nil || !u.Active {
		return u, nil
	}

	if err := s.repo.UpdateUserIdentityProviderData(ctx, provider, providerUserID, claims); err != nil {
		return u, err
	}

	name := SSODisplayName(claims)
	if name == "" || name == u.Name {
		return u, nil
	}
	if err := s.repo.UpdateUser(ctx, u.ID, map[string]interface{}{"name": name, "updated_at": time.Now()}); err != nil {
		return u, fmt.Errorf("updating name from single sign-on: %w", err)
	}
	updated := *u
	updated.Name = name
	return &updated, nil
}

// UpdateUserIdentityProviderData replaces the claims stored for one provider identity, leaving its email and the account it belongs to as they are.
func (r *PostgresRepository) UpdateUserIdentityProviderData(ctx context.Context, provider string, providerUserID string, data map[string]interface{}) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshaling provider data: %w", err)
	}
	if _, err := r.db.Exec(ctx,
		`UPDATE user_identities SET provider_data = $3, updated_at = NOW() WHERE provider = $1 AND provider_user_id = $2`,
		provider, providerUserID, raw); err != nil {
		return fmt.Errorf("updating provider data: %w", err)
	}
	return nil
}
