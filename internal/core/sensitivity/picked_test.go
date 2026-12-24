package sensitivity

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPickedByFindsAValueOfSomethingSensitive(t *testing.T) {
	parcels := Asset{MRN: "mrn://asset/table/postgresql/parcels", Name: "parcels", Columns: []Column{
		{Name: "receiver", Labels: []string{"pii"}}, {Name: "town"}, {Name: "sent_on", Type: "timestamp with time zone"}, {Name: "address.street"}, {Name: "vip", Labels: []string{"pii"}}, {Name: "id"},
	}}
	tagged := parcels
	tagged.Tags = []string{"pii"}
	born := tagged
	born.Columns = append(slices.Clone(born.Columns), Column{Name: "born_on", Type: "date", Labels: []string{"pii"}})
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
		{"SELECT count(*) FROM parcels WHERE vip", parcels, "parcels.vip"},
		{"SELECT count(*) FROM parcels WHERE EXTRACT(year FROM sent_on) = 2026 AND vip", parcels, "parcels.vip"},
		{"SELECT count(*) FROM parcels WHERE trim(FROM receiver) = 'Ana Ruiz'", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE EXTRACT(year FROM sent_on) = 2026", parcels, ""},
		{"SELECT count(*) FROM parcels WHERE EXTRACT(year FROM sent_on) = 2026", tagged, ""},
		{"SELECT count(*) FROM parcels p WHERE p.sent_on >= '2026-12-01' AND p.sent_on < DATE '2027-01-01'", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on > now() - interval '7 days' AND sent_on <= CURRENT_DATE", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on >= '2026-12-01 00:00:00+00'", tagged, ""},
		{"SELECT count(CASE WHEN sent_on > '2026-12-01' THEN 1 END) FROM parcels", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on = '2026-12-01 13:45:12'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on >= '2026-12-01' AND town = 'Leeds'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on >= '2026-12-01' AND vip", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE left_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on::text LIKE '2026%' AND parcels::text LIKE '%Ana%'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE born_on = '1980-02-03'", born, "parcels"},
		{"SELECT count(*) FROM parcels p WHERE p::text LIKE '%Ana Ruiz%'", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p WHERE (p.*)::text LIKE '%Ana Ruiz%'", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p WHERE p = ROW(1, 'Ana Ruiz')", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels WHERE town::text = 'Leeds' AND sent_on > now() - interval '7 days'", parcels, ""},
		{"SELECT count(*) FROM parcels WHERE CAST(town AS text) = 'Leeds'", parcels, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on > DATE '2026-12-01'", parcels, ""},
		{"SELECT count(*) FROM parcels WHERE NOT vip AND town = 'Leeds'", parcels, "parcels.vip"},
		{"SELECT count(*) FROM parcels WHERE vip IS TRUE", parcels, "parcels.vip"},
		{"SELECT count(*) FROM parcels WHERE receiver = current_user", parcels, "parcels.receiver"},
		{"SELECT count(receiver = 'Ana Ruiz' OR NULL) FROM parcels", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p JOIN parcels q ON p.receiver = q.receiver WHERE q.id = 1618", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p JOIN parcels q USING (receiver) WHERE q.id = 1618", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p JOIN parcels q ON p.receiver = q.receiver AND q.id = 1618", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels p JOIN parcels q ON p.id = q.id AND q.vip", parcels, "parcels.vip"},
		{"SELECT count(*) FROM parcels p JOIN parcels q ON (p.receiver = q.receiver)", parcels, ""},
		{"SELECT count(*) FROM parcels p JOIN parcels q ON p.id = q.id WHERE q.town = 'Leeds'", parcels, ""},
		{"SELECT count(*) FROM parcels GROUP BY receiver ORDER BY receiver LIMIT 1", parcels, "parcels.receiver"},
		{"SELECT count(*) FROM parcels HAVING count(DISTINCT receiver) > 10", parcels, ""},
		{"SELECT count(*) FROM parcels WHERE vip", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE town IS NULL", tagged, ""},
		{"SELECT count(*) \"Number of parcels\" FROM parcels", tagged, ""},
		{"SELECT count(*) AS n FROM parcels HAVING count(*) > 10 ORDER BY n", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE lower(town) = 'leeds'", tagged, "parcels"},
		{"SELECT count(*) FROM customers WHERE id = 4711", customers, "customers.id"},
		{"SELECT count(*) FROM customers WHERE country = 'ES'", customers, ""},
	} {
		assert.Equal(t, c.want, PickedBy(c.statement, []Asset{c.asset}), c.statement)
	}
}

func TestDayTypes(t *testing.T) {
	for _, s := range []string{"date", "timestamp without time zone", "TIMESTAMP_NTZ(9)", "datetime", "datetime2(7)", "smalldatetime", "DateTime64(3)", "Nullable(DateTime)", "Date32", "time"} {
		assert.True(t, dayType.MatchString(s), s)
	}
	for _, s := range []string{"text", "timeline", "dates_enum", "integer", "", "updated"} {
		assert.False(t, dayType.MatchString(s), s)
	}
}
