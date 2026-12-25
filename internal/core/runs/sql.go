package runs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
)

// sqlNote stands third in the checkpoint of an asset whose SQL the run, or one before it, read and stored. A checkpoint from before runs did so has no such note, and what the first run after that finds is not told of.
const sqlNote = "sql"

func sourceFieldsOf(assetHash string, sqlNoted bool) []string {
	if !sqlNoted {
		return []string{assetHash}
	}
	return []string{assetHash, "", sqlNote}
}

func notedSQL(cp *plugin.RunCheckpoint) bool {
	return cp != nil && len(cp.SourceFields) > 2 && cp.SourceFields[2] == sqlNote
}

func hasText(s *string) bool { return s != nil && *s != "" }

// sqlNotRead tells for each asset whether the run could not read its SQL, which is not the same as the asset having none. Plugins send a view they could not read the SQL of like any other, so it shows only in the asset's surroundings: none of the assets of its type in the same database, or in the whole run when nothing holds it, came with SQL.
func (s *service) sqlNotRead(ctx context.Context, assets []CreateAssetInput, identities []assetIdentity, lineage []LineageInput) ([]bool, error) {
	type place struct{ holder, assetType string }
	holders := map[string][]string{}
	var ends []string
	for _, l := range lineage {
		if strings.EqualFold(l.Type, containsEdge) {
			ends = append(ends, l.Source, l.Target)
		}
	}
	// The assets go by the MRNs they have today, which may not be those the plugin sent
	ends, err := s.assetService.ResolveMRNs(ctx, ends)
	if err != nil {
		return nil, fmt.Errorf("resolving lineage MRNs: %w", err)
	}
	for i := 0; i < len(ends); i += 2 {
		holders[ends[i+1]] = append(holders[ends[i+1]], ends[i])
	}
	placesOf := func(i int) []place {
		in := holders[identities[i].mrn]
		if len(in) == 0 {
			in = []string{""}
		}
		places := make([]place, len(in))
		for j, h := range in {
			places[j] = place{h, assets[i].Type}
		}
		return places
	}
	read := map[place]bool{}
	for i := range assets {
		if hasText(assets[i].Query) {
			for _, p := range placesOf(i) {
				read[p] = true
			}
		}
	}
	unread := make([]bool, len(assets))
	for i := range assets {
		unread[i] = !hasText(assets[i].Query) && !slices.ContainsFunc(placesOf(i), func(p place) bool { return read[p] })
	}
	return unread, nil
}

// sqlOfRun is what placing the SQL of one asset needs to know. fields and status are changed where the SQL asks for it.
type sqlOfRun struct {
	asset              *asset.Asset
	writer             string
	fields             *asset.ContributionFields
	status             *string
	unread, inBaseline bool
	// noted is set when the last run stored the asset's SQL.
	noted    bool
	onRecord map[string]string
}

type sqlText struct{ query, language *string }

