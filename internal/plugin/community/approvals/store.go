package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// notifyChannel is the Postgres channel a replica notifies when it approves, updates, disables or removes a community plugin, so the others follow without waiting for their next check.
const notifyChannel = "community_plugins"

// Record is one approved community plugin: the exact version, who signs it and what it may do.
type Record struct {
	ID               string                `json:"id"`
	Version          string                `json:"version"`
	Digest           string                `json:"digest"`
	OCIRepository    string                `json:"oci_repository"`
	SourceRepository string                `json:"source_repository"`
	SignerWorkflow   string                `json:"signer_workflow"`
	OwnerID          string                `json:"owner_id"`
	RepositoryID     string                `json:"repository_id"`
	Tier             string                `json:"tier"`
	Permissions      pluginsdk.Permissions `json:"permissions"`
	Manifest         string                `json:"manifest"`
	ToolsDigest      string                `json:"tools_digest,omitempty"`
	TriggersDigest   string                `json:"triggers_digest,omitempty"`
	Enabled          bool                  `json:"enabled"`
	DisabledReason   string                `json:"disabled_reason,omitempty"`
	ApprovedBy       string                `json:"approved_by"`
	ApprovedAt       time.Time             `json:"approved_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
} // @name CommunityPluginRecord

// Event is one entry in the record of what was done to community plugins.
type Event struct {
	PluginID  string    `json:"plugin_id"`
	Action    string    `json:"action"`
	Version   string    `json:"version,omitempty"`
	Digest    string    `json:"digest,omitempty"`
	Actor     string    `json:"actor"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt time.Time `json:"created_at"`
} // @name CommunityPluginEvent

// Actions recorded for community plugins.
const (
	ActionApproved = "approved"
	ActionUpdated  = "updated"
	ActionDisabled = "disabled"
	ActionRemoved  = "removed"
	ActionRefused  = "refused"
	// ActionBlocked is a version the signed plugin index blocks, which Marmot disabled; ActionAdvisory and ActionDelisted only notify.
	ActionBlocked  = "blocked"
	ActionAdvisory = "advisory"
	ActionDelisted = "delisted"
)

// actorMarmot is the actor of what Marmot does by itself.
const actorMarmot = "marmot"

type store struct {
	db *pgxpool.Pool
}

const recordColumns = `plugin_id, version, digest, oci_repository, source_repository, signer_workflow, owner_id, repository_id, tier, permissions, manifest, tools_digest, triggers_digest, enabled, disabled_reason, approved_by, approved_at, updated_at`

