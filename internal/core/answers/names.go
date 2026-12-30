package answers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// maxNamesakes is how many things of one name are looked at to tell whether they belong together. With more of them the answer asks which is meant.
	maxNamesakes = 50
	maxNear      = 5
	// maxClimb is how many levels of containers two things of one name may be apart and still be one inside the other.
	maxClimb = 10
	// maxName is how long a name to look for may be, and maxNearName one for which names like it are looked for, which takes a comparison with each
	maxName     = 10000
	maxNearName = 500
)

// find returns the things a question is about. A name that is no thing's own returns none, with the names near it; one that several unrelated things have returns them all and says so.
func (r *reader) find(ctx context.Context, about string) (found []node, ask bool, near []node, err error) {
	about = strings.TrimSpace(about)
	if about == "" || len(about) > maxName || strings.ContainsRune(about, 0) || !utf8.ValidString(about) {
		return nil, false, nil, nil
	}
	if _, err := uuid.Parse(about); err == nil {
		found, err = r.nodes(ctx, `SELECT `+nodeColumns+` FROM assets a WHERE a.id = $1 AND `+r.open("a")+` ORDER BY a.id LIMIT $2 OFFSET $3`, 1, strings.ToLower(about))
		return found, false, nil, err
	}
	if strings.Contains(about, "://") {
		// An MRN it used to have answers too
		found, err = r.nodes(ctx, `SELECT `+nodeColumns+` FROM assets a WHERE a.mrn = marmot_resolve_asset_mrn($1) AND `+r.open("a")+` ORDER BY a.id LIMIT $2 OFFSET $3`, 1, about)
		return found, false, nil, err
	}
	named, err := r.nodes(ctx, `
		SELECT `+nodeColumns+` FROM search_index i JOIN assets a ON a.id = i.entity_id
		WHERE i.type = 'asset' AND (lower(i.name) = lower($1) OR `+lastName+` = lower($1)) AND `+r.open("a")+`
		ORDER BY a.mrn, a.id LIMIT $2 OFFSET $3`, maxNamesakes+1, about)
	if err != nil {
		return nil, false, nil, err
	}
	switch {
	case len(named) == 0 && len(about) > maxNearName:
		return nil, false, nil, nil
	case len(named) == 0:
		near, err = r.nodes(ctx, `
			SELECT `+nodeColumns+` FROM search_index i JOIN assets a ON a.id = i.entity_id
			WHERE i.type = 'asset' AND $1 <% i.name AND `+r.open("a")+`
			ORDER BY similarity(i.name, $1) DESC, a.mrn, a.id LIMIT $2 OFFSET $3`, maxNear, about)
		if errors.Is(err, errLate) {
			// That nothing has the name is known by now
			err = nil
		}
		return nil, false, near, err
	case len(named) == 1:
		return named, false, nil, nil
	case len(named) > maxNamesakes:
		return named, true, nil, nil
	}
	family, err := r.family(ctx, named)
	// What took long may be hidden, so one who asks is shown the names and never told of the time
	if err != nil && !errors.Is(err, errLate) {
		return nil, false, nil, err
	}
	if family == nil {
		return named, true, nil, nil
	}
	return family, false, nil, nil
}

// lastName is the last part of a name such as shop.public.orders or acme/orders, as idx_search_index_last_name has it.
const lastName = `lower(regexp_replace(i.name, '^.*[/.]', ''))`

// nodes reads the first of some assets that the viewer sees. The SQL takes a limit and an offset as its last two arguments.
func (r *reader) nodes(ctx context.Context, sql string, want int, arg string) ([]node, error) {
	var out []node
	page := max(want, 20)
	if !r.all {
		// Of those it reads for them many may be hidden, and each page sorts all of them anew
		page = max(want, r.limits.page)
	}
	for offset := 0; ; offset += page {
		var got node
		var read []node
		if err := r.query(ctx, sql, []any{arg, page, offset}, got.columns(), func() {
			read = append(read, got)
			got.providers = nil
		}); err != nil {
			if offset > 0 && errors.Is(err, errLate) {
				// Only hidden things make it read a second page, so that it took too long is not told
				return out, nil
			}
			return nil, fmt.Errorf("finding what a question is about: %w", err)
		}
		seen, err := r.visible(ctx, read)
		if err != nil {
			return nil, err
		}
		for _, n := range read {
			if seen[n.id] {
				if out = append(out, n); len(out) == want {
					return out, nil
				}
			}
		}
		if len(read) < page {
			return out, nil
		}
	}
}

// family returns things of one name with the outermost first when each is a part of another, is put there by it or is what it leads to. It returns none when any of them stands apart.
func (r *reader) family(ctx context.Context, named []node) ([]node, error) {
	index := map[string]int{}
	group := make([]int, len(named))
	for i, n := range named {
		index[n.mrn], group[i] = i, i
	}
	join := func(a, b int) {
		if from, to := group[a], group[b]; from != to {
			for i := range group {
				if group[i] == from {
					group[i] = to
				}
			}
		}
	}
	inside := make([]int, len(named))
	for i, n := range named {
		at, met := []node{n}, map[string]bool{n.mrn: true}
		for level := 0; level < maxClimb && len(at) > 0; level++ {
			var next []node
			if err := r.links(ctx, at, fromTarget, holders, false, func(l link) bool {
				if !met[l.far.mrn] && !passesBy(l.relation, l.near) {
					met[l.far.mrn] = true
					next = append(next, l.far)
					if j, ok := index[l.far.mrn]; ok {
						join(i, j)
						inside[i]++
					}
				}
				return len(met) <= maxNamesakes
			}); err != nil {
				return nil, err
			}
			at = next
		}
	}
	for _, g := range group {
		if g != group[0] {
			return nil, nil
		}
	}
	order := make([]int, len(named))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return inside[a] - inside[b] })
	out := make([]node, len(named))
	for i, o := range order {
		out[i] = named[o]
	}
	return out, nil
}

// holders are the relations whose source has the target in it, puts it there or leads to it.
var holders = []string{"CONTAINS", "DEPLOYS", "EXPOSES"}

// passesBy reports whether a thing is put somewhere without what is in it coming along: a namespace that one release makes holds what others put there.
func passesBy(relation string, target node) bool {
	return meaningOf(relation, node{}, target) == installs && strings.EqualFold(target.kind, "Namespace")
}
