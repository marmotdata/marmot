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
	hired := tagged
	hired.Columns = append(slices.Clone(hired.Columns), Column{Name: "hired_on", Type: "date"})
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
		{"SELECT count(*) FROM parcels WHERE sent_on >= date_trunc('month', CURRENT_DATE)", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on >= DATE_SUB(CURDATE(), INTERVAL 30 DAY)", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on >= TIMESTAMP_TRUNC(CURRENT_TIMESTAMP(), MONTH)", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on >= DATEADD(month, -1, CURRENT_DATE())", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on BETWEEN '2026-12-01' AND '2026-12-31 23:59:59'", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on > now() - interval '5 minutes'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on > now() - INTERVAL 5 MINUTE", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on > DATEADD(second, 4951, '2026-12-01')", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE EXTRACT(hour FROM sent_on) = 13", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE date_part('epoch', sent_on) = 13", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE hour(sent_on) = 13", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = to_timestamp(1764596712)", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = 1764596712", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = make_timestamp(2026, 12, 1, 13, 45, 12)", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = '20261201T134512'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = '2026-12-01 1 PM'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = '2026-12-01 00:00:00+05:13'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on > CURRENT_DATE - 5 / 1440", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE to_char(sent_on, 'HH24MISS') = '1345'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = (SELECT max(sent_on) FROM parcels)", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE left_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on::text LIKE '2026%' AND parcels::text LIKE '%Ana%'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels p WHERE p.sent_on >= '2026-12-01' AND p.sent_on IS NOT NULL ORDER BY 1 DESC", tagged, ""},
		{"SELECT count(*) AS n, count(sent_on) FROM parcels AS p WHERE sent_on >= '2026-12-01' HAVING count(*) > 10 ORDER BY n DESC LIMIT 1", tagged, ""},
		{"SELECT count(*) AS town FROM parcels WHERE sent_on >= '2026-12-01'", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on >= CURRENT_DATE - 30", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on >= CURRENT_DATE - INTERVAL '1' MONTH", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE date_part('year', sent_on) = '2026'", tagged, ""},
		{"SELECT count(*) FROM parcels WHERE sent_on < timestamp '2026-12-01' AT TIME ZONE 'UTC'", tagged, "parcels"},
		{"SELECT count(DISTINCT receiver) FROM parcels WHERE sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(town) FROM parcels WHERE sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*), count(CASE WHEN vip IS NULL THEN 1 END) FROM parcels WHERE sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on >= '2026-12-01' AND unknown IS NULL", tagged, "parcels"},
		{"SELECT count(p) FROM parcels p WHERE sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels p, insulin i WHERE p.sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels STRAIGHT_JOIN insulin WHERE sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels CROSS JOIN insulin WHERE sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels p WHERE insulin.sent_on >= '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on >= '2026-12-01' ORDER BY max(town)", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = timestamp '2026-12-01' + '4951'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = timestamp '2026-12-01' + '4951'::interval", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = timestamp '2026-12-01' + 4951", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on = 4951 + timestamp '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE sent_on - 4951 = '2026-12-01'", tagged, "parcels"},
		{"SELECT count(*) FROM parcels WHERE hired_on = '2020-05-01' AND sent_on = '2026-12-01'", hired, "parcels"},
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

// A column can be called what SQL calls a unit or a type, and still picks rows.
func TestAColumnNamedLikeAWordOfSQLPicks(t *testing.T) {
	visits := Asset{Name: "visits", Tags: []string{"pii"}, Columns: []Column{{Name: "seen", Type: "date"}}}
	for _, name := range []string{"zone", "at", "date", "time", "timestamp", "interval", "year", "quarter", "month", "week", "day", "hour", "minute", "second"} {
		own := visits
		own.Columns = append(slices.Clone(own.Columns), Column{Name: name, Type: "text", Labels: []string{"pii"}})
		plain := own
		plain.Tags = nil
		for _, s := range []string{"SELECT count(*) FROM visits WHERE " + name + " = 'x'", "SELECT count(*) FROM visits v WHERE seen >= '2026-12-01' AND v." + name + " > 3"} {
			assert.Equal(t, "visits", PickedBy(s, []Asset{own}), s)
			assert.Equal(t, "visits."+name, PickedBy(s, []Asset{plain}), s)
		}
	}
	for _, s := range []string{
		"SELECT count(*) FROM visits WHERE extract(year FROM seen) = 2026",
		"SELECT count(*) FROM visits WHERE seen >= DATE_TRUNC(CURRENT_DATE(), MONTH)",
		"SELECT count(*) FROM visits WHERE seen >= DATEADD(day, -7, CURRENT_DATE)",
		"SELECT count(*) FROM visits WHERE seen >= CURRENT_DATE - INTERVAL 7 DAY",
		"SELECT count(*) AS day FROM visits WHERE CAST(seen AS date) = date '2026-12-01'",
	} {
		assert.Empty(t, PickedBy(s, []Asset{visits}), s)
	}
}

func TestDayTypes(t *testing.T) {
	for _, s := range []string{"time", "time without time zone", "timetz", "integer", "text"} {
		assert.False(t, dayType.MatchString(s), s)
	}
	for _, s := range []string{"date", "timestamp without time zone", "TIMESTAMP_NTZ(9)", "datetime", "datetime2(7)", "smalldatetime", "DateTime64(3)", "Nullable(DateTime)", "Date32", "timestamptz", "TIMESTAMP_LTZ"} {
		assert.True(t, dayType.MatchString(s), s)
	}
	for _, s := range []string{"text", "timeline", "dates_enum", "integer", "", "updated"} {
		assert.False(t, dayType.MatchString(s), s)
	}
}
