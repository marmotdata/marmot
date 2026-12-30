package asset

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/taglist"
)

// Roles rank what a writer says about an asset. A lower rank wins a field both set: a person or Terraform first, then the system that owns the asset, then a system that only federates it, then a community plugin, then one that merely mentions the asset in lineage.
const (
	RoleManual    = "manual"
	RoleNative    = "native"
	RoleFederated = "federated"
	RoleCommunity = "community"
	RoleReference = "reference"
)

var roleRank = map[string]int{RoleManual: 0, RoleNative: 1, RoleFederated: 2, RoleCommunity: 3, RoleReference: 4}

// writerSourceSeparator stands for the slash of a community plugin's ID inside a writer key. A core ID holds neither a slash nor a colon, so every key written before community plugins existed reads the same as it always did.
const writerSourceSeparator = ":"

// EncodeWriterSource writes a plugin ID the way a writer key holds it: with the slash of a community ID, "<owner>/<name>", replaced, so the source is always what follows the last slash of the key, whatever the pipeline is called.
func EncodeWriterSource(source string) string {
	return strings.ReplaceAll(source, "/", writerSourceSeparator)
}

// decodeWriterSource is the plugin ID an encoded source stands for.
func decodeWriterSource(encoded string) string {
	return strings.ReplaceAll(encoded, writerSourceSeparator, "/")
}

// WriterSource returns the plugin ID of the pipeline run a writer key names, or "" for any other writer.
func WriterSource(writer string) string {
	if !strings.HasPrefix(writer, "run:") {
		return ""
	}
	return ParseWriter(writer).Source
}

// ErrInvalidMRN is returned for a string that is not an asset MRN in either form.
var ErrInvalidMRN = errors.New("invalid asset MRN")

// ExistsError is ErrAlreadyExists carrying the asset that already holds the MRN, so an API caller can be told which asset to import or update instead.
type ExistsError struct {
	Asset *Asset
}

func (e *ExistsError) Error() string { return ErrAlreadyExists.Error() }

func (e *ExistsError) Is(target error) bool { return target == ErrAlreadyExists }

// CanonicalMRN returns the one spelling of an asset MRN given in either the legacy or the kinded form, or ErrInvalidMRN.
func CanonicalMRN(s string) (string, error) {
	m, err := mrn.ParseMRN(s)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidMRN, err)
	}
	if m.Kind != mrn.KindAsset {
		return "", fmt.Errorf("%w: %q names a %s", ErrInvalidMRN, s, m.Kind)
	}
	return m.String(), nil
}

// MRNParts is an asset MRN split into its parts for API responses, so clients never have to split the string themselves.
type MRNParts struct {
	Kind     string   `json:"kind"`
	Type     string   `json:"type"`
	Provider string   `json:"provider"`
	Zone     string   `json:"zone,omitempty"`
	Name     string   `json:"name"`
	Path     []string `json:"path"`
} // @name MRNParts

// DiscoverPath is the asset page's path for an MRN in either form, /discover/<type>/<provider>[@<zone>]/<name>, the same path the search index stores.
func DiscoverPath(s string) string {
	m, err := mrn.ParseMRN(s)
	if err != nil || m.Kind != mrn.KindAsset {
		return "/discover/" + strings.TrimPrefix(s, mrn.Prefix)
	}
	return "/discover/" + m.Type + "/" + m.ProviderSegment() + "/" + m.Name
}

// PartsOf splits an MRN for an API response, or returns nil when it does not parse.
func PartsOf(s string) *MRNParts {
	m, err := mrn.ParseMRN(s)
	if err != nil || m.Kind != mrn.KindAsset {
		return nil
	}
	return &MRNParts{Kind: string(m.Kind), Type: m.Type, Provider: m.Provider, Zone: m.Zone, Name: m.Name, Path: m.Path()}
}

// ContributionFields is what one writer says about an asset.
type ContributionFields struct {
	Name          *string                `json:"name,omitempty"`
	Type          string                 `json:"type,omitempty"`
	Providers     []string               `json:"providers,omitempty"`
	Description   *string                `json:"description,omitempty"`
	Metadata      map[string]interface{} `json:"metadata,omitempty"`
	Schema        map[string]string      `json:"schema,omitempty"`
	Tags          []string               `json:"tags,omitempty"`
	ExternalLinks []ExternalLink         `json:"external_links,omitempty"`
	Query         *string                `json:"query,omitempty"`
	QueryLanguage *string                `json:"query_language,omitempty"`
	// LinksOff are the links a source sends that somebody took off the asset. They stay off for as long as the source sends them, unless somebody adds them again.
	LinksOff []ExternalLink `json:"links_off,omitempty"`
	// SaidBefore is set when the writer says the same as the last time, apart from days and numbers, so that a tag missing since is one that people took off, also where an earlier release did not note it.
	SaidBefore bool `json:"-"`
	// SQLUnread is set when the writer could not read the asset's SQL, which is not the same as there being none. What it has on record stays.
	SQLUnread bool `json:"-"`
	// Replaces names the writer whose words these were until now, when a pipeline got another owner. Saying the same as that one is no news.
	Replaces string `json:"-"`
}

// Contribution is one writer's latest word on an asset. Writer names the pipeline run owner, API principal or integration, and Role ranks it.
type Contribution struct {
	AssetID    string             `json:"asset_id"`
	Writer     string             `json:"writer"`
	Role       string             `json:"role"`
	Fields     ContributionFields `json:"fields"`
	FirstSeen  time.Time          `json:"first_seen_at"`
	LastSeenAt time.Time          `json:"last_seen_at"`
	// ChangedAt is when the writer last said something else than before.
	ChangedAt time.Time `json:"-"`
	// Past is set on a pipeline that was deleted while its assets were kept. It counts after every other source of its rank.
	Past bool `json:"-"`
	// WriterInfo is Writer split into what a person reading it needs, filled in by the API so clients never parse writer keys.
	WriterInfo *WriterInfo `json:"writer_info,omitempty"`
} // @name AssetContribution

// WriterInfo says who a writer is. Kind is pipeline, api, openlineage, ui, marmot or legacy; the other fields are set when they apply.
type WriterInfo struct {
	Kind      string `json:"kind"`
	Pipeline  string `json:"pipeline,omitempty"`
	Source    string `json:"source,omitempty"`
	Scheduled bool   `json:"scheduled,omitempty"`
	// PrincipalType and PrincipalID name the person or service account, and PrincipalName is their display name when it could be looked up.
	PrincipalType string `json:"principal_type,omitempty"`
	PrincipalID   string `json:"principal_id,omitempty"`
	PrincipalName string `json:"principal_name,omitempty"`
	Zone          string `json:"zone,omitempty"`
} // @name AssetWriterInfo

// ParseWriter splits a writer key into its parts: run:<pipeline>/<source>[#<owner>] for pipeline runs, where the source is written as EncodeWriterSource gives it and the owner is schedule:<id> or <principal type>:<id>[/<zone>], api:<principal type>:<id> for REST and Terraform, and the fixed writers openlineage, ui, marmot and legacy.
func ParseWriter(writer string) WriterInfo {
	switch {
	case strings.HasPrefix(writer, "run:"):
		rest := strings.TrimPrefix(writer, "run:")
		rest, owner, _ := strings.Cut(rest, "#")
		info := WriterInfo{Kind: "pipeline"}
		if i := strings.LastIndex(rest, "/"); i >= 0 {
			info.Pipeline, info.Source = rest[:i], decodeWriterSource(rest[i+1:])
		} else {
			info.Pipeline = rest
		}
		if strings.HasPrefix(owner, "schedule:") {
			info.Scheduled = true
		} else if owner != "" {
			principal, zone, _ := strings.Cut(owner, "/")
			info.PrincipalType, info.PrincipalID, _ = strings.Cut(principal, ":")
			info.Zone = zone
		}
		return info
	case strings.HasPrefix(writer, "api:"):
		info := WriterInfo{Kind: "api"}
		info.PrincipalType, info.PrincipalID, _ = strings.Cut(strings.TrimPrefix(writer, "api:"), ":")
		return info
	case writer == "openlineage", writer == "ui", writer == "marmot", writer == "legacy":
		return WriterInfo{Kind: writer}
	default:
		return WriterInfo{Kind: "other"}
	}
}

// ZoneBinding records that a provider reached at a host is a named zone.
type ZoneBinding struct {
	Provider  string    `json:"provider"`
	Host      string    `json:"host"`
	Zone      string    `json:"zone"`
	Origin    string    `json:"origin"`
	UpdatedAt time.Time `json:"updated_at"`
} // @name ZoneBinding

// silentAfter is how long a source has to leave an asset alone before another of its rank that still finds the asset takes over.
const silentAfter = `30 days`

// inOrder ranks what writers say. Of people the latest to write comes first. Of sources with the same rank it is the one whose words changed last, so that two that describe one asset don't take them from each other at every run, and a deleted one comes after them.
func inOrder(contribs []Contribution) []Contribution {
	return slices.SortedStableFunc(slices.Values(contribs), func(a, b Contribution) int {
		if a.Role != b.Role {
			return cmp.Compare(roleRank[a.Role], roleRank[b.Role])
		}
		if a.Past != b.Past {
			if a.Past {
				return 1
			}
			return -1
		}
		if a.Role == RoleManual {
			return b.LastSeenAt.Compare(a.LastSeenAt)
		}
		return cmp.Or(b.ChangedAt.Compare(a.ChangedAt), cmp.Compare(a.Writer, b.Writer))
	})
}

