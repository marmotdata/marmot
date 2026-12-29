package ownership

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// ownerSettings are the metadata keys a source names owners under, in lower case and without separators. No other metadata is looked at.
var ownerSettings = map[string]bool{"owner": true, "owners": true, "ownedby": true, "owneremail": true, "owneremails": true, "ownername": true, "ownernames": true, "ownerusername": true}

func setting(key string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(key))
}

// Accounts are the closed accounts among some names a source gives.
type Accounts struct {
	// names are the full names of the accounts each username or address stands for
	names  map[string][]string
	unread bool
}

// Querier is what reads accounts, a connection pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ClosedAmong finds which of names are exactly the username or address of closed accounts and of no open one. Where that can't be read every name counts as closed, so that none is told unchecked.
func ClosedAmong(ctx context.Context, db Querier, names []string) Accounts {
	if len(names) == 0 {
		return Accounts{}
	}
	a := Accounts{names: map[string][]string{}}
	rows, err := db.Query(ctx, `
		SELECT named.n, array_agg(lower(u.name))
		FROM (
			SELECT lower(username) AS n, id FROM users WHERE lower(username) = ANY($1)
			UNION
			SELECT lower(provider_email), user_id FROM user_identities WHERE lower(provider_email) = ANY($1)
		) named JOIN users u ON u.id = named.id
		GROUP BY named.n
		HAVING bool_and(`+ClosedSQL+`)`, names)
	if err == nil {
		var name string
		var full []string
		_, err = pgx.ForEachRow(rows, []any{&name, &full}, func() error {
			a.names[name] = full
			return nil
		})
	}
	if err != nil {
		log.Warn().Err(err).Msg("Could not read which accounts are closed, so no owner a source names is told")
		return Accounts{unread: true}
	}
	return a
}

// None is whether no account is known to be closed, so that nothing need be left out.
func (a Accounts) None() bool { return len(a.names) == 0 && !a.unread }

// Has is whether name is one of the closed accounts.
func (a Accounts) Has(name string) bool {
	_, ok := a.names[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// NamesIn are the names in the owner settings of metadata, in lower case.
func NamesIn(metadata map[string]any) []string {
	var out []string
	for key, v := range metadata {
		if ownerSettings[setting(key)] {
			without(plain(v), func(person string) bool {
				out = append(out, strings.ToLower(person), address(person))
				return false
			})
		}
	}
	return out
}

// Without is metadata whose owner settings leave out the closed accounts, and what the source calls them beside their address.
func (a Accounts) Without(metadata map[string]any) map[string]any {
	gone := map[string]bool{}
	for _, name := range NamesIn(metadata) {
		if full, ok := a.names[name]; ok {
			gone[name] = true
			for _, n := range full {
				gone[n] = true
			}
		}
	}
	return drop(metadata, func(person string) bool {
		return a.unread || gone[strings.ToLower(person)] || gone[address(person)]
	})
}

// WithoutNames is metadata whose owner settings leave out names.
func WithoutNames(metadata map[string]any, names []string) map[string]any {
	gone := map[string]bool{}
	for _, n := range names {
		gone[strings.ToLower(strings.TrimSpace(n))] = true
	}
	return drop(metadata, func(person string) bool { return gone[strings.ToLower(person)] })
}

func drop(metadata map[string]any, gone func(person string) bool) map[string]any {
	out := maps.Clone(metadata)
	dropped, listed := false, false
	for key, v := range metadata {
		if !ownerSettings[setting(key)] {
			continue
		}
		left, changed := without(plain(v), gone)
		switch {
		case changed && left == nil:
			delete(out, key)
		case changed:
			out[key] = left
		}
		dropped = dropped || changed
		listed = listed || setting(key) == "owners" && (!changed || left != nil)
	}
	if !dropped {
		return metadata
	}
	if !listed {
		// Where the owners came from says that there were some
		maps.DeleteFunc(out, func(key string, _ any) bool { return setting(key) == "ownersfrom" })
	}
	return out
}

// without is a value of an owner setting less the people who are gone, and nil where that is all of it. An object is one person, unless it holds lists of them.
func without(v any, gone func(person string) bool) (left any, changed bool) {
	switch v := v.(type) {
	case string:
		people := peopleIn(v)
		kept := slices.DeleteFunc(slices.Clone(people), gone)
		if len(kept) == len(people) {
			return v, false
		}
		if len(kept) == 0 {
			return nil, true
		}
		return strings.Join(kept, ", "), true
	case []any:
		out := make([]any, 0, len(v))
		for _, e := range v {
			l, c := without(e, gone)
			changed = changed || c
			if !c || l != nil {
				out = append(out, l)
			}
		}
		if changed && len(out) == 0 {
			return nil, true
		}
		return out, changed
	case map[string]any:
		out, one := make(map[string]any, len(v)), false
		for key, e := range v {
			l, c := without(e, gone)
			changed = changed || c
			if !c || l != nil {
				out[key] = l
			}
			if _, text := e.(string); text && c && l == nil {
				one = true
			}
		}
		if one || changed && len(out) == 0 {
			return nil, true
		}
		return out, changed
	}
	return v, false
}

// peopleIn splits a text that names several people, as Airflow writes a DAG's owners. A comma in the name before one address splits nothing.
func peopleIn(s string) []string {
	before, _, addressed := strings.Cut(s, "<")
	if addressed && strings.Count(s, "<") == 1 && strings.HasSuffix(strings.TrimSpace(s), ">") && !strings.Contains(before, "@") {
		return []string{strings.TrimSpace(s)}
	}
	var out []string
	for _, person := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' }) {
		if person = strings.TrimSpace(person); person != "" {
			out = append(out, person)
		}
	}
	return out
}

// address is what stands for a person in lower case: the address in "Name <address>", and otherwise all of it.
func address(person string) string {
	if i := strings.LastIndex(person, "<"); i >= 0 && strings.HasSuffix(person, ">") {
		person = person[i+1 : len(person)-1]
	}
	return strings.ToLower(strings.TrimSpace(person))
}

// plain is v in the types JSON is read as.
func plain(v any) any {
	switch v.(type) {
	case nil, string, []any, map[string]any:
		return v
	}
	var out any
	if raw, err := json.Marshal(v); err != nil || json.Unmarshal(raw, &out) != nil {
		return v
	}
	return out
}
