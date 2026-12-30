package webaddresses

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

// ErrNotRead is returned while the texts that were stored already are still being read, when any count would be too low.
var ErrNotRead = errors.New("what assets point at is not read yet")

// Pointed is what the assets point at of the places one plugin declares, in one account where the form of the address names one.
type Pointed struct {
	Plugin string
	// Things is how many assets point there, and Addresses at how many different addresses of a declared form.
	Things, Addresses int
	// account tells accounts apart and is never shown, as it is taken from the texts.
	account string
	forms   []form
	// repeated is how many assets have to name an address for it to say nothing.
	repeated int
}

// Beside is what is told of a Pointed besides its counts. None of it is taken from what somebody without the right to run a pipeline wrote.
type Beside struct {
	// Providers are what the assets are from, as the run of a pipeline wrote it, and empty where one of them doesn't say. Whoever may write an asset can put any words there.
	Providers []string
	// Hosts are those of the declared forms, without the name of an account, most addresses first.
	Hosts []string
	// Lately is when one of the assets was last read or changed.
	Lately time.Time
}

// form is one declared form at one host that assets point at.
type form struct {
	plugin int
	host   string
	// shown is the host as it is declared, without the account.
	shown string
	// first and second are what the parts of the path have to be, 0 for any that is there.
	first, second int64
	// by says which part of the path is the account, 0 for none, and account is that in the host.
	by      int
	account string
}

// Declared counts the assets that point at the declared places, by plugin and account, those with at least so many assets and addresses, most assets first. An address that so many assets name says nothing, as it stands under every page of a wiki or in a template, and is left out with the assets that name no other. The warning at Places holds here as well.
func (r *Reader) Declared(ctx context.Context, declared map[string][]recognise.Address, things, addresses int) ([]Pointed, error) {
	var found []Pointed
	err := pgx.BeginTxFunc(ctx, r.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var done bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM instance_settings WHERE key = $1 AND value->>'by' = $2 AND value->>'done' = 'true')`, filled, r.by()).Scan(&done); err != nil {
			return err
		}
		if !done {
			return ErrNotRead
		}
		plugins, forms, err := r.formsAt(ctx, tx, declared)
		if err != nil || len(forms) == 0 {
			return err
		}
		if err := readByPlace(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT plugin, account, count(DISTINCT asset COLLATE "C") AS things, count(*) FILTER (WHERE nth = 1) AS addresses
			FROM (`+telling+`) t, unnest(assets) WITH ORDINALITY u(asset, nth) GROUP BY plugin, account
			HAVING count(DISTINCT asset COLLATE "C") >= $8 AND count(*) FILTER (WHERE nth = 1) >= $9 ORDER BY things DESC, addresses DESC, plugin, account`, append(columnsOf(forms), things, addresses)...)
		if err != nil {
			return err
		}
		var plugin, of, at int
		var account string
		_, err = pgx.ForEachRow(rows, []any{&plugin, &account, &of, &at}, func() error {
			p := Pointed{Plugin: plugins[plugin], Things: of, Addresses: at, account: account, repeated: things}
			for _, f := range forms {
				if f.plugin == plugin {
					p.forms = append(p.forms, f)
				}
			}
			found = append(found, p)
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("counting what assets point at of what plugins read: %w", err)
	}
	return found, nil
}

