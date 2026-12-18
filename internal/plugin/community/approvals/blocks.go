package approvals

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/index"
)

// ErrBlocked is returned, wrapped, for a plugin version the signed plugin index blocks.
var ErrBlocked = fmt.Errorf("%w: blocked by the plugin index", ErrNotApproved)

// blockFor returns why the signed plugin index blocks rec, or "" when it does not: its publisher's account is blocked, or its digest is in a version withdrawn with block set. A block by digest holds whatever ID or tier the plugin was approved under, so it reaches a plugin approved from its image too.
func blockFor(blocks *index.CommunityBlocks, rec Record) string {
	if blocks == nil {
		return ""
	}
	for _, p := range blocks.Publishers {
		if p.OwnerID > 0 && strconv.FormatInt(p.OwnerID, 10) == rec.OwnerID {
			return withFixed("its publisher is blocked: "+orUnstated(p.Reason), "")
		}
	}
	for id, entry := range blocks.Plugins {
		sameRepo := id == rec.ID && (entry.RepositoryID == 0 || strconv.FormatInt(entry.RepositoryID, 10) == rec.RepositoryID)
		for _, y := range entry.Yanked {
			if !y.Block {
				continue
			}
			if (y.Digest != "" && y.Digest == rec.Digest) || (y.Digest == "" && sameRepo && y.Version == rec.Version) {
				return withFixed("version "+rec.Version+" is blocked: "+orUnstated(y.Reason), fixedVersion(entry, rec.Version))
			}
		}
	}
	return ""
}

func orUnstated(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return "no reason was given"
	}
	return reason
}

// fixedVersion is the lowest fixed version the advisories against version name, if any.
func fixedVersion(entry index.CommunityPluginBlocks, version string) string {
	fixed := ""
	for _, a := range entry.AffectedBy(version) {
		if a.Fixed != "" && (fixed == "" || index.Less(a.Fixed, fixed)) {
			fixed = a.Fixed
		}
	}
	return fixed
}

func withFixed(reason, fixed string) string {
	if fixed != "" {
		return reason + ". Version " + fixed + " fixes it; an administrator can update to it"
	}
	return reason
}

// notices are what the index says about rec that only informs: advisories against its version, its version withdrawn without a block, and the plugin delisted. Each is an event detail.
func notices(blocks *index.CommunityBlocks, rec Record) []Event {
	if blocks == nil {
		return nil
	}
	entry, ok := blocks.Plugins[rec.ID]
	if !ok || (entry.RepositoryID != 0 && strconv.FormatInt(entry.RepositoryID, 10) != rec.RepositoryID) {
		return nil
	}
	event := func(action, detail string) Event {
		return Event{PluginID: rec.ID, Action: action, Version: rec.Version, Digest: rec.Digest, Actor: actorMarmot, Detail: detail}
	}
	var out []Event
	for _, a := range entry.AffectedBy(rec.Version) {
		detail := fmt.Sprintf("%s (%s): %s", a.ID, a.Severity, a.Summary)
		if a.Fixed != "" {
			detail += ". Fixed in " + a.Fixed
		}
		out = append(out, event(ActionAdvisory, detail))
	}
	for _, y := range entry.Yanked {
		if !y.Block && (y.Digest == rec.Digest || (y.Digest == "" && y.Version == rec.Version)) {
			out = append(out, event(ActionAdvisory, "Version "+rec.Version+" was withdrawn from the plugin registry: "+orUnstated(y.Reason)))
		}
	}
	if entry.Delisted {
		out = append(out, event(ActionDelisted, "Removed from the plugin registry: "+orUnstated(entry.Reason)))
	}
	return out
}

// ApplyBlocks acts on the community statements of a verified plugin index: a plugin it blocks is disabled with the reason, and any fixed version, recorded, and its running processes are stopped on this replica, the others following through the change notification; an advisory, a withdrawn version and a delisting are recorded once each and change nothing. The blocks are kept, so approving or running a blocked version later is refused too.
func (m *Manager) ApplyBlocks(ctx context.Context, blocks *index.CommunityBlocks) {
	m.mu.Lock()
	m.blocks = blocks
	m.mu.Unlock()
	if blocks == nil || m.usable() != nil {
		return
	}
	records, err := m.store.list(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to read community plugin approvals to apply the plugin index's blocks")
		return
	}
	for _, rec := range records {
		if reason := blockFor(blocks, rec); reason != "" {
			if rec.Enabled {
				m.block(ctx, rec, reason)
			}
			continue
		}
		for _, e := range notices(blocks, rec) {
			if err := m.store.notice(ctx, e); err != nil {
				log.Warn().Err(err).Str("plugin", rec.ID).Msg("Could not record a plugin index notice")
			}
		}
	}
}

// block disables rec because the index blocks it, and stops it here.
func (m *Manager) block(ctx context.Context, rec Record, reason string) {
	reason = "the plugin index blocks it: " + reason
	ok, err := m.store.block(ctx, rec.ID, rec.Digest, reason, Event{PluginID: rec.ID, Action: ActionBlocked, Version: rec.Version, Digest: rec.Digest, Actor: actorMarmot, Detail: reason})
	if err != nil {
		log.Error().Err(err).Str("plugin", rec.ID).Msg("Failed to disable a community plugin the plugin index blocks")
	}
	if ok {
		log.Warn().Str("plugin", rec.ID).Str("version", rec.Version).Str("reason", reason).Msg("Disabled a community plugin the plugin index blocks")
	}
	m.unregister(rec.ID)
}

func (m *Manager) currentBlocks() *index.CommunityBlocks {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.blocks
}

// blocked refuses rec when the last index seen blocks it.
func (m *Manager) blocked(rec Record) error {
	if reason := blockFor(m.currentBlocks(), rec); reason != "" {
		return fmt.Errorf("%w: %s@%s cannot be approved or run, because %s", ErrBlocked, rec.ID, rec.Version, reason)
	}
	return nil
}

// block disables a plugin at digest that is still enabled, recording why, in one transaction; ok is false when nothing was changed, as when another replica did it first.
func (s *store) block(ctx context.Context, id, digest, reason string, event Event) (bool, error) {
	var ok bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE community_plugins SET enabled = FALSE, disabled_reason = $3, updated_at = NOW() WHERE plugin_id = $1 AND digest = $2 AND enabled`, id, digest, reason)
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

// notice records e unless the same notice was recorded for that version already, so each replica and each index check adds it once.
func (s *store) notice(ctx context.Context, e Event) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO community_plugin_events (plugin_id, action, version, digest, actor, detail)
		SELECT $1::text, $2::text, $3::text, $4::text, $5::text, $6::text
		WHERE NOT EXISTS (SELECT 1 FROM community_plugin_events WHERE plugin_id = $1::text AND action = $2::text AND digest = $4::text AND detail = $6::text)`,
		e.PluginID, e.Action, e.Version, e.Digest, e.Actor, e.Detail)
	if err != nil {
		return fmt.Errorf("recording a notice for community plugin %s: %w", e.PluginID, err)
	}
	return nil
}

// stopSource ends the running processes of the source registered for id, if it is a community plugin's.
func stopSource(reg *plugin.Registry, id string) {
	if entry, err := reg.Get(id); err == nil {
		if source, ok := entry.Source.(*plugin.CommunitySource); ok {
			source.Stop()
		}
	}
}