func scanRecord(s interface{ Scan(...any) error }) (*Record, error) {
	var r Record
	var permissions []byte
	if err := s.Scan(&r.ID, &r.Version, &r.Digest, &r.OCIRepository, &r.SourceRepository, &r.SignerWorkflow, &r.OwnerID, &r.RepositoryID, &r.Tier, &permissions, &r.Manifest, &r.ToolsDigest, &r.TriggersDigest, &r.Enabled, &r.DisabledReason, &r.ApprovedBy, &r.ApprovedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(permissions, &r.Permissions); err != nil {
		return nil, fmt.Errorf("reading the permissions of %s: %w", r.ID, err)
	}
	return &r, nil
}

func (s *store) list(ctx context.Context) ([]Record, error) {
	rows, err := s.db.Query(ctx, `SELECT `+recordColumns+` FROM community_plugins ORDER BY plugin_id`)
	if err != nil {
		return nil, fmt.Errorf("listing community plugins: %w", err)
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		r, err := scanRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// get returns the record of id, or nil when there is none.
func (s *store) get(ctx context.Context, id string) (*Record, error) {
	r, err := scanRecord(s.db.QueryRow(ctx, `SELECT `+recordColumns+` FROM community_plugins WHERE plugin_id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading community plugin %s: %w", id, err)
	}
	return r, nil
}

// put writes a record and its event and tells the other replicas, in one transaction. With expectDigest set the write happens only while the stored digest is still that one, so two administrators updating at once cannot both win; ok is false when it did not.
func (s *store) put(ctx context.Context, r Record, event Event, expectDigest string) (ok bool, err error) {
	permissions, err := json.Marshal(r.Permissions)
	if err != nil {
		return false, err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var tag interface{ RowsAffected() int64 }
		if expectDigest == "" {
			t, err := tx.Exec(ctx, `
				INSERT INTO community_plugins (`+recordColumns+`)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, NOW(), NOW())
				ON CONFLICT (plugin_id) DO NOTHING`,
				r.ID, r.Version, r.Digest, r.OCIRepository, r.SourceRepository, r.SignerWorkflow, r.OwnerID, r.RepositoryID, r.Tier, permissions, r.Manifest, r.ToolsDigest, r.TriggersDigest, r.Enabled, r.DisabledReason, r.ApprovedBy)
			if err != nil {
				return fmt.Errorf("saving community plugin %s: %w", r.ID, err)
			}
			tag = t
		} else {
			t, err := tx.Exec(ctx, `
				UPDATE community_plugins SET version = $2, digest = $3, oci_repository = $4, source_repository = $5, signer_workflow = $6, owner_id = $7, repository_id = $8, tier = $9, permissions = $10, manifest = $11, tools_digest = $12, triggers_digest = $13, enabled = $14, disabled_reason = $15, approved_by = $16, approved_at = NOW(), updated_at = NOW()
				WHERE plugin_id = $1 AND digest = $17`,
				r.ID, r.Version, r.Digest, r.OCIRepository, r.SourceRepository, r.SignerWorkflow, r.OwnerID, r.RepositoryID, r.Tier, permissions, r.Manifest, r.ToolsDigest, r.TriggersDigest, r.Enabled, r.DisabledReason, r.ApprovedBy, expectDigest)
			if err != nil {
				return fmt.Errorf("saving community plugin %s: %w", r.ID, err)
			}
			tag = t
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		ok = true
		if err := insertEvent(ctx, tx, event); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, r.ID)
		return err
	})
	return ok, err
}

// disable turns a plugin off and records why.
func (s *store) disable(ctx context.Context, id, reason string, event Event) (bool, error) {
	var ok bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE community_plugins SET enabled = FALSE, disabled_reason = $2, updated_at = NOW() WHERE plugin_id = $1`, id, reason)
		if err != nil {
			return fmt.Errorf("disabling community plugin %s: %w", id, err)
		}
		if ok = tag.RowsAffected() > 0; !ok {
			return nil
		}
		if err := insertEvent(ctx, tx, event); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, id)
		return err
	})
	return ok, err
}

// remove deletes a plugin's record and every pipeline's allowances for it.
func (s *store) remove(ctx context.Context, id string, event Event) (bool, error) {
	var ok bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM community_plugins WHERE plugin_id = $1`, id)
		if err != nil {
			return fmt.Errorf("removing community plugin %s: %w", id, err)
		}
		if ok = tag.RowsAffected() > 0; !ok {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM community_plugin_allowances WHERE plugin_id = $1`, id); err != nil {
			return fmt.Errorf("removing the allowances of community plugin %s: %w", id, err)
		}
		// The OAuth apps registered for its sign-ins and the connections made through them go with it, refresh tokens included.
		if _, err := tx.Exec(ctx, `DELETE FROM community_oauth_connections WHERE plugin_id = $1`, id); err != nil {
			return fmt.Errorf("removing the sign-ins of community plugin %s: %w", id, err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM community_oauth_apps WHERE plugin_id = $1`, id); err != nil {
			return fmt.Errorf("removing the sign-ins of community plugin %s: %w", id, err)
		}
		if err := insertEvent(ctx, tx, event); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, id)
		return err
	})
	return ok, err
}

func insertEvent(ctx context.Context, tx pgx.Tx, e Event) error {
	_, err := tx.Exec(ctx, `INSERT INTO community_plugin_events (plugin_id, action, version, digest, actor, detail) VALUES ($1, $2, $3, $4, $5, $6)`, e.PluginID, e.Action, e.Version, e.Digest, e.Actor, e.Detail)
	if err != nil {
		return fmt.Errorf("recording what was done to community plugin %s: %w", e.PluginID, err)
	}
	return nil
}

// record writes an event on its own, such as a refusal.
func (s *store) record(ctx context.Context, e Event) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return insertEvent(ctx, tx, e) })
}

// events returns the latest events of a plugin, or of every plugin when id is empty.
func (s *store) events(ctx context.Context, id string, limit int) ([]Event, error) {
	rows, err := s.db.Query(ctx, `SELECT plugin_id, action, version, digest, actor, detail, created_at FROM community_plugin_events WHERE $1 = '' OR plugin_id = $1 ORDER BY created_at DESC, id DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, fmt.Errorf("reading community plugin events: %w", err)
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.PluginID, &e.Action, &e.Version, &e.Digest, &e.Actor, &e.Detail, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
