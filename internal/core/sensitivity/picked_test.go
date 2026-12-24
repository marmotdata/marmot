package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPickedByFindsAValueOfSomethingSensitive(t *testing.T) {
	parcels := Asset{MRN: "mrn://asset/table/postgresql/parcels", Name: "parcels", Columns: []Column{
		{Name: "receiver", Labels: []string{"pii"}}, {Name: "town"}, {Name: "sent_on"}, {Name: "address.street"},
	}}
	tagged := parcels
	tagged.Tags = []string{"pii"}
	customers := Asset{MRN: "mrn://asset/table/postgresql/customers", Name: "customers", Columns: []Column{{Name: "id"}, {Name: "name"}, {Name: "country"}}}
	for _, c := range []struct {
		statement string
		asset     Asset
		want      string
	}{
		{"SELECT count(*) FROM parcels WHERE receiver = 'Ana Ruiz'", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p WHERE town = 'Leeds' AND (lower(p.receiver) LIKE '%ruiz%')", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE 'Ana Ruiz' = receiver", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE receiver IN ('Ana Ruiz')", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE (receiver IS NOT DISTINCT FROM 'Ana Ruiz')", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE receiver = \"Ana Ruiz\"", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE \"receiver\" = 'Ana Ruiz'", parcels, "parcels.receiver"},
		{"SELECT count(CASE WHEN receiver = 'Ana Ruiz' THEN 1 END) FROM parcels", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels -- of Ana\nWHERE receiver = 'Ana Ruiz'", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels /* of Ana */ WHERE receiver = 'Ana Ruiz'", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p WHERE p.address.street = 'High Street'", parcels, "parcels.address.street"},
		{"SELECT count(*) FROM parcels WHERE town = 'Leeds'", parcels, ""},
		{"SELECT count(DISTINCT receiver) FROM parcels WHERE town = 'Leeds' LIMIT 10", parcels, ""},
		{"SELECT town, count(*) AS \"n\" FROM parcels WHERE receiver IS NOT NULL GROUP BY town ORDER BY 2 LIMIT 10", parcels, ""},
		{"SELECT count(*) FROM parcels", tagged, ""},
		{"SELECT count(1) FROM parcels LIMIT 1", tagged, ""},
		{"SELECT count(DISTINCT receiver) FROM parcels WHERE sent_on IS NOT NULL", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE town = 'Leeds'", tagged, "parcels"},
		{"SELECT count(nullif(town, 'Leeds')) FROM parcels", tagged, "parcels"},
		{"SELECT count(*) FROM customers WHERE id = 4711", customers, "customers.id"},
		{"SELECT count(*) FROM customers WHERE country = 'ES'", customers, ""},
	} {
		assert.Equal(t, c.want, PickedBy(c.statement, []Asset{c.asset}), c.statement)
	}
}