// placeSQL stores what a run says of an asset's SQL as far as that must not be told of, before the rest is written. Only a change from one text on record to another counts as an update. SQL that appears or goes, or that runs did not store before an upgrade, comes without a word, so the first run after that does not report every asset with SQL. What it returns is to be stored once the rest is.
func (s *service) placeSQL(ctx context.Context, r sqlOfRun) (*sqlText, error) {
	if r.asset == nil || *r.status != StatusUpdated && *r.status != StatusUnchanged {
		return nil, nil
	}
	record, recorded := r.onRecord[r.asset.ID]
	if !recorded && r.inBaseline && r.fields.Replaces == "" {
		if err := s.findEarlier(ctx, r); err != nil {
			return nil, err
		}
	}
	if r.unread {
		// The asset keeps its SQL by itself, but a contribution written without it would drop it from the record.
		r.fields.SQLUnread = true
		if recorded || !hasText(r.asset.Query) {
			return nil, nil
		}
		return nil, s.keepSQL(ctx, r)
	}
	if !r.inBaseline && !recorded {
		return nil, nil
	}
	sent, shown := asset.DigestSQL(r.fields.Query, r.fields.QueryLanguage), asset.DigestSQL(r.asset.Query, r.asset.QueryLanguage)
	if recorded {
		switch {
		case r.noted && record != "" && sent != "" && record != sent:
			*r.status = StatusUpdated
		case record == "" && sent != "":
			// Were it stored first, what else the run changed could bring it to the page, and that is told of.
			later := &sqlText{r.fields.Query, r.fields.QueryLanguage}
			r.fields.Query, r.fields.QueryLanguage = nil, nil
			return later, nil
		case record != sent, shown != sent:
			// What the asset shows beside the same record is another writer's, or was left there by an earlier release or a write that failed.
			if record == sent {
				if settled, err := s.showsBetter(ctx, r); err != nil || settled {
					return nil, err
				}
			}
			_, err := s.assetService.StoreSQL(ctx, r.asset.ID, r.writer, r.fields.Query, r.fields.QueryLanguage)
			return nil, err
		}
		return nil, nil
	}
	if sent == shown {
		return nil, nil
	}
	if r.fields.Replaces != "" && sent != "" {
		theirs, err := s.assetService.SQLOnRecord(ctx, []string{r.asset.ID}, r.fields.Replaces)
		if err != nil {
			return nil, err
		}
		before, said := theirs[r.asset.ID]
		switch {
		case said && before == sent:
			return nil, nil
		case said && before == "":
			later := &sqlText{r.fields.Query, r.fields.QueryLanguage}
			r.fields.Query, r.fields.QueryLanguage = nil, nil
			return later, nil
		case said && r.noted:
			*r.status = StatusUpdated
			return nil, nil
		}
	}
	later := &sqlText{r.fields.Query, r.fields.QueryLanguage}
	if sent == "" {
		return later, nil
	}
	// This writer has nothing on record yet, so it first repeats the SQL the asset has, which is no change to tell of.
	r.fields.Query, r.fields.QueryLanguage = r.asset.Query, r.asset.QueryLanguage
	return later, nil
}

// showsBetter reports whether an asset shows the SQL of a writer that goes before this one, by rank or because its words changed later, which storing this one's again would not change.
func (s *service) showsBetter(ctx context.Context, r sqlOfRun) (bool, error) {
	contributions, err := s.assetService.Contributions(ctx, r.asset.ID)
	if err != nil {
		return false, err
	}
	merged := asset.MergeContributions(contributions)
	return merged.Query != nil && asset.DigestSQL(merged.Query, merged.QueryLanguage) == asset.DigestSQL(r.asset.Query, r.asset.QueryLanguage), nil
}

// findEarlier names the owner under whom the same pipeline described an asset last, for one that comes back to a name or a zone it had before.
func (s *service) findEarlier(ctx context.Context, r sqlOfRun) error {
	contributions, err := s.assetService.Contributions(ctx, r.asset.ID)
	if err != nil {
		return err
	}
	var last time.Time
	for _, c := range contributions {
		if c.ChangedAt.After(last) && isSamePipeline(r.writer, c.Writer) {
			r.fields.Replaces, last = c.Writer, c.ChangedAt
		}
	}
	return nil
}

// isSamePipeline reports whether two writers are one pipeline under two owners: a schedule under any name, or a person's or nobody's under the same name, whatever the zone.
func isSamePipeline(a, b string) bool {
	split := func(writer string) (name, owner string) {
		i := strings.LastIndex(writer, "#")
		if i < 0 {
			return writer, ""
		}
		owner, _, _ = strings.Cut(writer[i+1:], "/")
		return writer[:i], owner
	}
	name, owner := split(a)
	other, theirs := split(b)
	if strings.HasPrefix(owner, "schedule:") && owner == theirs {
		return true
	}
	return name == other && (owner == theirs || theirs == "")
}

// keepSQL has a writer that says something of an asset for the first time, and could not read its SQL, repeat what the one it takes over from has on record. Where another writer of the same standing has read a newer text, which the asset shows, it repeats that.
func (s *service) keepSQL(ctx context.Context, r sqlOfRun) error {
	contributions, err := s.assetService.Contributions(ctx, r.asset.ID)
	if err != nil {
		return err
	}
	var own *asset.Contribution
	for i, c := range contributions {
		if hasText(c.Fields.Query) && c.Writer == r.fields.Replaces {
			own = &contributions[i]
		}
	}
	if own == nil {
		return nil
	}
	kept := own.Fields
	for _, c := range contributions {
		if c.Role == own.Role && hasText(c.Fields.Query) && *c.Fields.Query == *r.asset.Query {
			kept = c.Fields
		}
	}
	r.fields.Query, r.fields.QueryLanguage = kept.Query, kept.QueryLanguage
	return nil
}
