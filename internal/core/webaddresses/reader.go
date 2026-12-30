package webaddresses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
)

const (
	// Interval is how often Marmot looks for texts to read.
	Interval = time.Minute
	// assetsAtOnce is how many assets are read in one transaction.
	assetsAtOnce = 200
	// maxDocuments is how many documents and how many pages of one asset are read.
	maxDocuments = 100
	// filled is the setting that says how far the texts stored before Marmot kept what they point at were read.
	filled = "web_addresses.filled"
	// version is raised when what is made of a text changes, which has every text read again.
	version = "1"
)

// Reader keeps what assets point at in step with their texts. Run it on one server at a time.
type Reader struct {
	db *pgxpool.Pool
	hasher
}

// NewReader takes a secret of the server that what is kept is hashed with. After a change of it everything is read again.
func NewReader(db *pgxpool.Pool, secret []byte) (*Reader, error) {
	h, err := newHasher(secret)
	if err != nil {
		return nil, err
	}
	return &Reader{db: db, hasher: h}, nil
}

// progress is how far the texts that were stored already are read, and with which key and version.
type progress struct {
	By    string `json:"by"`
	After string `json:"after"`
	Done  bool   `json:"done"`
}

func (r *Reader) by() string { return strconv.FormatInt(r.hash("reader", version), 36) }

// Run reads the texts that changed and those never read, a few assets at a time in transactions of their own, and rests as long as each took. It goes on where an earlier one stopped.
func (r *Reader) Run(ctx context.Context) error {
	after, read := int64(0), 0
	for {
		start := time.Now()
		last, n, err := r.waiting(ctx, after)
		if err != nil {
			return err
		}
		filling, err := r.fill(ctx)
		if err != nil {
			return err
		}
		read += n
		if last == 0 && !filling {
			break
		}
		after = max(after, last)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Since(start)):
		}
	}
	if read > 0 {
		log.Debug().Int("texts", read).Msg("Read what changed assets point at")
	}
	return nil
}

// waiting reads the next assets that changed. It returns the last it looked at, or 0 when none is left, and how many changes it read. An asset somebody holds waits for the next run.
func (r *Reader) waiting(ctx context.Context, after int64) (last int64, n int, err error) {
	err = pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, asset FROM asset_web_addresses_waits WHERE id > $1 ORDER BY id LIMIT $2`, after, assetsAtOnce)
		if err != nil {
			return err
		}
		var ids []int64
		var names []string
		var id int64
		var name string
		if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
			ids, names = append(ids, id), append(names, name)
			return nil
		}); err != nil || len(ids) == 0 {
			return err
		}
		last = ids[len(ids)-1]
		held, err := r.read(ctx, tx, names)
		if err != nil {
			return err
		}
		done := make([]int64, 0, len(ids))
		for i, id := range ids {
			if !held[names[i]] {
				done = append(done, id)
			}
		}
		n = len(done)
		_, err = tx.Exec(ctx, `DELETE FROM asset_web_addresses_waits WHERE id = ANY($1)`, done)
		return err
	})
	if err != nil {
		return 0, 0, fmt.Errorf("reading what changed assets point at: %w", err)
	}
	return last, n, nil
}

// fill reads the next assets that were there before the triggers, or all once the key or the version changed. It returns whether there may be more.
func (r *Reader) fill(ctx context.Context) (more bool, err error) {
	var p progress
	err = pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		var stored []byte
		if err := tx.QueryRow(ctx, `SELECT value FROM instance_settings WHERE key = $1`, filled).Scan(&stored); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if stored != nil {
			if err := json.Unmarshal(stored, &p); err != nil {
				return err
			}
		}
		if p.By != r.by() {
			p = progress{By: r.by()}
		}
		if p.Done {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT id FROM assets WHERE id > $1 ORDER BY id LIMIT $2`, p.After, assetsAtOnce)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			p.Done = true
		} else {
			p.After = ids[len(ids)-1]
			held, err := r.read(ctx, tx, ids)
			if err != nil {
				return err
			}
			ids = slices.DeleteFunc(ids, func(id string) bool { return !held[id] })
			if _, err := tx.Exec(ctx, `INSERT INTO asset_web_addresses_waits (asset) SELECT unnest($1::text[])`, ids); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, filled, p)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("reading what stored assets point at: %w", err)
	}
	return !p.Done, nil
}

