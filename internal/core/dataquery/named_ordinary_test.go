package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ordinary are statements people, dashboards and assistants write, by the dialect they are in. Their plans name every table there is, so each one doubted is doubted for nothing.
var ordinary = map[string][]string{
	"postgresql": {
		"SELECT * FROM orders LIMIT 100",
		"select o.id, u.name from orders o, users u where u.id = o.user_id order by o.id desc, u.name limit 10 offset 20;",
		"SELECT date_trunc('week', created_at)::date AS week, count(*) FILTER (WHERE status = 'paid') FROM public.orders GROUP BY 1 ORDER BY 1",
		"SELECT u.id, l.total FROM users u CROSS JOIN LATERAL (SELECT sum(amount) AS total FROM orders o WHERE o.user_id = u.id) l",
		"SELECT DISTINCT ON (user_id) user_id, created_at FROM orders ORDER BY user_id, created_at DESC",
		"SELECT extract(epoch FROM now() - created_at) / 60 AS minutes, trim(both ' ' FROM name) FROM users",
		"SELECT d::date, coalesce(sum(o.amount), 0) FROM generate_series('2026-01-01', '2026-02-01', interval '1 day') d LEFT JOIN orders o ON o.created_at::date = d GROUP BY d",
		"SELECT settings->>'theme', settings #>> '{a,b}', settings ? 'x' FROM users WHERE settings @> '{\"beta\": true}'",
		"SELECT id FROM users WHERE name ~ '^\\d+\\s' OR email LIKE '%\\_%'",
		"SELECT replace(name, E'\\n', ' '), name || E'\\t' || email FROM users",
		"SELECT * FROM users WHERE id = ANY($1) AND created_at > $2 LIMIT $3",
		"SELECT * FROM orders WHERE amount IS DISTINCT FROM 0 AND status NOT IN ('refunded', 'open')",
		"SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY amount) FROM orders",
		"SELECT status, count(*) FROM orders GROUP BY GROUPING SETS ((status), ()) HAVING count(*) > 1",
		"SELECT id, lag(amount) OVER w, lead(amount) OVER w FROM orders WINDOW w AS (PARTITION BY user_id ORDER BY created_at)",
		"WITH paid AS (SELECT * FROM orders WHERE status = 'paid'), top AS (SELECT user_id, sum(amount) s FROM paid GROUP BY user_id) SELECT u.name, s FROM top JOIN users u ON u.id = top.user_id ORDER BY s DESC",
		"SELECT v.label, o.id FROM orders o JOIN (VALUES (1, 'one'), (2, 'two')) AS v (id, label) ON v.id = o.id",
		"SELECT * FROM orders TABLESAMPLE SYSTEM (1)",
		"SELECT \"public\".\"orders\".\"status\" AS \"status\", count(*) AS \"count\" FROM \"public\".\"orders\" GROUP BY \"public\".\"orders\".\"status\" ORDER BY \"count\" DESC, \"public\".\"orders\".\"status\" ASC",
		"-- the user's orders\nSELECT count(*) /* it's all of them */ FROM orders",
		"SELECT id FROM orders FETCH FIRST 5 ROWS ONLY",
		"SELECT id, unnest(tags) AS tag FROM users",
		"SELECT string_agg(name, ', ' ORDER BY name) FROM products WHERE category = 'a' UNION ALL SELECT 'none'",
		"SELECT EXISTS (SELECT 1 FROM orders WHERE amount > 1000)",
		"SELECT 'Größe', '→ €' FROM products WHERE name ILIKE 'ü%'",
	},
	"sql-server": {
		"SELECT TOP 10 * FROM dbo.orders ORDER BY created_at DESC",
		"SELECT TOP (10) [id], [name] FROM [shop].[dbo].[users] WHERE [name] LIKE N'%x%'",
		"SELECT o.id, u.name FROM dbo.orders o WITH (NOLOCK) INNER JOIN dbo.users u WITH (NOLOCK) ON u.id = o.user_id",
		"SELECT DATEPART(year, created_at), SUM(amount) FROM orders GROUP BY DATEPART(year, created_at)",
		"SELECT id FROM orders ORDER BY id OFFSET 10 ROWS FETCH NEXT 10 ROWS ONLY",
		"SELECT status, [1], [2] FROM (SELECT status, user_id, amount FROM orders) s PIVOT (SUM(amount) FOR user_id IN ([1], [2])) p",
		"SELECT u.id, x.total FROM users u OUTER APPLY (SELECT SUM(amount) AS total FROM orders o WHERE o.user_id = u.id) x",
		"SELECT u.id, s.value FROM users u CROSS APPLY STRING_SPLIT(u.name, ',') s",
		"SELECT STRING_AGG(name, ', ') WITHIN GROUP (ORDER BY name) FROM products",
		"SELECT * FROM orders WHERE created_at >= DATEADD(day, -7, GETDATE()) OPTION (RECOMPILE)",
		"WITH t AS (SELECT id, parent_id FROM products WHERE parent_id IS NULL UNION ALL SELECT p.id, p.parent_id FROM products p JOIN t ON t.id = p.parent_id) SELECT * FROM t",
		"SELECT id, name FROM users FOR JSON PATH, ROOT('users')",
		"SELECT ISNULL(name, ''), IIF(id > 1, 'a', 'b'), CONVERT(varchar(10), created_at, 120) FROM users",
		"SELECT * FROM orders FOR SYSTEM_TIME AS OF '2026-01-01' WHERE id = 1",
	},
	"bigquery": {
		"SELECT * FROM `acme-eu.shop.orders` LIMIT 1000",
		"SELECT * FROM shop.orders WHERE DATE(created_at) = '2026-01-01'",
		"SELECT * FROM `acme-eu`.shop.orders WHERE status = \"paid\"",
		"SELECT o.id, i FROM shop.orders AS o, UNNEST(o.items) AS i",
		"SELECT o.id, i.sku FROM shop.orders o, o.items i",
		"SELECT o.id, i, off FROM shop.orders o CROSS JOIN UNNEST(o.items) AS i WITH OFFSET AS off ORDER BY o.id, off",
		"SELECT * EXCEPT (email) FROM shop.users",
		"SELECT * REPLACE (UPPER(name) AS name) FROM shop.users",
		"SELECT DATE_TRUNC(DATE(created_at), MONTH) AS month, APPROX_COUNT_DISTINCT(user_id) FROM shop.orders GROUP BY month ORDER BY month",
		"SELECT * FROM shop.orders WHERE _PARTITIONTIME >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL 7 DAY)",
		"SELECT REGEXP_EXTRACT(name, r'^(\\w+)\\s') FROM shop.users",
		"SELECT user_id, ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY created_at DESC) AS rn FROM shop.orders WHERE TRUE QUALIFY rn = 1",
		"SELECT EXTRACT(DAYOFWEEK FROM created_at) AS d, COUNT(*) FROM shop.orders GROUP BY d # by day",
		"WITH a AS (SELECT * FROM shop.orders), b AS (SELECT * FROM a WHERE amount > 1) SELECT COUNT(*) FROM b",
		"SELECT ARRAY_AGG(STRUCT(id, amount) ORDER BY amount DESC LIMIT 3) FROM shop.orders GROUP BY user_id",
		"SELECT day, x FROM UNNEST(GENERATE_DATE_ARRAY('2026-01-01', '2026-01-31')) AS day LEFT JOIN shop.orders o ON DATE(o.created_at) = day",
		"SELECT SAFE_DIVIDE(SUM(amount), COUNT(*)), COUNTIF(status = 'paid') FROM acme-eu.shop.orders",
	},
	"snowflake": {
		"SELECT * FROM SHOP.PUBLIC.ORDERS LIMIT 100",
		"SELECT id, f.value:sku::string FROM orders, LATERAL FLATTEN(input => items) f",
		"SELECT f.value FROM orders, TABLE(FLATTEN(items)) f",
		"SELECT * FROM orders QUALIFY ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY created_at DESC) = 1",
		"SELECT DATE_TRUNC('month', created_at) AS m, SUM(amount) FROM orders WHERE created_at >= DATEADD(day, -30, CURRENT_DATE()) GROUP BY ALL ORDER BY m",
		"SELECT settings:theme::varchar, IFF(id > 1, 'a', 'b') FROM users",
		"SELECT * FROM orders AT (OFFSET => -3600)",
		"SELECT COUNT(DISTINCT user_id) FROM \"SHOP\".\"PUBLIC\".\"ORDERS\"",
		"SELECT * FROM (SELECT status, amount FROM orders) PIVOT (SUM(amount) FOR status IN ('paid', 'open')) AS p",
		"SELECT o.id FROM orders o SAMPLE (10) JOIN users u ON u.id = o.user_id",
		"WITH recent AS (SELECT * FROM orders) SELECT * FROM RECENT",
		"SELECT LISTAGG(name, ', ') WITHIN GROUP (ORDER BY name) FROM products WHERE name <> 'it\\'s'",
	},
	"sqlite": {
		"SELECT * FROM orders ORDER BY id DESC LIMIT 5, 10",
		"SELECT strftime('%Y-%m', created_at) AS month, sum(amount) FROM orders GROUP BY month",
		"SELECT users.name, count(orders.id) FROM users LEFT JOIN orders ON orders.user_id = users.id GROUP BY users.id",
		"SELECT id, json_extract(settings, '$.theme') FROM users",
		"SELECT users.id, j.value FROM users, json_each(users.tags) j",
		"WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 10) SELECT x, (SELECT count(*) FROM orders WHERE id = x) FROM n",
		"SELECT \"name\", `email`, [id] FROM \"users\"",
		"SELECT group_concat(name, ', ') FROM products",
		"SELECT * FROM orders WHERE status = \"paid\"",
	},
	"trino": {
		"SELECT * FROM hive.shop.orders WHERE ds = '2026-01-01' LIMIT 100",
		"SELECT o.id, t.tag FROM hive.shop.orders o CROSS JOIN UNNEST(o.tags) AS t (tag)",
		"SELECT approx_distinct(user_id), date_trunc('day', created_at) FROM orders GROUP BY 2 ORDER BY 2",
		"SELECT \"user_id\", count(*) FROM \"hive\".\"shop\".\"orders\" GROUP BY 1",
		"SELECT element_at(split(name, ' '), 1), regexp_like(name, '\\d+') FROM users",
		"SELECT * FROM orders FOR TIMESTAMP AS OF TIMESTAMP '2026-01-01 00:00:00 UTC' WHERE id = 1",
		"SELECT try_cast(name AS integer), json_extract_scalar(settings, '$.a') FROM users OFFSET 10 LIMIT 5",
		"SELECT transform(tags, x -> x || '!'), tags[1] FROM users",
	},
	"duckdb": {
		"FROM orders",
		"FROM orders SELECT status, count(*) GROUP BY ALL",
		"SELECT * EXCLUDE (note) FROM orders",
		"PIVOT orders ON status, user_id USING sum(amount), count(*) GROUP BY user_id",
		"SUMMARIZE orders",
		"SELECT * FROM orders USING SAMPLE 10%",
		"SELECT [x + 1 FOR x IN tags], {'a': 1, 'b': id} FROM users",
		"SELECT regexp_extract(name, '(\\d+)') FROM users ORDER BY ALL",
		"SELECT * FROM orders ASOF JOIN events USING (user_id, created_at)",
	},
	"mysql": {
		"SELECT * FROM orders LIMIT 1, 10",
		"SELECT `o`.`id`, `u`.`name` FROM `orders` `o` LEFT JOIN `users` `u` ON `u`.`id` = `o`.`user_id`",
		"SELECT * FROM users WHERE name = \"it's from `users`\" OR name = 'it\\'s'",
		"SELECT * FROM orders FORCE INDEX FOR ORDER BY (created_at) ORDER BY created_at, id",
		"SELECT status, SUM(amount) FROM orders GROUP BY status WITH ROLLUP",
		"SELECT GROUP_CONCAT(DISTINCT name ORDER BY name SEPARATOR ', ') FROM products",
		"TABLE products ORDER BY name, id LIMIT 5",
		"SELECT /*+ MAX_EXECUTION_TIME(1000) */ * FROM orders o STRAIGHT_JOIN users u ON u.id = o.user_id",
		"SELECT j.x FROM users, JSON_TABLE(settings, '$' COLUMNS (x INT PATH '$.x')) AS j",
	},
	"clickhouse": {
		"SELECT * FROM shop.events FINAL PREWHERE kind = 'view' WHERE duration > 10 LIMIT 10",
		"SELECT country, page, count() AS c FROM events GROUP BY country, page ORDER BY country, c DESC LIMIT 3 BY country, page",
		"SELECT tag, count() FROM events ARRAY JOIN tags AS tag GROUP BY tag",
		"SELECT * FROM orders LIMIT 10 SETTINGS max_threads = 2, max_block_size = 1 FORMAT JSONEachRow",
		"WITH toDate('2026-12-01') AS since, (SELECT max(id) FROM orders) AS last SELECT count() FROM orders WHERE created_at >= since",
		"SELECT o.id, p.price FROM orders o ASOF LEFT JOIN products p ON o.product_id = p.id AND o.created_at >= p.created_at",
		"SELECT quantiles(0.5, 0.9)(duration), arrayMap(x -> x * 2, [1, 2]) FROM events SAMPLE 0.1",
		"SELECT number FROM numbers(10) n JOIN orders ON orders.id = n.number",
	},
}

func TestOrdinaryStatementsAreNotDoubted(t *testing.T) {
	all, doubted := 0, 0
	for dialect, statements := range ordinary {
		var planned []string
		for _, table := range []string{"orders", "users", "products", "events"} {
			schema := map[string]string{"bigquery": "acme-eu.shop.", "trino": "hive.shop.", "sql-server": "shop.dbo.", "postgresql": "shop.public.", "snowflake": "shop.public."}[dialect]
			if schema == "" {
				schema = "shop."
			}
			planned = append(planned, "mrn://asset/table/"+dialect+"/"+schema+table)
		}
		for _, statement := range statements {
			all++
			if missing, sure := notNamed(t.Context(), dialect, statement, planned); !sure || len(missing) > 0 {
				doubted++
				t.Logf("doubted in %s, sure %v, missing %v: %s", dialect, sure, missing, statement)
			}
		}
	}
	assert.LessOrEqual(t, doubted, all/100, "of %d", all)
}
