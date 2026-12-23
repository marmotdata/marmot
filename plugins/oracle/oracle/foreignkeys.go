package oracle

import (
	"context"
	"fmt"
	"maps"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// maxForeignKeys bounds the foreign keys one table's metadata lists.
const maxForeignKeys = 50

// tableKey is one entry of a table's foreign_keys metadata, in the shape every plugin that reads foreign keys uses. ReferencedColumns pair with Columns by position.
type tableKey struct {
	Name              string   `json:"name"`
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
}

// tableKeys is the foreign keys of each table, by the table's MRN.
type tableKeys map[string][]tableKey

// attach lists each table's keys in its metadata, and how many there are when that is more than it lists.
func (k tableKeys) attach(assets []pluginsdk.Asset) {
	for _, a := range assets {
		own := k[*a.MRN]
		if len(own) == 0 {
			continue
		}
		if len(own) > maxForeignKeys {
			a.Metadata["foreign_key_count"] = len(own)
			own = own[:maxForeignKeys]
		}
		a.Metadata["foreign_keys"] = own
	}
}

// referencedConstraints reads the constraints of each schema a foreign key points into that this run does not discover, because the key names a constraint and not the table and columns behind it.
func (d *discovery) referencedConstraints(ctx context.Context) []constraintRow {
	var rows []constraintRow
	var failed error
	for _, owner := range unreadOwners(d.constraints) {
		found, err := d.source.listConstraints(ctx, owner)
		if err != nil && failed == nil {
			failed = fmt.Errorf("schema %s: %w", owner, err)
		}
		rows = append(rows, found...)
	}
	if failed != nil {
		log.Warn().Err(failed).Msg("Some foreign keys into schemas that are not discovered could not be read, so they are left out")
	}
	return rows
}

// unreadOwners are the schemas foreign keys point into that rows has no constraint of.
func unreadOwners(rows []constraintRow) []string {
	read, owners := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		read[r.Owner] = true
	}
	for _, r := range rows {
		if r.Type == "R" && r.ROwner.Valid && !read[r.ROwner.String] {
			owners[r.ROwner.String] = true
		}
	}
	return slices.Sorted(maps.Keys(owners))
}