// Beside reads what is told of a place besides its counts.
func (r *Reader) Beside(ctx context.Context, p Pointed) (Beside, error) {
	var b Beside
	err := pgx.BeginTxFunc(ctx, r.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := readByPlace(ctx, tx); err != nil {
			return err
		}
		args := append(columnsOf(p.forms), p.repeated, p.account)
		var all bool
		var lately *time.Time
		if err := tx.QueryRow(ctx, `
			SELECT array_agg(provider ORDER BY provider), COALESCE(bool_and(EXISTS (SELECT 1 FROM asset_contributions c WHERE c.asset_id = one AND c.writer LIKE 'run:%' AND c.fields->'providers' ? provider)), FALSE), max(lately) FROM (
				SELECT COALESCE(a.providers[1], '') AS provider, min(a.id) AS one, max(GREATEST(a.updated_at, a.last_sync_at)) AS lately
				FROM (SELECT DISTINCT unnest(assets) AS id FROM (`+telling+`) t WHERE account = $9) x JOIN assets a USING (id) GROUP BY 1) y`, args...).Scan(&b.Providers, &all, &lately); err != nil {
			return err
		}
		if !all {
			b.Providers = nil
		}
		if lately != nil {
			b.Lately = *lately
		}
		b.Hosts = []string{p.forms[0].shown}
		if !slices.ContainsFunc(p.forms, func(f form) bool { return f.shown != p.forms[0].shown }) {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT shown FROM (`+telling+`) t WHERE account = $9 GROUP BY shown ORDER BY count(*) DESC, shown`, args...)
		if err != nil {
			return err
		}
		b.Hosts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return Beside{}, fmt.Errorf("reading what points at %s: %w", p.Plugin, err)
	}
	return b, nil
}

// readByPlace has the index of places used, whatever the planner knows of the table.
func readByPlace(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off; SET LOCAL jit = off`)
	return err
}

// hits are the rows at a declared form. The forms of one plugin never hold the same address, so none comes twice.
const hits = `
	SELECT f.plugin, f.shown, p.asset_id, p.address, CASE f.by WHEN 1 THEN p.first::text WHEN 2 THEN p.second::text ELSE f.account END AS account
	FROM unnest($1::int[], $2::text[], $3::text[], $4::bigint[], $5::bigint[], $6::int[], $7::text[]) f(plugin, host, shown, first, second, by, account)
	JOIN asset_web_addresses p ON p.host = f.host COLLATE "C" AND p.first <> 0 AND p.second <> 0 AND (f.first = 0 OR p.first = f.first) AND (f.second = 0 OR p.second = f.second)`

// telling are the addresses at a declared form that fewer than $8 assets name, each with those.
const telling = `SELECT plugin, account, min(shown) AS shown, array_agg(asset_id) AS assets FROM (` + hits + `) h GROUP BY plugin, account, address HAVING count(*) < $8`

func columnsOf(forms []form) []any {
	var plugins, by []int
	var hosts, shown, accounts []string
	var firsts, seconds []int64
	for _, f := range forms {
		plugins, by = append(plugins, f.plugin), append(by, f.by)
		hosts, shown, accounts = append(hosts, f.host), append(shown, f.shown), append(accounts, f.account)
		firsts, seconds = append(firsts, f.first), append(seconds, f.second)
	}
	return []any{plugins, hosts, shown, firsts, seconds, by, accounts}
}

// formsAt returns the declared forms at the hosts that assets point at, and the plugins they number.
func (r *Reader) formsAt(ctx context.Context, tx pgx.Tx, declared map[string][]recognise.Address) ([]string, []form, error) {
	// Each host is looked up in the index by the one before it, so that this takes as long as there are hosts and not addresses
	rows, err := tx.Query(ctx, `
		WITH RECURSIVE h AS (
			(SELECT host FROM asset_web_addresses ORDER BY host LIMIT 1)
			UNION ALL SELECT (SELECT p.host FROM asset_web_addresses p WHERE p.host > h.host ORDER BY p.host LIMIT 1) FROM h WHERE h.host IS NOT NULL
		) SELECT host FROM h WHERE host IS NOT NULL`)
	if err != nil {
		return nil, nil, err
	}
	var plugins []string
	var forms []form
	number := map[string]int{}
	var host string
	_, err = pgx.ForEachRow(rows, []any{&host}, func() error {
		for _, plugin := range slices.Sorted(maps.Keys(declared)) {
			for _, a := range declared[plugin] {
				account, ok := a.Holds(host)
				if !ok {
					continue
				}
				if _, known := number[plugin]; !known {
					number[plugin], plugins = len(plugins), append(plugins, plugin)
				}
				f := form{plugin: number[plugin], host: host, shown: a.Host, account: account}
				for i, part := range a.Parts {
					switch {
					case part == recognise.Account:
						f.by = i + 1
					case i == 0:
						f.first = r.PathPart(part)
					default:
						f.second = r.PathPart(part)
					}
				}
				forms = append(forms, f)
			}
		}
		return nil
	})
	return plugins, forms, err
}