// MergeContributions works out an asset's fields from every contribution: a single-valued field comes from the best-ranked writer that set it, metadata is overlaid so the best-ranked writer wins each key but foreign_keys, where the lists of all sources are joined, and tags are the union, without those of a deleted pipeline once another source of its rank or a better one has any. A description a source made up itself only counts where nobody wrote one.
func MergeContributions(contribs []Contribution) ContributionFields {
	sorted := inOrder(contribs)

	var out ContributionFields
	var madeUp *string
	for _, c := range sorted {
		f := c.Fields
		if out.Name == nil && f.Name != nil && *f.Name != "" {
			out.Name = f.Name
		}
		if out.Type == "" && f.Type != "" {
			out.Type = f.Type
		}
		if len(out.Providers) == 0 && len(f.Providers) > 0 {
			out.Providers = f.Providers
		}
		if out.Description == nil {
			var filler *string
			out.Description, filler = describes(c.Role, f)
			// The sentence of a deleted pipeline is nobody's word, and no run would take it away.
			if !c.Past {
				madeUp = cmp.Or(madeUp, filler)
			}
		}
		if out.Schema == nil && len(f.Schema) > 0 {
			out.Schema = f.Schema
		}
		if out.ExternalLinks == nil && len(f.ExternalLinks) > 0 {
			out.ExternalLinks = f.ExternalLinks
		}
		if out.Query == nil && f.Query != nil && *f.Query != "" {
			out.Query = f.Query
			out.QueryLanguage = f.QueryLanguage
		}
	}

	if out.Description == nil {
		out.Description = madeUp
	}
	// People took off all there were, which is not the same as nobody having said anything about links.
	if out.ExternalLinks == nil && slices.ContainsFunc(sorted, func(c Contribution) bool { return len(c.Fields.LinksOff) > 0 }) {
		out.ExternalLinks = []ExternalLink{}
	}

	out.Metadata = map[string]interface{}{}
	for i := len(sorted) - 1; i >= 0; i-- {
		maps.Copy(out.Metadata, sorted[i].Fields.Metadata)
	}
	joinForeignKeys(sorted, out.Metadata)

	seen := map[string]bool{}
	out.Tags = []string{}
	tagged := false
	for _, c := range sorted {
		if c.Past && tagged {
			continue
		}
		tagged = tagged || !c.Past && !c.Edited() && len(c.Fields.Tags) > 0
		for _, t := range c.Fields.Tags {
			if t != "" && !seen[t] {
				seen[t] = true
				out.Tags = append(out.Tags, t)
			}
		}
	}
	return out
}

