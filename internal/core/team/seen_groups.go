package team

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// SeenGroupRetention is how long a group name the identity provider sent at sign-in is remembered without being sent again.
const SeenGroupRetention = 90 * 24 * time.Hour

// maxSeenGroupsPerSignIn caps how many of one sign-in's groups are remembered, so a directory that sends thousands of groups cannot grow the table without bound.
const maxSeenGroupsPerSignIn = 500

// SeenGroup is a group name an identity provider sent at sign-in, kept so an administrator can see why a group mapping does or does not apply. It records no user.
type SeenGroup struct {
	Provider   string    `json:"provider"`
	GroupName  string    `json:"group_name"`
	LastSeenAt time.Time `json:"last_seen_at"`
} // @name SSOSeenGroup

// RecordSeenGroups remembers the group names a provider sent at a sign-in and forgets those not sent for SeenGroupRetention.
func (s *Service) RecordSeenGroups(ctx context.Context, provider string, groups []string) error {
	if provider == "" || len(groups) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(groups))
	names := make([]string, 0, len(groups))
	for _, g := range groups {
		if g == "" {
			continue
		}
		if _, dup := seen[g]; dup {
			continue
		}
		seen[g] = struct{}{}
		names = append(names, g)
		if len(names) == maxSeenGroupsPerSignIn {
			break
		}
	}
	if len(names) == 0 {
		return nil
	}
	return s.repo.RecordSeenGroups(ctx, provider, names, SeenGroupRetention)
}

// ListSeenGroups lists the groups seen at sign-in within SeenGroupRetention, for one provider or for all when provider is empty.
func (s *Service) ListSeenGroups(ctx context.Context, provider string) ([]*SeenGroup, error) {
	return s.repo.ListSeenGroups(ctx, provider, time.Now().Add(-SeenGroupRetention))
}

// GroupNearMatch returns the group in candidates that differs from name only by letter case or surrounding spaces, and false when name matches one exactly or none is that close. Mappings still match exactly; this only explains why one does not.
func GroupNearMatch(name string, candidates []string) (string, bool) {
	folded := strings.TrimSpace(name)
	var near string
	found := false
	for _, c := range candidates {
		if c == name {
			return "", false
		}
		if !found && strings.EqualFold(strings.TrimSpace(c), folded) {
			near, found = c, true
		}
	}
	return near, found
}

func (r *PostgresRepository) RecordSeenGroups(ctx context.Context, provider string, groups []string, retention time.Duration) error {
	// A group already seen within the hour is left alone, so frequent sign-ins do not rewrite the same rows.
	if _, err := r.db.Exec(ctx, `
		INSERT INTO sso_seen_groups (provider, group_name, last_seen_at)
		SELECT $1, g, NOW() FROM unnest($2::text[]) AS g
		ON CONFLICT (provider, group_name) DO UPDATE SET last_seen_at = EXCLUDED.last_seen_at
		WHERE sso_seen_groups.last_seen_at < NOW() - INTERVAL '1 hour'`, provider, groups); err != nil {
		return fmt.Errorf("recording seen sso groups: %w", err)
	}
	if _, err := r.db.Exec(ctx, `DELETE FROM sso_seen_groups WHERE last_seen_at < $1`, time.Now().Add(-retention)); err != nil {
		return fmt.Errorf("pruning seen sso groups: %w", err)
	}
	return nil
}

func (r *PostgresRepository) ListSeenGroups(ctx context.Context, provider string, since time.Time) ([]*SeenGroup, error) {
	rows, err := r.db.Query(ctx, `
		SELECT provider, group_name, last_seen_at
		FROM sso_seen_groups
		WHERE ($1 = '' OR provider = $1) AND last_seen_at >= $2
		ORDER BY provider, lower(group_name), group_name`, provider, since)
	if err != nil {
		return nil, fmt.Errorf("listing seen sso groups: %w", err)
	}
	defer rows.Close()

	groups := []*SeenGroup{}
	for rows.Next() {
		g := &SeenGroup{}
		if err := rows.Scan(&g.Provider, &g.GroupName, &g.LastSeenAt); err != nil {
			return nil, fmt.Errorf("scanning seen sso group: %w", err)
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}
