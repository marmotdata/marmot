package land

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The land of all is worked out by the kins of things and that of somebody who sees a part from the things themselves. Shown everything, they are one.
func TestALandIsTheSameByKinsAsByThings(t *testing.T) {
	inContainers := []string{ruleProduct, ruleContainer, "inner " + ruleWord, "inner " + ruleNames, "inner " + ruleContainer}
	for seed, wanted := range map[string][]string{"a": inContainers, "b": inContainers, "of words": {ruleProduct, ruleWord, ruleNames, "inner " + ruleWord, "inner " + ruleNames}} {
		t.Run(seed, func(t *testing.T) {
			c := newCatalog(t)
			dice := func(what, of string) string { return `(abs(hashtext('` + seed + what + `' || i)) % ` + of + `)` }
			word := `(ARRAY['order','orders','Order','user','merge','note','stock','bill','mail','ticket','ship','store','visit','event','page','cart','price','tax','gift','coupon','review','quilt','zebra'])`
			add := func(kind, provider, count, path, name string) {
				c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT md5(p || '` + seed + kind + `'), n, 'mrn://asset/' || lower('` + kind + `/` + provider + `/' || p), '` + kind + `', '{` + provider + `}', 'test' FROM (SELECT ` + path + ` p, ` + name + ` n FROM generate_series(1, ` + count + `) i) t`)
			}
			table := word + `[1 + ` + dice("w", "21") + `] || '_' || ` + word + `[1 + ` + dice("v", "23") + `] || i`
			if seed != "of words" {
				add("Table", "PostgreSQL", "4000", `'db' || `+dice("d", "3")+` || '.s' || `+dice("s", "9")+` || '.' || `+table, table)
				add("Deployment", "Kubernetes", "1500", `'c-ns' || `+dice("n", "40")+` || '-app' || i`, `'c/ns' || `+dice("n", "40")+` || '/app' || i`)
			}
			topic := word + `[1 + ` + dice("t", "23") + `] || '.' || ` + word + `[1 + ` + dice("u", "23") + `] || i`
			add("Topic", "Kafka", "3000", topic, topic)
			// Words of their own, some of which three or more things share, and which name topics
			odd := `translate(('' || ` + dice("o", "500") + `), '0123456789', 'bcdfghjklm') || 'x-' || i`
			add("Service", "Kafka", "2500", odd, odd)
			c.event = uuid.NewString()
			c.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'COMPLETE', '{}')`, c.event)
			numbered := func(kind string) string {
				return `(SELECT mrn, row_number() OVER (ORDER BY id) i FROM assets WHERE type = '` + kind + `')`
			}
			c.exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type) SELECT $1, a.mrn, b.mrn, 'FEEDS' FROM `+numbered("Topic")+` a JOIN `+numbered("Service")+` b ON b.i = 1 + `+`abs(hashtext('`+seed+`' || a.i)) % 2500 WHERE a.i % 2 = 0`, c.event)
			c.exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type) SELECT $1, a.mrn, b.mrn, 'FEEDS' FROM `+numbered("Service")+` a JOIN `+numbered("Service")+` b ON b.i = a.i + 7 WHERE a.i % 5 = 0`, c.event)
			for _, name := range []string{"Sales", "People"} {
				c.product(name)
			}
			c.exec(`INSERT INTO data_product_memberships (data_product_id, asset_id, source) SELECT d.id, a.id, 'manual' FROM data_products d JOIN assets a ON abs(hashtext(d.name || a.id)) % 60 = 0`)
			c.refresh()

			type lies struct{ place, inner, rule, innerRule, through, innerThrough string }
			got, want := map[string]lies{}, map[string]lies{}
			rows, err := c.db.Query(t.Context(), `SELECT m.asset_id, COALESCE(p.name, ''), COALESCE(i.name, ''), m.rule, m.inner_rule, COALESCE(m.through_id, ''), COALESCE(m.inner_through_id, '') FROM land_members m LEFT JOIN land_places p ON p.id = m.place_id LEFT JOIN land_places i ON i.id = m.inner_id`)
			require.NoError(t, err)
			for rows.Next() {
				var id string
				var l lies
				require.NoError(t, rows.Scan(&id, &l.place, &l.inner, &l.rule, &l.innerRule, &l.through, &l.innerThrough))
				got[id] = l
			}
			require.NoError(t, rows.Err())
			s := NewStore(c.db, partly{})
			part, err := s.part(t.Context(), nil, "secret")
			require.NoError(t, err)
			rules := map[string]int{}
			for _, thing := range part.things {
				l := lies{rule: thing.seat.rule, innerRule: thing.inner.rule, through: thing.seat.through, innerThrough: thing.inner.through}
				if thing.seat.in != nil {
					l.place = thing.seat.in.name
				}
				if thing.inner.in != nil {
					l.inner = thing.inner.in.name
				}
				want[thing.id] = l
				rules[l.rule]++
				rules["inner "+l.innerRule]++
			}
			for _, rule := range wanted {
				require.NotZero(t, rules[rule], "nothing lies by %q: %v", rule, rules)
			}
			require.Len(t, got, len(want))
			for id, l := range want {
				require.Equal(t, l, got[id], id)
			}
		})
	}
}