// ResolveMRNs turns incoming MRNs, legacy, kinded or carrying a host hint, into the MRNs of the assets they name, following aliases. An MRN nothing answers to comes back canonical. The result is index-aligned with the input.
func (r *PostgresRepository) ResolveMRNs(ctx context.Context, mrns []string) ([]string, error) {
	if len(mrns) == 0 {
		return []string{}, nil
	}
	rows, err := r.db.Query(ctx, `SELECT marmot_resolve_asset_mrn(m) FROM unnest($1::text[]) WITH ORDINALITY AS u(m, i) ORDER BY i`, mrns)
	if err != nil {
		return nil, fmt.Errorf("resolving MRNs: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0, len(mrns))
	for rows.Next() {
		var s *string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("scanning resolved MRN: %w", err)
		}
		if s == nil {
			out = append(out, "")
		} else {
			out = append(out, *s)
		}
	}
	return out, rows.Err()
}

// MoveMRN gives an asset a new MRN in place, keeping its id and so everything attached to it, and leaves the old MRN as an alias. Lineage follows through the foreign key; documentation keyed by MRN is moved here.
func (r *PostgresRepository) MoveMRN(ctx context.Context, assetID, newMRN, reason string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var oldMRN string
	if err := tx.QueryRow(ctx, `SELECT mrn FROM assets WHERE id = $1 FOR UPDATE`, assetID).Scan(&oldMRN); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("locking asset: %w", err)
	}
	if oldMRN == newMRN {
		return nil
	}

	if _, err := tx.Exec(ctx, `DELETE FROM mrn_aliases WHERE alias = $1`, newMRN); err != nil {
		return fmt.Errorf("clearing alias: %w", err)
	}
	// The new MRN goes to the links below by the foreign keys, first the ones that leave the asset and then the ones that reach it, so two assets linked both ways and moved at once would wait for each other: both take their links in one order.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM lineage_edges WHERE source_mrn = $1 OR target_mrn = $1 ORDER BY id FOR UPDATE`, oldMRN); err != nil {
		return fmt.Errorf("locking the links: %w", err)
	}
	// Saving a document locks it and then its asset in the search index, so the documents are locked before the asset changes there.
	for _, lock := range []string{
		// New documents have no row to lock yet
		`SELECT pg_advisory_xact_lock(document_lock($1))`,
		`SELECT 1 FROM documentation WHERE mrn = $1 ORDER BY id FOR UPDATE`,
	} {
		if _, err := tx.Exec(ctx, lock, oldMRN); err != nil {
			return fmt.Errorf("locking the documents: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE assets SET mrn = $2, updated_at = NOW() WHERE id = $1`, assetID, newMRN); err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return fmt.Errorf("moving asset MRN: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE doc_pages SET entity_id = $2 WHERE entity_type = 'asset' AND entity_id = $1`, oldMRN, newMRN); err != nil {
		return fmt.Errorf("moving doc pages: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE documentation d SET mrn = $2 WHERE mrn = $1 AND NOT EXISTS (SELECT 1 FROM documentation o WHERE o.mrn = $2 AND o.source = d.source)`, oldMRN, newMRN); err != nil {
		return fmt.Errorf("moving documentation: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES ($1, 'asset', $2, $3)
		ON CONFLICT (alias) DO UPDATE SET entity_id = EXCLUDED.entity_id, kind = EXCLUDED.kind, reason = EXCLUDED.reason, created_at = NOW()`,
		oldMRN, assetID, reason); err != nil {
		return fmt.Errorf("recording alias: %w", err)
	}
	in := r.within(tx)
	moved, err := in.Get(ctx, assetID)
	if err != nil {
		return fmt.Errorf("reading the moved asset: %w", err)
	}
	if err := in.protect(ctx, moved); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AddAlias records alias as an MRN the asset answers to. It refuses an alias that is any asset's current MRN, and leaves alone an alias that already leads to another asset, so the first asset to claim a name keeps it.
func (r *PostgresRepository) AddAlias(ctx context.Context, assetID, alias, reason string) error {
	tag, err := r.db.Exec(ctx, `
		INSERT INTO mrn_aliases (alias, kind, entity_id, reason)
		SELECT $1, 'asset', $2, $3
		WHERE EXISTS (SELECT 1 FROM assets WHERE id = $2)
		  AND NOT EXISTS (SELECT 1 FROM assets WHERE mrn = $1)
		ON CONFLICT (alias) DO NOTHING`, alias, assetID, reason)
	if err != nil {
		return fmt.Errorf("recording alias: %w", err)
	}
	if tag.RowsAffected() == 0 {
		var owner string
		err := r.db.QueryRow(ctx, `SELECT id FROM assets WHERE mrn = $1`, alias).Scan(&owner)
		switch {
		case err == nil && owner != assetID:
			return ErrConflict
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("checking alias owner: %w", err)
		}
	}
	return nil
}

// AnyUnconfirmed reports whether one of the assets is that of a fact Marmot suggested and nobody has confirmed.
func (r *PostgresRepository) AnyUnconfirmed(ctx context.Context, ids ...string) (bool, error) {
	var found bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = ANY($1) AND confirm_by IS NOT NULL)`, ids).Scan(&found); err != nil {
		return false, fmt.Errorf("looking for unconfirmed facts: %w", err)
	}
	return found, nil
}

// MergeAssets folds loser into winner; see marmot_merge_assets.
func (r *PostgresRepository) MergeAssets(ctx context.Context, loserID, winnerID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("merging assets: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Both are locked first, in one order. What is saved on the asset that goes waits and is then told it is gone. A new row on the one that stays may not wait, as it could hold a key this merge needs.
	locks := []struct{ id, how string }{{loserID, "FOR UPDATE"}, {winnerID, "FOR NO KEY UPDATE"}}
	if winnerID < loserID {
		slices.Reverse(locks)
	}
	for _, l := range locks {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 `+l.how, l.id); err != nil {
			return fmt.Errorf("locking assets: %w", err)
		}
	}
	// Moving the links writes anew what tables their partitions are in, link by link. Two merges of tables that share partitions, or partitions of partitions, take the links and those rows in one order, or they would wait for each other.
	for _, order := range []string{
		`SELECT 1 FROM lineage_edges e JOIN assets a ON a.mrn IN (e.source_mrn, e.target_mrn) WHERE a.id = $1 ORDER BY e.id FOR UPDATE OF e`,
		`WITH RECURSIVE below(mrn, level) AS (
			SELECT mrn, 0 FROM assets WHERE id = $1
			UNION SELECT e.target_mrn, b.level + 1 FROM below b JOIN lineage_edges e ON e.source_mrn = b.mrn AND e.type = 'CONTAINS' WHERE b.level < 10)
		SELECT 1 FROM asset_partitions WHERE asset_id IN (SELECT a.id FROM below b JOIN assets a ON a.mrn = b.mrn WHERE b.level > 0) ORDER BY asset_id FOR UPDATE`,
	} {
		if _, err := tx.Exec(ctx, order, loserID); err != nil {
			return fmt.Errorf("locking the links: %w", err)
		}
	}
	// Saving a document locks it and then its asset in the search index, so the documents are locked before an asset changes there.
	for _, lock := range []string{
		// New documents have no row to lock yet
		`SELECT pg_advisory_xact_lock(document_lock(mrn)) FROM (SELECT mrn FROM assets WHERE id IN ($1, $2) ORDER BY mrn OFFSET 0) merged`,
		`SELECT 1 FROM documentation WHERE mrn IN (SELECT mrn FROM assets WHERE id IN ($1, $2)) ORDER BY id FOR UPDATE`,
	} {
		if _, err := tx.Exec(ctx, lock, loserID, winnerID); err != nil {
			return fmt.Errorf("locking the documents: %w", err)
		}
	}
	for _, move := range moveWritten {
		if _, err := tx.Exec(ctx, move, loserID, winnerID); err != nil {
			return fmt.Errorf("moving what people wrote: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT marmot_merge_assets($1, $2)`, loserID, winnerID); err != nil {
		if strings.Contains(err.Error(), "asset not found") {
			return ErrNotFound
		}
		return fmt.Errorf("merging assets: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("merging assets: %w", err)
	}
	return nil
}

// moveWritten carries over what marmot_merge_assets does not: the description people wrote and their notes on columns, below the winner's own where both have one, the other markers on columns, what one person changed on both apart from the name, the tags, links and terms people took off, that a person linked a term a rule or a pipeline had linked too, the lines they turned off and that the table is not about people.
var moveWritten = []string{
	`UPDATE assets w SET user_description = CASE WHEN btrim(COALESCE(w.user_description, '')) = '' THEN l.user_description ELSE w.user_description || E'\n\n' || l.user_description END
		FROM assets l WHERE l.id = $1 AND w.id = $2 AND btrim(COALESCE(l.user_description, '')) <> '' AND l.user_description IS DISTINCT FROM l.description AND l.user_description IS DISTINCT FROM w.user_description`,
	`INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii, certified, description, updated_by, updated_at, placed)
		SELECT a.id, f.schema_name, f.field_path, f.pii, f.certified, f.description, f.updated_by, f.updated_at, f.placed FROM asset_field_annotations f JOIN assets a ON a.id = $2 WHERE f.asset_id = $1
		ON CONFLICT (asset_id, schema_name, field_path) DO UPDATE SET pii = asset_field_annotations.pii OR EXCLUDED.pii, certified = asset_field_annotations.certified OR EXCLUDED.certified,
			placed = asset_field_annotations.placed AND EXCLUDED.placed,
			description = CASE WHEN asset_field_annotations.description = EXCLUDED.description THEN EXCLUDED.description ELSE NULLIF(concat_ws(E'\n\n', asset_field_annotations.description, EXCLUDED.description), '') END`,
	`INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id, source, created_by, created_at)
		SELECT a.id, t.schema_name, t.field_path, t.glossary_term_id, t.source, t.created_by, t.created_at FROM asset_field_terms t JOIN assets a ON a.id = $2 WHERE t.asset_id = $1
		ON CONFLICT DO NOTHING`,
	`UPDATE asset_terms w SET source = l.source, created_by = l.created_by FROM asset_terms l
		WHERE l.asset_id = $1 AND w.asset_id = $2 AND l.glossary_term_id = w.glossary_term_id AND l.source = 'user' AND w.source IS DISTINCT FROM 'user'`,
	`UPDATE asset_contributions w SET fields = (l.fields - 'name') || jsonb_strip_nulls(w.fields - 'metadata') || jsonb_build_object(
			'metadata', COALESCE(NULLIF(l.fields->'metadata', 'null'), '{}') || COALESCE(NULLIF(w.fields->'metadata', 'null'), '{}'),
			'tags', (SELECT COALESCE(jsonb_agg(DISTINCT v), '[]') FROM jsonb_path_query(jsonb_build_array(w.fields, l.fields), '$[*].tags[*]') v),
			'external_links', (SELECT COALESCE(jsonb_agg(DISTINCT v), '[]') FROM jsonb_path_query(jsonb_build_array(w.fields, l.fields), '$[*].external_links[*]') v))
		FROM asset_contributions l WHERE l.asset_id = $1 AND w.asset_id = $2 AND l.writer = w.writer AND (l.writer = '` + uiWriter + `' OR starts_with(l.writer, 'api:user:') OR starts_with(l.writer, 'api:') AND COALESCE(l.fields->>'type', '') = '')`,
	`UPDATE asset_contributions w SET fields = ` + withoutTakenOff("w.fields", "l.fields", "false") + ` FROM asset_contributions l
		WHERE l.asset_id = $1 AND w.asset_id = $2 AND l.writer = w.writer AND (l.fields ?| ARRAY['tags_off', 'links_off', 'terms_off'])`,
	`INSERT INTO asset_facts (asset_id, schema_name, field_path, kind, fact, source, measured_at)
		SELECT a.id, f.schema_name, f.field_path, f.kind, f.fact, f.source, f.measured_at FROM asset_facts f JOIN assets a ON a.id = $2 WHERE f.asset_id = $1 AND f.kind = 'refused' ON CONFLICT DO NOTHING`,
	`DELETE FROM asset_field_annotations WHERE asset_id = $1 AND EXISTS (SELECT 1 FROM assets WHERE id = $2)`,
	`UPDATE removed_rows SET asset_id = $2 WHERE asset_id = $1`,
	marksBecome,
}

// Aliases lists the MRNs an asset used to have.
func (r *PostgresRepository) Aliases(ctx context.Context, assetID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `SELECT alias FROM mrn_aliases WHERE kind = 'asset' AND entity_id = $1 ORDER BY created_at`, assetID)
	if err != nil {
		return nil, fmt.Errorf("listing aliases: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ListContributions returns every writer's contribution to an asset.
func (r *PostgresRepository) ListContributions(ctx context.Context, assetID string) ([]Contribution, error) {
	return listContributions(ctx, r.db, assetID)
}

func listContributions(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, assetID string,
) ([]Contribution, error) {
	rows, err := db.Query(ctx, `
		SELECT asset_id, writer, role, fields, first_seen_at, last_seen_at, COALESCE(changed_at, first_seen_at), past
		FROM asset_contributions WHERE asset_id = $1 ORDER BY writer`, assetID)
	if err != nil {
		return nil, fmt.Errorf("listing contributions: %w", err)
	}
	defer rows.Close()
	var out []Contribution
	for rows.Next() {
		var c Contribution
		var raw []byte
		if err := rows.Scan(&c.AssetID, &c.Writer, &c.Role, &raw, &c.FirstSeen, &c.LastSeenAt, &c.ChangedAt, &c.Past); err != nil {
			return nil, fmt.Errorf("scanning contribution: %w", err)
		}
		if err := json.Unmarshal(raw, &c.Fields); err != nil {
			return nil, fmt.Errorf("decoding contribution: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// An asset's other writers, o, that count less or no more once me, a pipeline that finds the asset now, is there.
const (
	scheduled = `o.writer <> me.writer AND o.role NOT IN ('manual', 'reference') AND me.writer LIKE 'run:%' AND o.writer ~ '^run:.*#schedule:[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'`
	deleted   = `NOT EXISTS (SELECT 1 FROM ingestion_schedules s WHERE s.id::text = regexp_replace(o.writer, '^.*#schedule:', ''))`
	sameName  = `regexp_replace(o.writer, '#[^#]*$', '') = regexp_replace(me.writer, '#[^#]*$', '')`
	// isReplaced is the same pipeline as me, under a name it had before or as it was before it was deleted and made anew. What it said goes.
	isReplaced = scheduled + ` AND (regexp_replace(o.writer, '^.*#schedule:', '') = regexp_replace(me.writer, '^.*#schedule:', '') OR ` + sameName + ` AND ` + deleted + `)`
	// isGone is another pipeline that was deleted while its assets were kept. It comes after every other source of its rank from now on.
	isGone = scheduled + ` AND NOT o.past AND NOT ` + sameName + ` AND ` + deleted
	// isSilent is a source of the same rank that has not looked for the asset for long, though its words changed last.
	isSilent = `o.writer <> me.writer AND NOT o.past AND o.role = me.role AND o.role <> 'manual' AND o.last_seen_at < NOW() - INTERVAL '` + silentAfter + `' AND COALESCE(o.changed_at, o.first_seen_at) > COALESCE(me.changed_at, me.first_seen_at)`
)

// words is a contribution's fields as text without what a source measures: the days its facts were tested, numbers such as a row count, dates and the statistics dbt copies from the warehouse, without its links and what is noted there about people, and without the SQL, which otherSQL compares.
func words(fields string) string {
	days := `regexp_replace((` + fields + ` - 'external_links' - 'tags_off' - 'links_off' - 'terms_off' - 'query' - 'query_language' - 'query_was')::text, ', "` + testDay + `": "[^"]*"|"` + testDay + `": "[^"]*"(, )?', '', 'g')`
	return `regexp_replace(` + days + `, '([^\\]": )(-?[0-9][0-9.eE+-]*|"[0-9]{4}-[0-9]{2}-[0-9]{2}[0-9T:.,+ UTCZ-]*")|("stat_[^"]*": )"[^"]*"', '\1\3_', 'g')`
}

// withoutTakenOff is, in SQL, what a source sends, without the tags and links people took off the asset. Those stay noted in its stored words, was, under tags_off and links_off for as long as it sends them, and the glossary terms under terms_off until a person links them again. saidBefore is whether it sends the same as the last time.
func withoutTakenOff(sent, was, saidBefore string) string {
	list := func(fields, key string) string {
		return `COALESCE(NULLIF(` + fields + `->'` + key + `', 'null'), '[]')`
	}
	links := func(not string) string {
		return `(SELECT COALESCE(jsonb_agg(l ORDER BY i), '[]') FROM jsonb_array_elements(` + list(sent, "external_links") + `) WITH ORDINALITY x(l, i)
				WHERE ` + not + ` ` + list(was, "links_off") + ` @> jsonb_build_array(jsonb_build_object('url', l->'url')))`
	}
	return `(SELECT ` + sent + ` || jsonb_strip_nulls(jsonb_build_object(
			'tags', CASE WHEN cardinality(off.tags) > 0 THEN ` + list(sent, "tags") + ` - off.tags END,
			'tags_off', CASE WHEN cardinality(off.tags) > 0 THEN ` + list(sent, "tags_off") + ` || to_jsonb(off.tags) END,
			'external_links', CASE WHEN ` + was + ` ? 'links_off' THEN ` + links("NOT") + ` END,
			'links_off', CASE WHEN ` + was + ` ? 'links_off' THEN ` + list(sent, "links_off") + ` || ` + links("") + ` END,
			'terms_off', CASE WHEN ` + was + ` ? 'terms_off' THEN ` + list(sent, "terms_off") + ` || (` + was + `->'terms_off') END))
		FROM (SELECT ARRAY(SELECT DISTINCT t FROM jsonb_array_elements_text(` + list(sent, "tags") + `) t
			WHERE ` + list(was, "tags_off") + ` ? t OR ` + saidBefore + ` AND ` + was + ` ? 'tags' AND NOT ` + list(was, "tags") + ` ? t) AS tags) off)`
}

// sqlPart is, in SQL, the text and its language among the fields of a contribution o.
const sqlPart = `jsonb_strip_nulls(jsonb_build_object('query', o.fields->'query', 'query_language', o.fields->'query_language'))`

// shownSQL is, in SQL, the text an asset shows, where a source of the same rank as me has it on record, for a run of me that could not read the SQL and yet takes the lead.
const shownSQL = `COALESCE((SELECT ` + sqlPart + ` FROM asset_contributions o JOIN assets a ON a.id = o.asset_id
	WHERE o.asset_id = me.asset_id AND o.role = me.role AND NOT o.past AND COALESCE(me.fields->>'query', '') <> '' AND o.fields->>'query' = a.query LIMIT 1), '{}')`

// lastSQL is, in SQL, a digest of the SQL in a contribution's fields or, once that is gone, of the last there was, and null when there never was any.
func lastSQL(fields string) string {
	return `(CASE WHEN COALESCE(` + fields + `->>'query', '') = '' THEN ` + fields + `->>'query_was'
		ELSE encode(sha256(convert_to(COALESCE(` + fields + `->>'query_language', '') || E'\n' || (` + fields + `->>'query'), 'UTF8')), 'hex') END)`
}

// otherSQL is, in SQL, whether a source changed an asset's SQL. A change needs a before: SQL that appears means that Marmot has begun to read it, and SQL that goes mostly a lost permission, so neither gives a source the lead. SQL that comes back is compared with what it was.
func otherSQL(was, now string) string {
	return `COALESCE(` + lastSQL(was) + ` <> ` + lastSQL(now) + `, false)`
}

// notedSQL is, in SQL, the note of what a source's SQL was, for fields that have none any more. What people write needs none, as the latest of them counts anyway.
func notedSQL(was, now string) string {
	return `CASE WHEN me.role <> '` + RoleManual + `' AND COALESCE(` + now + `->>'query', '') = '' AND ` + lastSQL(was) + ` IS NOT NULL
		THEN jsonb_build_object('query_was', ` + lastSQL(was) + `) ELSE '{}' END`
}

// UpsertContribution records a writer's latest word on an asset. It locks the asset first, as whatever changes several writers does, so a merge either moves the word or lets it fail with ErrNotFound. A writer that had SQL and has none any more takes it off the asset, unless another one has some.
func (r *PostgresRepository) UpsertContribution(ctx context.Context, c Contribution) error {
	raw, err := json.Marshal(c.Fields)
	if err != nil {
		return fmt.Errorf("encoding contribution: %w", err)
	}
	// What a run that could not read the SQL says is completed with the SQL the writer has on record.
	const said = `(EXCLUDED.fields || CASE WHEN $6 THEN jsonb_strip_nulls(jsonb_build_object('query', me.fields->'query', 'query_language', me.fields->'query_language')) ELSE '{}' END)`
	// now is what goes on record and leads whether it is another word than before, which a new record that replaces one is asked like any other.
	record := func(saidBefore string) (now, leads string) {
		now = withoutTakenOff(said, "me.fields", saidBefore)
		leads = `(` + otherSQL("me.fields", said) + ` OR NOT (` + saidBefore + ` OR ` + words("me.fields") + ` = ` + words(now) + `)
				OR EXISTS (SELECT 1 FROM asset_contributions o WHERE o.asset_id = me.asset_id AND ` + isSilent + `))`
		return now + ` || ` + notedSQL("me.fields", said) + ` || CASE WHEN $6 THEN CASE WHEN ` + leads + ` THEN ` + shownSQL + ` ELSE '{}' END ELSE '{}' END`, leads
	}
	now, leads := record("$5")
	// A new record goes on from the one it replaces, a moment later where that one stays, so that the page shows what it measured. Tags taken off stay noted, as what is handed over comes without them.
	first, firstLeads := record("false")
	first += ` || jsonb_strip_nulls(jsonb_build_object('tags_off', me.fields->'tags_off'))`
	hadSQL := false
	// A connection keeps the plan it made while the table was small, which read every contribution for each asset of a first large import. Planning anew takes longer than the statement, so it is kept from reading whole tables. With || '' it looks up the asset and not the writer, who has a word on every asset of an import.
	b := &pgx.Batch{}
	b.Queue(`SELECT set_config('marmot.seqscan', current_setting('enable_seqscan'), true), set_config('marmot.jit', current_setting('jit'), true), set_config('enable_seqscan', 'off', true), set_config('jit', 'off', true)`)
	b.Queue(`
		WITH held AS (SELECT id FROM assets WHERE id = $1 FOR NO KEY UPDATE),
		me AS (SELECT $2::text AS writer),
		replaced AS (DELETE FROM asset_contributions o USING held, me WHERE o.asset_id = held.id AND `+isReplaced+` RETURNING o.fields, COALESCE(o.changed_at, o.first_seen_at) AS changed_at),
		gone AS (UPDATE asset_contributions o SET past = true FROM held, me WHERE o.asset_id = held.id AND `+isGone+`),
		before AS (SELECT fields FROM asset_contributions WHERE asset_id = $1 AND writer || '' = $2 UNION ALL SELECT fields FROM replaced),
		earlier AS (
			SELECT fields, changed_at FROM replaced
			UNION ALL SELECT fields, COALESCE(changed_at, first_seen_at) + INTERVAL '1 microsecond' FROM asset_contributions WHERE asset_id = $1 AND writer || '' = $7 AND $7 <> $2
			ORDER BY changed_at DESC LIMIT 1
		)
		INSERT INTO asset_contributions AS me (asset_id, writer, role, fields, changed_at)
		SELECT me.asset_id, me.writer, me.role, `+first+`, CASE WHEN me.changed_at IS NULL OR `+firstLeads+` THEN clock_timestamp() ELSE me.changed_at END
		FROM (SELECT held.id AS asset_id, $2::text AS writer, $3::text AS role, COALESCE(earlier.fields, '{}') AS fields, earlier.changed_at, earlier.changed_at AS first_seen_at FROM held LEFT JOIN earlier ON true) me,
			(SELECT $4::jsonb AS fields) excluded
		ON CONFLICT (asset_id, writer) DO UPDATE SET role = EXCLUDED.role, last_seen_at = NOW(), past = false,
			fields = `+now+`,
			changed_at = CASE WHEN `+leads+` THEN clock_timestamp() ELSE COALESCE(me.changed_at, me.first_seen_at) END
		RETURNING EXISTS (SELECT 1 FROM before WHERE COALESCE(fields->>'query', '') <> '')`,
		c.AssetID, c.Writer, c.Role, raw, c.Fields.SaidBefore, c.Fields.SQLUnread, c.Fields.Replaces).QueryRow(func(row pgx.Row) error { return row.Scan(&hadSQL) })
	// The rest of a transaction it is part of goes on as before
	b.Queue(`SELECT set_config('enable_seqscan', current_setting('marmot.seqscan'), true), set_config('jit', current_setting('marmot.jit'), true)`)
	err = r.db.SendBatch(ctx, b).Close()
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("writing contribution: %w", err)
	}
	if !hadSQL || c.Fields.SQLUnread || c.Fields.Query != nil && *c.Fields.Query != "" {
		return nil
	}
	return r.SettleSQL(ctx, c.AssetID)
}

// ContributeTag adds a tag to those people put on an asset in Marmot, in one step so that tags added at once all stay.
func (r *PostgresRepository) ContributeTag(ctx context.Context, assetID, tag string) error {
	added, err := r.db.Exec(ctx, `
		WITH held AS (SELECT id FROM assets WHERE id = $1 FOR NO KEY UPDATE)
		INSERT INTO asset_contributions AS c (asset_id, writer, role, fields)
		SELECT id, $2, $3, jsonb_build_object('tags', jsonb_build_array($4::text)) FROM held
		ON CONFLICT (asset_id, writer) DO UPDATE SET last_seen_at = NOW(),
			fields = c.fields || jsonb_build_object('tags', COALESCE(NULLIF(c.fields->'tags', 'null'), '[]') || (EXCLUDED.fields->'tags'))`,
		assetID, uiWriter, RoleManual, tag)
	if err != nil {
		return fmt.Errorf("writing contribution: %w", err)
	}
	if added.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// WithdrawTag takes a tag out of what every writer says about an asset, in one step so that tags changed at once all count. In a source's words it is noted, so that the source doesn't bring it back.
func (r *PostgresRepository) WithdrawTag(ctx context.Context, assetID, tag string) error {
	err := r.changeWriters(ctx, assetID, `
		UPDATE asset_contributions SET last_seen_at = NOW(), fields = jsonb_set(fields, '{tags}', (fields->'tags') - $2::text)
			|| CASE WHEN role <> 'manual' THEN jsonb_build_object('tags_off', COALESCE(fields->'tags_off', '[]') || jsonb_build_array($2::text)) ELSE '{}' END
		WHERE asset_id = $1 AND fields->'tags' @> jsonb_build_array($2::text)`, assetID, tag)
	if err != nil {
		return fmt.Errorf("writing contribution: %w", err)
	}
	return nil
}

// TakeLinksOff takes the links with these addresses that sources send off an asset, or all of them without any address, and notes them in the sources' words, so that a run doesn't bring them back. A person's list that merely kept such a link loses it as well.
func (r *PostgresRepository) TakeLinksOff(ctx context.Context, assetID string, urls ...string) error {
	if err := r.changeWriters(ctx, assetID, `
		WITH sent AS (
			SELECT l FROM asset_contributions s, jsonb_path_query(jsonb_build_array(s.fields->'external_links', s.fields->'links_off'), '$[*][*]') l WHERE s.asset_id = $1 AND s.role <> 'manual'
		)
		UPDATE asset_contributions c SET fields = c.fields || (
			SELECT jsonb_build_object('external_links', COALESCE(jsonb_agg(l ORDER BY i) FILTER (WHERE NOT goes), '[]'))
				|| CASE WHEN c.role = 'manual' THEN '{}' ELSE jsonb_build_object('links_off', COALESCE(c.fields->'links_off', '[]') || COALESCE(jsonb_agg(l ORDER BY i) FILTER (WHERE goes), '[]')) END
			FROM (SELECT l, i, ($2::text[] IS NULL OR l->>'url' = ANY($2)) AND (c.role <> 'manual' OR l IN (SELECT l FROM sent)) AS goes
				FROM jsonb_array_elements(c.fields->'external_links') WITH ORDINALITY x(l, i)) links)
		WHERE asset_id = $1 AND fields->'external_links' NOT IN ('null', '[]')`, assetID, urls); err != nil {
		return fmt.Errorf("taking links off: %w", err)
	}
	return nil
}

// PutLinksBack gives sources back the links with these addresses that somebody had taken off an asset.
func (r *PostgresRepository) PutLinksBack(ctx context.Context, assetID string, urls []string) error {
	if err := r.changeWriters(ctx, assetID, `
		UPDATE asset_contributions c SET fields = fields || (
			SELECT jsonb_build_object('external_links', COALESCE(NULLIF(c.fields->'external_links', 'null'), '[]') || COALESCE(jsonb_agg(l ORDER BY i) FILTER (WHERE l->>'url' = ANY($2)), '[]'),
				'links_off', COALESCE(jsonb_agg(l ORDER BY i) FILTER (WHERE l->>'url' <> ALL($2)), '[]'))
			FROM jsonb_array_elements(c.fields->'links_off') WITH ORDINALITY x(l, i))
		WHERE asset_id = $1 AND EXISTS (SELECT 1 FROM jsonb_array_elements(c.fields->'links_off') l WHERE l->>'url' = ANY($2))`, assetID, urls); err != nil {
		return fmt.Errorf("putting links back: %w", err)
	}
	return nil
}

// changeWriters runs a statement that changes what several writers say about an asset, one such change at a time: two at once could lock the writers in different orders and wait for each other.
func (r *PostgresRepository) changeWriters(ctx context.Context, assetID, statement string, args ...any) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, assetID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	})
}

// UnownedWriters lists the asset's writers nobody can write as any more: what was there before contributions were kept, and people and service accounts deleted since.
func (r *PostgresRepository) UnownedWriters(ctx context.Context, assetID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT c.writer FROM asset_contributions c
		WHERE c.asset_id = $1 AND (c.writer = 'legacy'
			OR (starts_with(c.writer, 'api:user:') AND NOT EXISTS (
				SELECT 1 FROM users u WHERE c.writer = 'api:user:' || u.id))
			OR (starts_with(c.writer, 'api:service_account:') AND NOT EXISTS (
				SELECT 1 FROM service_accounts s WHERE c.writer = 'api:service_account:' || s.id AND s.deleted_at IS NULL)))`, assetID)
	if err != nil {
		return nil, fmt.Errorf("listing unowned writers: %w", err)
	}
	writers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing unowned writers: %w", err)
	}
	return writers, nil
}

// DropContributedFields takes fields out of what the writers say about an asset. It leaves when they last saw it alone, because the latest of several people wins and nobody wrote anything here.
func (r *PostgresRepository) DropContributedFields(ctx context.Context, assetID string, writers, fields []string) error {
	if err := r.changeWriters(ctx, assetID, `UPDATE asset_contributions SET fields = fields - $3::text[] WHERE asset_id = $1 AND writer = ANY($2)`, assetID, writers, fields); err != nil {
		return fmt.Errorf("dropping contributed fields: %w", err)
	}
	return nil
}

// TouchContribution marks a writer as having seen an asset again without changing what it said, so a run that found nothing new still shows when it last saw the asset. A tag that an earlier release stored twice or empty is left out, and nothing that a person changed comes back. It reports false when the writer has to say it again: when it had said nothing yet, or another whose words stand was deleted, made anew or silent for long.
func (r *PostgresRepository) TouchContribution(ctx context.Context, assetID, writer string) (bool, error) {
	var stands bool
	err := r.db.QueryRow(ctx, `
		WITH mended AS (
			UPDATE assets SET tags = ARRAY(SELECT t FROM unnest(tags) WITH ORDINALITY u(t, i) WHERE t <> '' GROUP BY t ORDER BY min(i))
			WHERE id = $1 AND cardinality(tags) <> (SELECT count(DISTINCT t) FROM unnest(tags) t WHERE t <> '')
		),
		me AS (UPDATE asset_contributions SET last_seen_at = NOW() WHERE asset_id = $1 AND writer = $2 RETURNING *)
		SELECT EXISTS (SELECT 1 FROM me WHERE NOT EXISTS (
			SELECT 1 FROM asset_contributions o WHERE o.asset_id = me.asset_id AND (`+isReplaced+` OR `+isGone+` OR `+isSilent+`)))`, assetID, writer).Scan(&stands)
	if err != nil {
		return false, fmt.Errorf("touching contribution: %w", err)
	}
	return stands, nil
}

// StoreSQL changes the SQL a writer has on record for an asset, and with it the asset's own, in one step and without marking the asset as updated. It reports false when the writer had no contribution yet.
func (r *PostgresRepository) StoreSQL(ctx context.Context, assetID, writer string, query, language *string) (bool, error) {
	found := false
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, assetID); err != nil {
			return err
		}
		now := `jsonb_strip_nulls(jsonb_build_object('query', $3::text, 'query_language', $4::text))`
		tag, err := tx.Exec(ctx, `
			UPDATE asset_contributions me SET last_seen_at = NOW(),
				changed_at = CASE WHEN `+otherSQL("fields", now)+` THEN clock_timestamp() ELSE changed_at END,
				fields = (fields - 'query' - 'query_language' - 'query_was') || `+now+` || `+notedSQL("fields", now)+`
			WHERE asset_id = $1 AND writer = $2`, assetID, writer, query, language)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		found = true
		return settleSQL(ctx, tx, assetID)
	})
	if err != nil {
		return false, fmt.Errorf("storing an asset's SQL: %w", err)
	}
	return found, nil
}

// SettleSQL gives an asset the SQL its writers have on record after one of them took its own off.
func (r *PostgresRepository) SettleSQL(ctx context.Context, assetID string) error {
	if err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, assetID); err != nil {
			return err
		}
		return settleSQL(ctx, tx, assetID)
	}); err != nil {
		return fmt.Errorf("settling an asset's SQL: %w", err)
	}
	return nil
}

// settleSQL gives an asset the SQL its writers have on record, or none when none of them has any. Only what takes SQL off a record may call it, as an asset can have SQL that is on no record: runs used to drop it from there when they could not read it.
func settleSQL(ctx context.Context, tx pgx.Tx, assetID string) error {
	contribs, err := listContributions(ctx, tx, assetID)
	if err != nil {
		return err
	}
	merged := MergeContributions(contribs)
	_, err = tx.Exec(ctx, `
		UPDATE assets SET query = $2, query_language = $3
		WHERE id = $1 AND (query, query_language) IS DISTINCT FROM ($2::text, $3::text)`, assetID, merged.Query, merged.QueryLanguage)
	return err
}

// DigestSQL is what SQLOnRecord gives for a text and its language.
func DigestSQL(query, language *string) string {
	if query == nil || *query == "" {
		return ""
	}
	said := ""
	if language != nil {
		said = *language
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(said+"\n"+*query)))
}

// SQLOnRecord gives a digest of the SQL a writer has on record for each of the assets it contributes to, empty where that has none.
func (r *PostgresRepository) SQLOnRecord(ctx context.Context, assetIDs []string, writer string) (map[string]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT asset_id, CASE WHEN COALESCE(fields->>'query', '') = '' THEN ''
			ELSE encode(sha256(convert_to(COALESCE(fields->>'query_language', '') || E'\n' || (fields->>'query'), 'UTF8')), 'hex') END
		FROM asset_contributions WHERE writer = $1 AND asset_id = ANY($2)`, writer, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading the SQL on record: %w", err)
	}
	out := make(map[string]string, len(assetIDs))
	var id, digest string
	if _, err := pgx.ForEachRow(rows, []any{&id, &digest}, func() error {
		out[id] = digest
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading the SQL on record: %w", err)
	}
	return out, nil
}

// Withdrawal is what a writer's withdrawal does to an asset.
type Withdrawal struct {
	// Withdrawn is set when the writer had described the asset until now.
	Withdrawn bool
	// Alone is set when no writer describes the asset any more, apart from people in Marmot.
	Alone bool
	// Written is set when the asset is alone and people wrote on it in Marmot. It is kept, unless a run or a whole pipeline no longer sends it.
	Written bool
	// Entry is set when such an asset is itself a knowledge entry people stand behind, which no run removes.
	Entry bool
	// PutAway is set when a run removed the asset and its words were put away.
	PutAway bool
}

// Deleted reports whether the asset went with its last writer.
func (w Withdrawal) Deleted() bool { return w.Alone && (!w.Written || w.PutAway) }

// leaves reports whether an asset nobody describes any more goes.
func (w Withdrawal) leaves(remove Removal) bool {
	return w.Alone && (!w.Written || (remove == RemovedByRun || remove == RemovedWithPipeline) && !w.Entry)
}

// uiWriter is the contribution people make through Marmot itself, such as tags added on the asset page, which older versions wrote.
const uiWriter = "ui"

// edits is, in SQL, whether a contribution c is what a person or a service account changed on an asset others describe, such as its tags on the asset page, and isEdit is the same in Go. One who creates an asset through the API states its type and is a writer like any other.
const edits = `(c.writer = '` + uiWriter + `' OR starts_with(c.writer, 'api:') AND COALESCE(c.fields->>'type', '') = '')`

func isEdit(writer string, fields ContributionFields) bool {
	return writer == uiWriter || strings.HasPrefix(writer, "api:") && fields.Type == ""
}

// Edited reports whether a contribution is only what a person changed on an asset others describe.
func (c Contribution) Edited() bool { return isEdit(c.Writer, c.Fields) }

// writtenByPeople is whether an asset holds what people wrote in Marmot: a description, an owner, a glossary term, tags and other edits, markers on its columns, pages, a document that no run sent, a line about it they turned off, that it is not about people, or a knowledge entry about it or that it is itself. Terms that a rule or a pipeline linked, facts nobody confirmed, views, stars and data products are not. A description the same as the source's own was copied from it when the two were split, and the asset page sends the source's tags, $2, along with a person's.
const writtenByPeople = `
	SELECT (a.user_description ~ '\S' AND a.user_description IS DISTINCT FROM a.description) IS TRUE
		OR EXISTS (SELECT 1 FROM asset_owners WHERE asset_id = a.id)
		OR EXISTS (SELECT 1 FROM asset_terms t JOIN glossary_terms g ON g.id = t.glossary_term_id WHERE t.asset_id = a.id AND t.source IN ('user', 'service_account') AND g.deleted_at IS NULL)
		OR EXISTS (SELECT 1 FROM asset_facts WHERE asset_id = a.id AND kind = 'refused')
		OR EXISTS (SELECT 1 FROM asset_contributions c, jsonb_each(c.fields) f WHERE c.asset_id = a.id AND ` + edits + `
			AND CASE f.key WHEN 'tags' THEN NOT f.value <@ $2::jsonb ELSE f.value NOT IN ('null', '[]', '{}', '""') END)
		OR EXISTS (SELECT 1 FROM asset_field_annotations f WHERE f.asset_id = a.id AND (f.pii OR f.certified OR f.description ~ '\S'
			OR EXISTS (SELECT 1 FROM asset_field_terms t JOIN glossary_terms g ON g.id = t.glossary_term_id
				WHERE t.asset_id = f.asset_id AND t.schema_name = f.schema_name AND t.field_path = f.field_path AND g.deleted_at IS NULL)))
		OR EXISTS (SELECT 1 FROM doc_pages WHERE entity_type = 'asset' AND entity_id = a.mrn)
		OR EXISTS (SELECT 1 FROM documentation WHERE mrn = a.mrn AND NOT starts_with(source, 'run:'))
		OR EXISTS (SELECT 1 FROM knowledge_links l JOIN knowledge_entries k ON k.asset_id = l.entry_id WHERE l.target_id = a.id AND k.confirm_by IS NULL)
		OR EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = a.id AND confirm_by IS NULL)
	FROM assets a WHERE a.id = $1`

// errOnlyLooked undoes a withdrawal that was made to see what it leaves.
var errOnlyLooked = errors.New("only looked")

// Withdraw takes a writer's contribution off an asset and reports what that leaves. An asset nobody says anything of any more goes in the same step when remove says so, and is left untouched when it doesn't, so a caller can tell first who follows it. What people wrote on one that a run removes is put away. When it can't tell whether people wrote on the asset, the contribution stays.
func (r *PostgresRepository) Withdraw(ctx context.Context, assetID, writer string, remove Removal) (Withdrawal, error) {
	var w Withdrawal
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		// Writers that withdraw at once see each other, and a person who writes while the asset goes is either seen or told that it is gone.
		lock := "FOR NO KEY UPDATE"
		if remove != NoRemoval {
			lock = "FOR UPDATE"
		}
		locked, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 `+lock, assetID)
		if err != nil {
			return fmt.Errorf("locking asset: %w", err)
		}
		if locked.RowsAffected() == 0 {
			return ErrNotFound
		}
		tags, off, hadSQL := "[]", "{}", false
		err = tx.QueryRow(ctx, `DELETE FROM asset_contributions WHERE asset_id = $1 AND writer = $2 RETURNING COALESCE(NULLIF(fields->'tags', 'null'), '[]')::text, COALESCE(fields->>'query', '') <> '',
			jsonb_strip_nulls(jsonb_build_object('tags_off', fields->'tags_off', 'links_off', fields->'links_off', 'terms_off', fields->'terms_off'))::text`, assetID, writer).Scan(&tags, &hadSQL, &off)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("withdrawing contribution: %w", err)
		}
		w.Withdrawn = err == nil
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM asset_contributions c WHERE c.asset_id = $1 AND NOT `+edits+`)`, assetID).Scan(&w.Alone); err != nil {
			return fmt.Errorf("looking for other contributions: %w", err)
		}
		if !w.Alone {
			if hadSQL {
				return settleSQL(ctx, tx, assetID)
			}
			return nil
		}
		if err := tx.QueryRow(ctx, writtenByPeople, assetID, tags).Scan(&w.Written); err != nil {
			return fmt.Errorf("looking for what people wrote: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = $1 AND confirm_by IS NULL)`, assetID).Scan(&w.Entry); err != nil {
			return fmt.Errorf("looking for what people wrote: %w", err)
		}
		switch {
		case !w.leaves(remove):
			return nil
		case remove == RemovedByRun || w.Written && remove == RemovedWithPipeline:
			mrn, err := noteRemoval(ctx, tx, assetID, writer, off)
			if err != nil {
				return fmt.Errorf("noting what the asset loses: %w", err)
			}
			for _, q := range nameless {
				if _, err := tx.Exec(ctx, q, assetID); err != nil {
					return fmt.Errorf("taking the asset's name out of what stays: %w", err)
				}
			}
			if w.Written {
				err = putAway(ctx, tx, assetID, writer)
			} else {
				_, err = tx.Exec(ctx, `WITH marks AS (DELETE FROM removed_marks WHERE (asset_id = $1 OR of_id = $1 AND asset_id IS NULL) AND NOT `+hasRecord("$1")+`) DELETE FROM removed_rows WHERE asset_id = $1 AND NOT `+hasRecord("$1"), assetID)
			}
			if err != nil {
				return err
			}
			w.PutAway = w.Written
			return deleteAsset(ctx, tx, assetID, mrn)
		case remove != NoRemoval:
			return deleteForGood(ctx, tx, assetID)
		default:
			return errOnlyLooked
		}
	})
	if err != nil && !errors.Is(err, errOnlyLooked) {
		return Withdrawal{}, err
	}
	return w, nil
}

// WrittenByPeople reports whether people wrote on an asset in Marmot.
func (r *PostgresRepository) WrittenByPeople(ctx context.Context, assetID string) (bool, error) {
	var written bool
	if err := r.db.QueryRow(ctx, writtenByPeople, assetID, "[]").Scan(&written); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("looking for what people wrote: %w", err)
	}
	return written, nil
}

// drawnByPeople is true for a lineage edge, e, that no pipeline declared.
const drawnByPeople = `e.origin = 'declared' AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.pipeline_name = e.declared_by)`

// KeptByPeople reports whether people wrote on an asset, took a tag, link or term off it, follow it, drew lineage to or from it or put it in a data product themselves.
func (r *PostgresRepository) KeptByPeople(ctx context.Context, assetID string) (bool, error) {
	kept, err := r.WrittenByPeople(ctx, assetID)
	if err != nil || kept {
		return kept, err
	}
	err = r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM asset_subscriptions WHERE asset_id = $1) OR EXISTS (SELECT 1 FROM data_product_memberships WHERE asset_id = $1 AND source = 'manual')
		OR EXISTS (SELECT 1 FROM asset_contributions WHERE asset_id = $1 AND (fields->'tags_off' <> '[]' OR fields->'links_off' <> '[]' OR fields->'terms_off' <> '[]'))
		OR EXISTS (SELECT 1 FROM lineage_edges e JOIN assets a ON a.mrn IN (e.source_mrn, e.target_mrn) WHERE a.id = $1 AND `+drawnByPeople+`)`, assetID).Scan(&kept)
	if err != nil {
		return false, fmt.Errorf("looking for who follows the asset: %w", err)
	}
	return kept, nil
}

// AssetIDsByWriter lists the assets a writer contributes to. A writer ending in * matches every writer with that prefix.
func (r *PostgresRepository) AssetIDsByWriter(ctx context.Context, writer string) ([]string, error) {
	q := `SELECT DISTINCT asset_id FROM asset_contributions WHERE writer = $1`
	arg := writer
	if strings.HasSuffix(writer, "*") {
		q = `SELECT DISTINCT asset_id FROM asset_contributions WHERE starts_with(writer, $1)`
		arg = strings.TrimSuffix(writer, "*")
	}
	rows, err := r.db.Query(ctx, q, arg)
	if err != nil {
		return nil, fmt.Errorf("listing assets by writer: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// WritersFor lists which writers contribute to an asset, best-ranked first.
func (r *PostgresRepository) WritersFor(ctx context.Context, assetID string) ([]string, error) {
	contribs, err := r.ListContributions(ctx, assetID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(contribs, func(i, j int) bool { return roleRank[contribs[i].Role] < roleRank[contribs[j].Role] })
	out := make([]string, 0, len(contribs))
	for _, c := range contribs {
		out = append(out, c.Writer)
	}
	return out, nil
}

// UpsertZoneBindings records which zone each host belongs to. A discovered binding never overrides one an admin pinned.
func (r *PostgresRepository) UpsertZoneBindings(ctx context.Context, bindings []ZoneBinding, origin string) error {
	for _, b := range bindings {
		provider := strings.ReplaceAll(sanitizeMRNSegment(b.Provider), "@", "-")
		host := strings.ToLower(strings.TrimSpace(b.Host))
		if provider == "" || host == "" {
			continue
		}
		zone := sanitizeMRNSegment(b.Zone)
		_, err := r.db.Exec(ctx, `
			INSERT INTO zone_bindings (provider, host, zone, origin) VALUES ($1, $2, $3, $4)
			ON CONFLICT (provider, host) DO UPDATE SET zone = EXCLUDED.zone, origin = EXCLUDED.origin, bound_by = '', updated_at = NOW()
			WHERE zone_bindings.origin = 'discovered' OR EXCLUDED.origin = 'manual'`,
			provider, host, zone, origin)
		if err != nil {
			return fmt.Errorf("writing zone binding: %w", err)
		}
	}
	return nil
}

// UpsertOwnedZoneBindings records the bindings a community plugin reported, each only where the host has no binding yet or the one it has was made by the same plugin. It returns the bindings it left alone because someone else made them: an admin, a core plugin or another community plugin.
func (r *PostgresRepository) UpsertOwnedZoneBindings(ctx context.Context, bindings []ZoneBinding, boundBy string) ([]ZoneBinding, error) {
	var refused []ZoneBinding
	for _, b := range bindings {
		provider := strings.ReplaceAll(sanitizeMRNSegment(b.Provider), "@", "-")
		host := strings.ToLower(strings.TrimSpace(b.Host))
		if provider == "" || host == "" {
			continue
		}
		zone := sanitizeMRNSegment(b.Zone)
		tag, err := r.db.Exec(ctx, `
			INSERT INTO zone_bindings (provider, host, zone, origin, bound_by) VALUES ($1, $2, $3, 'discovered', $4)
			ON CONFLICT (provider, host) DO UPDATE SET zone = EXCLUDED.zone, updated_at = NOW()
			WHERE zone_bindings.origin = 'discovered' AND zone_bindings.bound_by = EXCLUDED.bound_by`,
			provider, host, zone, boundBy)
		if err != nil {
			return nil, fmt.Errorf("writing zone binding: %w", err)
		}
		if tag.RowsAffected() == 0 {
			refused = append(refused, b)
		}
	}
	return refused, nil
}

// ListZoneBindings returns every binding.
func (r *PostgresRepository) ListZoneBindings(ctx context.Context) ([]ZoneBinding, error) {
	rows, err := r.db.Query(ctx, `SELECT provider, host, zone, origin, updated_at FROM zone_bindings ORDER BY provider, host`)
	if err != nil {
		return nil, fmt.Errorf("listing zone bindings: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ZoneBinding, error) {
		var b ZoneBinding
		err := row.Scan(&b.Provider, &b.Host, &b.Zone, &b.Origin, &b.UpdatedAt)
		return b, err
	})
}

// DeleteZoneBinding removes one binding.
func (r *PostgresRepository) DeleteZoneBinding(ctx context.Context, provider, host string) error {
	tag, err := r.db.Exec(ctx, `DELETE FROM zone_bindings WHERE provider = $1 AND host = $2`, provider, strings.ToLower(host))
	if err != nil {
		return fmt.Errorf("deleting zone binding: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func sanitizeMRNSegment(s string) string {
	m := mrn.Asset("x", s, "x")
	return m.Provider
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE 23505")
}

// --- service ---

// ResolveMRN resolves one incoming MRN; see PostgresRepository.ResolveMRNs.
func (s *service) ResolveMRN(ctx context.Context, m string) (string, error) {
	out, err := s.ResolveMRNs(ctx, []string{m})
	if err != nil {
		return "", err
	}
	return out[0], nil
}

// ResolveMRNs resolves incoming MRNs. A string that is not an MRN at all comes back unchanged, which matches nothing.
func (s *service) ResolveMRNs(ctx context.Context, mrns []string) ([]string, error) {
	return s.repo.ResolveMRNs(ctx, mrns)
}

// MoveMRN moves an asset to a new MRN, keeping its id; reason is recorded on the alias left behind.
func (s *service) MoveMRN(ctx context.Context, assetID, newMRN, reason string) error {
	canonical, err := CanonicalMRN(newMRN)
	if err != nil {
		return err
	}
	if err := s.repo.MoveMRN(ctx, assetID, canonical, reason); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		if errors.Is(err, ErrConflict) {
			return ErrAlreadyExists
		}
		return err
	}
	s.searchChanged(ctx, assetID)
	return nil
}

// AddAlias makes an asset answer to another MRN as well; see PostgresRepository.AddAlias.
func (s *service) AddAlias(ctx context.Context, assetID, alias, reason string) error {
	canonical, err := CanonicalMRN(alias)
	if err != nil {
		return err
	}
	if err := s.repo.AddAlias(ctx, assetID, canonical, reason); err != nil {
		if errors.Is(err, ErrConflict) {
			return ErrAlreadyExists
		}
		return err
	}
	return nil
}

// Merge folds loser into winner and recomputes the winner from the contributions it now holds.
func (s *service) Merge(ctx context.Context, loserID, winnerID string) (*Asset, error) {
	if loserID == winnerID {
		return nil, fmt.Errorf("%w: an asset cannot be merged into itself", ErrInvalidInput)
	}
	if unconfirmed, err := s.repo.AnyUnconfirmed(ctx, loserID, winnerID); err != nil {
		return nil, err
	} else if unconfirmed {
		return nil, fmt.Errorf("%w: a fact nobody has confirmed cannot be merged", ErrInvalidInput)
	}
	if err := s.repo.MergeAssets(ctx, loserID, winnerID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrAssetNotFound
		}
		return nil, err
	}
	s.searchDeleted(ctx, loserID)
	merged, err := s.recompute(ctx, winnerID, true)
	// The description that came over is no change the recomputing sees.
	s.searchChanged(ctx, winnerID)
	return merged, err
}

// GetByExactMRNs looks assets up by the MRN they have now, without following aliases, keyed by canonical MRN. An asset that has moved away from an MRN has already been claimed by whoever moved it, so a caller looking for an asset to take over must not find it through its old MRN.
func (s *service) GetByExactMRNs(ctx context.Context, mrns []string) (map[string]*Asset, error) {
	canonical := make([]string, 0, len(mrns))
	for _, m := range mrns {
		if c, err := CanonicalMRN(m); err == nil {
			canonical = append(canonical, c)
		}
	}
	assets, err := s.repo.GetByMRNs(ctx, canonical)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*Asset, len(assets))
	for _, a := range assets {
		if a.MRN != nil {
			out[*a.MRN] = a
		}
	}
	return out, nil
}

// Aliases lists the MRNs an asset used to have.
func (s *service) Aliases(ctx context.Context, assetID string) ([]string, error) {
	return s.repo.Aliases(ctx, assetID)
}

// Contributions lists who says what about an asset.
func (s *service) Contributions(ctx context.Context, assetID string) ([]Contribution, error) {
	return s.repo.ListContributions(ctx, assetID)
}

// UnownedWriters lists the asset's writers nobody can write as any more.
func (s *service) UnownedWriters(ctx context.Context, assetID string) ([]string, error) {
	return s.repo.UnownedWriters(ctx, assetID)
}

// DropContributedFields takes fields out of what the writers say about an asset; the asset itself follows at the next Contribute.
func (s *service) DropContributedFields(ctx context.Context, assetID string, writers, fields []string) error {
	return s.repo.DropContributedFields(ctx, assetID, writers, fields)
}

// TakeLinksOff takes the links with these addresses that sources send, or all of them without any address, off an asset for as long as they send them; the asset itself follows at the next Contribute.
func (s *service) TakeLinksOff(ctx context.Context, assetID string, urls ...string) error {
	return s.repo.TakeLinksOff(ctx, assetID, urls...)
}

// PutLinksBack undoes TakeLinksOff for the links with these addresses.
func (s *service) PutLinksBack(ctx context.Context, assetID string, urls []string) error {
	return s.repo.PutLinksBack(ctx, assetID, urls)
}

// Contribute records a writer's word on an asset and rewrites the asset from every contribution it has.
func (s *service) Contribute(ctx context.Context, assetID, writer, role string, fields ContributionFields, skipNotification bool) (*Asset, error) {
	if _, ok := roleRank[role]; !ok {
		return nil, fmt.Errorf("%w: unknown role %q", ErrInvalidInput, role)
	}
	// A writer's stored fields are sent back with each change, such as a tag added on the asset page, so links saved before they were checked are left out here rather than refusing the change; the API refuses the links a request itself carries.
	fields.ExternalLinks = dropNonWebLinks(fields.ExternalLinks, writer, assetID)
	fields.Tags = taglist.Clean(fields.Tags)
	var gone []string
	if isEdit(writer, fields) {
		var err error
		if fields.Tags, gone, err = s.ownTags(ctx, assetID, writer, fields.Tags); err != nil {
			return nil, err
		}
	}
	said := Contribution{AssetID: assetID, Writer: writer, Role: role, Fields: fields}
	a, err := s.recomputeAfter(ctx, assetID, skipNotification, func(repo Repository) (*string, error) {
		before, err := repo.ListContributions(ctx, assetID)
		if err != nil {
			return nil, err
		}
		if err := repo.UpsertContribution(ctx, said); err != nil {
			return nil, err
		}
		if !leavesOutOnlyWhatIsGone(writer) {
			return nil, nil
		}
		return MergeContributions(before).Description, nil
	}, gone...)
	if err != nil && !errors.Is(err, ErrAssetNotFound) && !isEdit(writer, fields) {
		// A source that is new to the asset goes on record all the same, or the asset could be taken for one that no source knows. One that is on record says it again with its next run, which has to see what it said before.
		contribs, recordErr := s.repo.ListContributions(ctx, assetID)
		if recordErr == nil && !slices.ContainsFunc(contribs, func(c Contribution) bool { return c.Writer == writer }) {
			recordErr = s.repo.UpsertContribution(ctx, said)
		}
		if recordErr != nil {
			return nil, errors.Join(err, recordErr)
		}
	}
	return a, err
}

// ownTags tells the tags a person put on an asset from those it had already, which the asset page sends along, and says which of their own they took off.
func (s *service) ownTags(ctx context.Context, assetID, writer string, sent []string) (own, gone []string, err error) {
	a, err := s.Get(ctx, assetID)
	if err != nil {
		return nil, nil, err
	}
	contribs, err := s.repo.ListContributions(ctx, assetID)
	if err != nil {
		return nil, nil, err
	}
	var before []string
	for _, c := range contribs {
		if c.Writer == writer {
			before = c.Fields.Tags
		}
	}
	own = slices.DeleteFunc(slices.Clone(sent), func(tag string) bool { return slices.Contains(a.Tags, tag) && !slices.Contains(before, tag) })
	gone = slices.DeleteFunc(slices.Clone(before), func(tag string) bool { return slices.Contains(sent, tag) })
	return own, gone, nil
}

// TouchContribution notes that a writer saw an asset again unchanged. It reports false when the writer has to say it again.
func (s *service) TouchContribution(ctx context.Context, assetID, writer string) (bool, error) {
	return s.repo.TouchContribution(ctx, assetID, writer)
}

// StoreSQL changes the SQL a writer has on record for an asset without telling anybody, for SQL the source had all along and the catalog did not. It reports false when the writer had no contribution yet.
func (s *service) StoreSQL(ctx context.Context, assetID, writer string, query, language *string) (bool, error) {
	return s.repo.StoreSQL(ctx, assetID, writer, query, language)
}

// SQLOnRecord gives the DigestSQL of the SQL a writer has on record for each of the assets it contributes to.
func (s *service) SQLOnRecord(ctx context.Context, assetIDs []string, writer string) (map[string]string, error) {
	return s.repo.SQLOnRecord(ctx, assetIDs, writer)
}

// Withdraw removes a writer's contribution. An asset nobody contributes to any more is deleted, unless people wrote on it: then it stays as its last writer left it. Otherwise it is rewritten from what is left.
func (s *service) Withdraw(ctx context.Context, assetID, writer string) (Withdrawal, error) {
	return s.withdraw(ctx, assetID, writer, RemovedForGood)
}

// WithdrawByRun is Withdraw for a run that no longer finds the asset. It goes whether or not people wrote on it. One nobody wrote on comes back as it was when a run finds it again within 90 days, and what people wrote waits for as long as it takes.
func (s *service) WithdrawByRun(ctx context.Context, assetID, writer string) (Withdrawal, error) {
	return s.withdraw(ctx, assetID, writer, RemovedByRun)
}

// WithdrawPipeline is Withdraw for a pipeline that is deleted with everything it sent. What people wrote on an asset is put away with it, as when a run no longer finds it.
func (s *service) WithdrawPipeline(ctx context.Context, assetID, writer string) (Withdrawal, error) {
	return s.withdraw(ctx, assetID, writer, RemovedWithPipeline)
}

func (s *service) withdraw(ctx context.Context, assetID, writer string, remove Removal) (Withdrawal, error) {
	var left Withdrawal
	successor := false
	_, err := s.recomputeAfter(ctx, assetID, true, func(repo Repository) (*string, error) {
		before, err := repo.ListContributions(ctx, assetID)
		if err != nil {
			return nil, err
		}
		successor = handsOver(before, writer)
		if left, err = repo.Withdraw(ctx, assetID, writer, NoRemoval); err != nil {
			return nil, err
		}
		if left.Alone {
			return nil, errOnlyLooked
		}
		if (remove == RemovedByRun || remove == RemovedWithPipeline) && left.Withdrawn {
			if err := repo.NoteWriter(ctx, assetID, writer); err != nil {
				return nil, err
			}
		}
		if successor && !leavesOutOnlyWhatIsGone(writer) {
			return nil, nil
		}
		return MergeContributions(before).Description, nil
	})
	switch {
	case errors.Is(err, ErrAssetNotFound):
		return Withdrawal{Alone: true}, nil
	case err != nil && !errors.Is(err, errOnlyLooked):
		// Only the run that hands the asset over withdraws the earlier owner, so that happens all the same, or the asset could never go. Any other source is withdrawn again by the next run, which has to see what it said before.
		if !successor {
			return left, err
		}
		if _, withdrawErr := s.repo.Withdraw(ctx, assetID, writer, NoRemoval); withdrawErr != nil {
			return left, errors.Join(err, withdrawErr)
		}
		return left, err
	case err == nil:
		return left, nil
	}
	err = nil
	if !left.leaves(remove) {
		// People wrote on it, so it stays as this writer leaves it, unless they take that back meanwhile.
		left, err = s.repo.Withdraw(ctx, assetID, writer, NoRemoval)
	}
	if err == nil && left.leaves(remove) {
		left, err = s.withdrawLast(ctx, assetID, writer, remove, left.Written)
	}
	if errors.Is(err, ErrNotFound) {
		return Withdrawal{Alone: true}, nil
	}
	if err != nil || left.Alone {
		return left, err
	}
	// Somebody else wrote to it meanwhile.
	_, err = s.recompute(ctx, assetID, true)
	return left, err
}

// handsOver reports whether the same source writes to the asset for another owner as well, who takes over from the writer.
func handsOver(contribs []Contribution, writer string) bool {
	is := ParseWriter(writer)
	return is.Kind == "pipeline" && slices.ContainsFunc(contribs, func(c Contribution) bool {
		other := ParseWriter(c.Writer)
		return c.Writer != writer && other.Kind == is.Kind && other.Pipeline == is.Pipeline && other.Source == is.Source
	})
}

// withdrawLast deletes an asset with its last writer's contribution, unless someone has written on it since that was found. Of one that goes quietly nobody is told by name, as the source may have closed it to them.
func (s *service) withdrawLast(ctx context.Context, assetID, writer string, remove Removal, quietly bool) (Withdrawal, error) {
	a, err := s.repo.Get(ctx, assetID)
	if errors.Is(err, ErrNotFound) {
		return Withdrawal{Alone: true}, nil
	}
	if err != nil {
		return Withdrawal{}, fmt.Errorf("fetching asset before deletion: %w", err)
	}
	// Who follows the asset goes with it, so they are told first.
	if s.notificationObserver != nil && !quietly {
		telling(a.ID, func() { s.notificationObserver.OnAssetDeleted(ctx, a) })
	}
	left, err := s.repo.Withdraw(ctx, assetID, writer, remove)
	if errors.Is(err, ErrNotFound) {
		return Withdrawal{Alone: true}, nil
	}
	if err != nil || !left.Deleted() {
		return left, err
	}
	s.dropMemberships(ctx, assetID)
	s.deleted(ctx, a, quietly || left.PutAway)
	return left, nil
}

// WrittenByPeople reports whether people wrote on an asset in Marmot.
func (s *service) WrittenByPeople(ctx context.Context, assetID string) (bool, error) {
	return s.repo.WrittenByPeople(ctx, assetID)
}

// KeptByPeople reports whether people wrote on an asset, took a tag, link or term off it, follow it, drew lineage to or from it or put it in a data product themselves.
func (s *service) KeptByPeople(ctx context.Context, assetID string) (bool, error) {
	return s.repo.KeptByPeople(ctx, assetID)
}

// AssetIDsByWriter lists the assets a writer contributes to; a trailing * matches a writer prefix.
func (s *service) AssetIDsByWriter(ctx context.Context, writer string) ([]string, error) {
	return s.repo.AssetIDsByWriter(ctx, writer)
}

// UpsertZoneBindings records hosts plugins reported (origin discovered) or an admin pinned (origin manual).
func (s *service) UpsertZoneBindings(ctx context.Context, bindings []ZoneBinding, origin string) error {
	if origin != "discovered" && origin != "manual" {
		return fmt.Errorf("%w: origin must be discovered or manual", ErrInvalidInput)
	}
	return s.repo.UpsertZoneBindings(ctx, bindings, origin)
}

// UpsertOwnedZoneBindings records the hosts a community plugin reported, leaving alone and returning every binding somebody else made.
func (s *service) UpsertOwnedZoneBindings(ctx context.Context, bindings []ZoneBinding, boundBy string) ([]ZoneBinding, error) {
	if boundBy == "" {
		return nil, fmt.Errorf("%w: a plugin's bindings need the plugin's ID", ErrInvalidInput)
	}
	return s.repo.UpsertOwnedZoneBindings(ctx, bindings, boundBy)
}

// ListZoneBindings returns every host binding.
func (s *service) ListZoneBindings(ctx context.Context) ([]ZoneBinding, error) {
	return s.repo.ListZoneBindings(ctx)
}

// DeleteZoneBinding removes a host binding.
func (s *service) DeleteZoneBinding(ctx context.Context, provider, host string) error {
	if err := s.repo.DeleteZoneBinding(ctx, provider, host); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return err
	}
	return nil
}

// recompute rewrites an asset's writer-owned fields from its contributions. Fields people edit in Marmot itself, such as the user description, are not writer-owned and are left alone. The contributions are read and the asset written while it is held, so whoever writes last has seen what everyone said.
func (s *service) recompute(ctx context.Context, assetID string, skipNotification bool, gone ...string) (*Asset, error) {
	return s.recomputeAfter(ctx, assetID, skipNotification, func(Repository) (*string, error) { return nil, nil }, gone...)
}

// recomputeAfter changes what a writer says about an asset and rewrites the asset from it in one step. Were the asset let go in between, another writer would store the change as its own and nobody would be told of this one. change returns the description that goes when no writer gives one any more.
func (s *service) recomputeAfter(ctx context.Context, assetID string, skipNotification bool, change func(Repository) (*string, error), gone ...string) (*Asset, error) {
	return s.updateHeld(ctx, assetID, func(repo Repository, now *Asset) (UpdateInput, error) {
		described, err := change(repo)
		if err != nil {
			return UpdateInput{}, err
		}
		// The change may have taken SQL off the asset itself, which is no news here.
		changed, err := repo.Get(ctx, assetID)
		if err != nil {
			return UpdateInput{}, fmt.Errorf("getting asset: %w", err)
		}
		*now = *changed
		contribs, err := repo.ListContributions(ctx, assetID)
		if err != nil {
			return UpdateInput{}, err
		}
		input, err := fromContributions(ctx, repo, now, contribs, gone)
		input.SkipNotification, input.contributed = skipNotification, true
		if slices.ContainsFunc(contribs, func(c Contribution) bool { return !c.Edited() }) {
			input.described = described
		}
		return input, err
	})
}

// fromContributions is the update that makes an asset what its writers say.
func fromContributions(ctx context.Context, repo Repository, now *Asset, contribs []Contribution, gone []string) (UpdateInput, error) {
	if !slices.ContainsFunc(contribs, func(c Contribution) bool { return !c.Edited() }) {
		return fromEdits(now, contribs, gone), nil
	}
	merged := MergeContributions(contribs)
	// An asset is a stub while only systems that merely mention it, such as OpenLineage events, say anything about it. Once its own system or a person writes to it, it is a real asset and shows up in search.
	stub := true
	for _, c := range contribs {
		if c.Role != RoleReference {
			stub = false
			break
		}
	}
	input := UpdateInput{
		IsStub:        &stub,
		Name:          merged.Name,
		Type:          merged.Type,
		Providers:     merged.Providers,
		Description:   merged.Description,
		Metadata:      merged.Metadata,
		Schema:        merged.Schema,
		Tags:          merged.Tags,
		ExternalLinks: merged.ExternalLinks,
		Query:         merged.Query,
		QueryLanguage: merged.QueryLanguage,
	}
	// A real asset people wrote on stays in search when only a mention is left of it.
	if stub {
		written, err := repo.WrittenByPeople(ctx, now.ID)
		if err != nil {
			return input, err
		}
		if written {
			input.IsStub = nil
		}
	}
	return input, nil
}

// fromEdits puts people's edits on an asset no source describes any more, which otherwise stays as the last one left it, without the tags they took off.
func fromEdits(a *Asset, edits []Contribution, gone []string) UpdateInput {
	merged := MergeContributions(edits)
	stub := a.IsStub && len(edits) == 0
	input := UpdateInput{
		IsStub: &stub, Name: merged.Name, Description: merged.Description, Schema: merged.Schema, ExternalLinks: merged.ExternalLinks,
		Query: merged.Query, QueryLanguage: merged.QueryLanguage,
	}
	if len(merged.Providers) > 0 {
		input.Providers = merged.Providers
	}
	if len(merged.Metadata) > 0 {
		input.Metadata = maps.Clone(a.Metadata)
		maps.Copy(input.Metadata, merged.Metadata)
	}
	tags := slices.DeleteFunc(slices.Clone(a.Tags), func(tag string) bool { return slices.Contains(gone, tag) })
	for _, tag := range merged.Tags {
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	if !slices.Equal(tags, a.Tags) {
		input.Tags = tags
	}
	return input
}