// texts is what is found in the texts of one asset.
type texts struct {
	found  map[int64]pointer
	own    map[int64]bool
	looked int
}

func (r *Reader) look(t *texts, text string) {
	addressesIn(text, func(address string) bool {
		if t.looked++; t.looked > maxLooked || len(t.found) >= maxAddresses {
			return false
		}
		if p, ok := r.pointer(address); ok && !t.own[p.address] {
			t.found[p.address] = p
		}
		return true
	})
}

// read keeps what some assets point at now, each named by its id or its MRN. It returns those of the names whose asset somebody holds, which it passed over. It waits for nobody, so that no save and it wait for each other.
func (r *Reader) read(ctx context.Context, tx pgx.Tx, names []string) (map[string]bool, error) {
	// The planner may know the tables as they were when nearly empty, and would then read all of them
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT n, a.id FROM unnest($1::text[]) n JOIN assets a ON a.id = n UNION SELECT n, a.id FROM unnest($1::text[]) n JOIN assets a ON a.mrn = n`, names)
	if err != nil {
		return nil, err
	}
	idOf, ids := map[string]string{}, []string{}
	var name, id string
	if _, err := pgx.ForEachRow(rows, []any{&name, &id}, func() error {
		idOf[name], ids = id, append(ids, id)
		return nil
	}); err != nil {
		return nil, err
	}

	of := map[string]*texts{}
	rows, err = tx.Query(ctx, `
		SELECT a.id, a.mrn, a.name, left(COALESCE(a.metadata->>'url', ''), $3), ARRAY(SELECT left(l->>'url', $3) FROM jsonb_path_query(a.external_links, '$[*]') l WHERE l->>'url' IS NOT NULL LIMIT $4),
			ARRAY(SELECT left(l->>'url', $3) FROM asset_contributions c, jsonb_path_query(c.fields, '$.external_links[*]') l WHERE c.asset_id = a.id AND c.role = 'manual' AND l->>'url' IS NOT NULL LIMIT $4),
			ARRAY[left(a.user_description, $2), left(a.description, $2), left(a.external_links::text, $2), left(a.metadata::text, $2)]
		FROM assets a WHERE a.id = ANY($1) ORDER BY a.id FOR KEY SHARE OF a SKIP LOCKED`, ids, maxText, maxAddress, maxAddresses)
	if err != nil {
		return nil, err
	}
	var mrn, page string
	var links, byPeople []string
	var said []*string
	if _, err := pgx.ForEachRow(rows, []any{&id, &mrn, &name, &page, &links, &byPeople, &said}, func() error {
		t := &texts{found: map[int64]pointer{}, own: r.own(mrn, name, page, links, byPeople)}
		of[id] = t
		for _, text := range said {
			if text != nil {
				r.look(t, *text)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	free := make([]string, 0, len(of))
	for id := range of {
		free = append(free, id)
	}
	rows, err = tx.Query(ctx, `
		SELECT a.id, d.content FROM assets a CROSS JOIN LATERAL (
			(SELECT left(content, $2) AS content FROM documentation WHERE mrn = a.mrn ORDER BY source LIMIT $3)
			UNION ALL (SELECT left(content, $2) FROM doc_pages WHERE entity_type = 'asset' AND entity_id = a.mrn AND content IS NOT NULL ORDER BY id LIMIT $3)) d
		WHERE a.id = ANY($1)`, free, maxText, maxDocuments)
	if err != nil {
		return nil, err
	}
	var content string
	if _, err := pgx.ForEachRow(rows, []any{&id, &content}, func() error {
		r.look(of[id], content)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := keep(ctx, tx, free, of); err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for name, id := range idOf {
		if of[id] == nil {
			held[name] = true
		}
	}
	return held, nil
}

func keep(ctx context.Context, tx pgx.Tx, ids []string, of map[string]*texts) error {
	var assets, hosts []string
	var addresses, firsts, seconds []int64
	var repeats []int16
	for _, id := range ids {
		placed := map[pointer]bool{}
		for _, address := range slices.Sorted(maps.Keys(of[id].found)) {
			p := of[id].found[address]
			again := int16(0)
			for _, place := range []pointer{{host: p.host}, {host: p.host, first: p.first, address: 1}, {host: p.host, first: p.first, second: p.second, address: 2}} {
				if placed[place] {
					again++
				}
				placed[place] = true
			}
			assets, hosts, repeats = append(assets, id), append(hosts, p.host), append(repeats, again)
			addresses, firsts, seconds = append(addresses, p.address), append(firsts, p.first), append(seconds, p.second)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM asset_web_addresses p WHERE asset_id = ANY($1) AND NOT EXISTS (SELECT 1 FROM unnest($2::text[], $3::bigint[]) s(asset, address) WHERE s.asset = p.asset_id AND s.address = p.address)`, ids, assets, addresses); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO asset_web_addresses AS p (asset_id, address, first, second, host, repeats) SELECT * FROM unnest($1::text[], $2::bigint[], $3::bigint[], $4::bigint[], $5::text[], $6::smallint[])
		ON CONFLICT (asset_id, address) DO UPDATE SET repeats = EXCLUDED.repeats WHERE p.repeats <> EXCLUDED.repeats`, assets, addresses, firsts, seconds, hosts, repeats)
	return err
}

// own are the addresses an asset itself is at, which point nowhere else. Plugins say so in two of three ways: as a link, as the url in the metadata, and by an address that holds what the asset is called in its MRN. One alone may be a pointer: a dashboard names a table, and a data source has the url of a database. What a person added as a link is never one.
func (r *Reader) own(mrn, name, page string, links, byPeople []string) map[int64]bool {
	const isURL, isLink, isCalled = 1, 2, 4
	signs := map[int64]int{}
	called := calledIn(mrn, name)
	for i, address := range append([]string{page}, links...) {
		p, ok := r.pointer(strings.TrimSpace(address))
		if !ok {
			continue
		}
		if i == 0 {
			signs[p.address] |= isURL
		} else {
			signs[p.address] |= isLink
		}
		if holds(address, called) {
			signs[p.address] |= isCalled
		}
	}
	own := map[int64]bool{}
	for address, s := range signs {
		own[address] = s != isURL && s != isLink && s != isCalled
	}
	for _, address := range byPeople {
		if p, ok := r.pointer(strings.TrimSpace(address)); ok {
			delete(own, p.address)
		}
	}
	return own
}

// plain is a text in lower case with nothing but letters and digits.
func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, text)
}

// calledIn is what an asset is called at its source: its name and the last parts of its MRN.
func calledIn(mrn, name string) []string {
	path := mrn[strings.LastIndexByte(mrn, '/')+1:]
	out := []string{plain(name), plain(path)}
	for _, part := range strings.Split(path, ".") {
		out = append(out, plain(part))
	}
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

// holds reports whether a part of an address is what an asset is called, or ends with it where that is long, as in a page's title followed by its number.
func holds(address string, called []string) bool {
	_, rest, _ := strings.Cut(address, "://")
	_, path, _ := strings.Cut(rest, "/")
	if unescaped, err := url.PathUnescape(path); err == nil {
		path = unescaped
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return strings.ContainsRune("/?#&=", r) }) {
		part = plain(part)
		if part != "" && slices.ContainsFunc(called, func(c string) bool { return part == c || len(c) >= 6 && strings.HasSuffix(part, c) }) {
			return true
		}
	}
	return false
}
