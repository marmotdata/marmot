package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// PickedBy keeps a count of one named person off a public link. What it finds beside a count of a plain column it must find beside a count of one with other letters, now that such a count is clean.
func TestReviewWhatPicksRowsIsFoundBesideACountOfAnyLetters(t *testing.T) {
	const at = "mrn://asset/table/postgresql/depots.public.parcels"
	parcels := func(marked string, tags ...string) Asset {
		a := Asset{MRN: at, Name: "parcels", Tags: tags, Columns: []Column{{Name: "id"}, {Name: "state"}, {Name: "état"}, {Name: "town"}, {Name: "receiver"}, {Name: "receiver note"}, {Name: "sent_on", Type: "date"}}}
		for i, c := range a.Columns {
			if c.Name == marked {
				a.Columns[i].Labels = []string{"pii"}
			}
		}
		return a
	}
	for name, a := range map[string]Asset{
		"a marked column": parcels("receiver"), "a marked column with a blank in its name": parcels("receiver note"), "a marked column of other letters": parcels("état"), "a marked table": parcels("", "pii"),
	} {
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{at: a}})
		for _, rest := range []string{
			`FROM parcels`,
			`FROM parcels WHERE receiver = 'Ana Ruiz'`,
			`FROM parcels p WHERE lower(p.receiver) LIKE '%ruiz%'`,
			`FROM parcels WHERE "receiver note" = 'Ana Ruiz'`,
			"FROM parcels WHERE `receiver note` = 'Ana Ruiz'",
			`FROM parcels WHERE "receiver note" IS NULL`,
			`FROM parcels WHERE parcels::text LIKE '%Ana Ruiz%'`,
			`FROM parcels p WHERE p::text LIKE '%Ana Ruiz%'`,
			`FROM parcels p WHERE (p.*)::text LIKE '%Ana Ruiz%'`,
			`FROM parcels p WHERE concat(p) LIKE '%Ana Ruiz%'`,
			`FROM parcels p WHERE p = ROW(1, 'Ana Ruiz')`,
			`FROM parcels HAVING max(receiver) = 'Ana Ruiz'`,
			`FROM parcels HAVING max(parcels::text) LIKE '%Ana Ruiz%'`,
			`FROM parcels WHERE sent_on = '2026-12-01'`,
			`FROM parcels WHERE sent_on >= '2026-12-01' AND town = 'Leeds'`,
			`FROM parcels WHERE sent_on IS NOT NULL`,
			`FROM parcels WHERE id = 4711`,
			`FROM parcels WHERE town = 'Leeds'`,
		} {
			plain := PickedBy(`SELECT count("state") `+rest, []Asset{a})
			statement := `SELECT count("état") ` + rest
			if c.Classify(t.Context(), rows(statement, []string{"count"}, at)).Class != Clean {
				t.Logf("%s: not clean: %s", name, statement)
				continue
			}
			got := PickedBy(statement, []Asset{a})
			if plain != "" {
				assert.NotEmpty(t, got, "%s: %s", name, statement)
			} else if got != "" {
				t.Logf("%s: %q is held for no reason that a plain name has: %s", name, got, statement)
			}
		}
	}
}
