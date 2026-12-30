package suggest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/safetext"
)

// The kinds of a fact found in a file of a repository, as the plugins that read repositories call them. A driver in a package list or the name of a variable is too little to suggest a source, so neither is here.
const (
	inFileName = "file"
	inImage    = "image"
	inURL      = "url"
	inAdapter  = "adapter"
	inChart    = "chart"
	inProvider = "terraform_provider"
	inResource = "terraform_resource"
)

// repository is what a clue keeps of a repository: its name and what its files name.
type repository struct {
	Name  string `json:"name"`
	Facts []fact `json:"facts"`
}

// fact is one thing a file names. Whoever may write to the repository wrote it.
type fact struct {
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	SeenIn string `json:"seen_in"`
}

const (
	maxFacts      = 100
	maxFactLength = 200
)

// readRepositories saves what the files of a pipeline's repositories name. A repository whose files could not be read this time keeps what was known.
func readRepositories(ctx context.Context, tx pgx.Tx, schedule, writer string) error {
	rows, err := tx.Query(ctx, `
		SELECT c.asset_id, COALESCE(c.fields->>'name', ''), COALESCE(c.fields->'metadata'->'source_clues', '[]'), COALESCE((c.fields->'metadata'->'source_clues_unread') = 'true', false)
		FROM asset_contributions c
		JOIN assets a ON a.id = c.asset_id
		WHERE c.writer = $1 AND c.fields->>'type' = 'Repository'`, writer)
	if err != nil {
		return fmt.Errorf("reading repositories: %w", err)
	}
	unread := []string{}
	found := map[string]repository{}
	for rows.Next() {
		var asset, name string
		var data []byte
		var wait bool
		if err := rows.Scan(&asset, &name, &data, &wait); err != nil {
			rows.Close()
			return fmt.Errorf("reading a repository: %w", err)
		}
		if wait {
			unread = append(unread, asset)
			continue
		}
		var all []json.RawMessage
		// One asset in another shape is no reason to lose the rest, and neither is one fact.
		if err := json.Unmarshal(data, &all); err != nil {
			log.Debug().Err(err).Str("asset_id", asset).Msg("A repository is not read for clues")
			continue
		}
		facts := []fact{}
		for _, one := range all {
			var f fact
			if json.Unmarshal(one, &f) == nil && f.usable() && len(facts) < maxFacts {
				facts = append(facts, f)
			}
		}
		if len(facts) > 0 {
			found[asset] = repository{Name: safetext.Truncate(safetext.Line(name), maxFactLength), Facts: facts}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading repositories: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM source_clues WHERE schedule_id = $1 AND NOT (kind = 'repository' AND asset_id = ANY($2))`, schedule, unread); err != nil {
		return fmt.Errorf("removing old clues: %w", err)
	}
	batch := &pgx.Batch{}
	for asset, r := range found {
		facts, err := json.Marshal(r)
		if err != nil {
			return fmt.Errorf("encoding a clue: %w", err)
		}
		batch.Queue(`INSERT INTO source_clues (schedule_id, asset_id, kind, thing, facts) VALUES ($1, $2, 'repository', $3, $4) ON CONFLICT DO NOTHING`, schedule, asset, "repository:"+asset, facts)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("saving clues: %w", err)
	}
	return nil
}

// allowed is what a value and a path may consist of. A plugin sends no more than that, and Marmot takes no more from it.
var allowed = regexp.MustCompile(`^[A-Za-z0-9@._/:+-]+$`)

func (f fact) usable() bool {
	return slices.Contains([]string{inFileName, inImage, inURL, inAdapter, inChart, inProvider, inResource}, f.Kind) &&
		len(f.Value) <= maxFactLength && allowed.MatchString(f.Value) && len(f.SeenIn) <= maxFactLength && allowed.MatchString(f.SeenIn)
}

// named is what the files of all repositories say of one plugin.
type named struct {
	repositories map[string]bool
	// first is the best place to point at.
	first  mention
	places map[string]*place
}

// place is an address and the repositories that name it.
type place struct {
	first        mention
	repositories map[string]bool
}

// mention is a fact in its repository.
type mention struct {
	fact
	repository string
}

// fromFiles returns one suggestion for each plugin that the files of repositories name and that nothing else is known of. What it says of an address counts only the repositories that name that address. A file tells that a kind of source is in use and seldom which one, so a plugin that is connected or already offered is left alone.
func (r recogniser) fromFiles(in input, known map[string]bool) []Suggestion {
	all := map[string]*named{}
	for _, repo := range in.repositories {
		// Beside Marmot in a Compose folder, a PostgreSQL is likely the one that Marmot keeps its catalog in.
		ownFolders := map[string]bool{}
		for _, f := range repo.Facts {
			if f.Kind == inImage && (container{Image: f.Value}).isMarmot() {
				ownFolders[path.Dir(f.SeenIn)] = true
			}
		}
		for _, f := range repo.Facts {
			id := r.namedBy(f)
			if id == "" || known[id] || in.ignored[pluginKey(id)] || id == "postgresql" && f.Kind == inImage && ownFolders[path.Dir(f.SeenIn)] {
				continue
			}
			n := all[id]
			if n == nil {
				n = &named{repositories: map[string]bool{}, places: map[string]*place{}}
				all[id] = n
			}
			m := mention{f, repo.Name}
			n.repositories[repo.Name] = true
			if at := r.placeOf(id, f); at != "" {
				if n.places[at] == nil {
					n.places[at] = &place{first: m, repositories: map[string]bool{}}
				}
				p := n.places[at]
				p.repositories[repo.Name] = true
				if m.before(p.first) {
					p.first = m
				}
			}
			if n.first.repository == "" || m.before(n.first) {
				n.first = m
			}
		}
	}
	out := make([]Suggestion, 0, len(all))
	for id, n := range all {
		s := Suggestion{ID: idOf(pluginKey(id)), key: pluginKey(id), PluginID: id, Name: id, Config: map[string]any{}, rank: filesLast + r.rank(id)}
		// Of two addresses nothing says which is the one in use.
		if len(n.places) == 1 {
			for at, p := range n.places {
				if !slices.ContainsFunc(in.own, func(a address) bool { return a.String() == at }) {
					s.Address, s.Config, n.first, n.repositories = at, r.settingsFor(id, at), p.first, p.repositories
				}
			}
		}
		s.Seen = Seen{Kind: "file", Name: n.first.SeenIn, Host: n.first.repository, Others: len(n.repositories) - 1}
		if summary := r.manifest.Plugins[id].Summary; summary != nil {
			s.Name, s.Icon = summary.Name, summary.Icon
		}
		out = append(out, s)
	}
	return out
}

// filesLast puts what only a file names after everything that was seen running.
const filesLast = 10

func pluginKey(id string) string { return "plugin:" + id }

func (m mention) before(other mention) bool {
	return cmp.Or(cmp.Compare(m.repository, other.repository), cmp.Compare(m.SeenIn, other.SeenIn)) < 0
}

// namedBy returns the plugin a fact speaks of, or "" for none and for a doubt between two.
func (r recogniser) namedBy(f fact) string {
	if f.Kind == inImage {
		id, _ := r.plugin(container{Image: f.Value})
		return id
	}
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(r.declarations)) {
		d, is := r.declarations[id], false
		switch f.Kind {
		case inFileName:
			is = slices.Contains(d.Files, f.Value)
		case inURL:
			scheme, _, _ := strings.Cut(f.Value, "://")
			is = slices.Contains(d.Schemes, scheme)
		case inAdapter:
			is = slices.Contains(d.Schemes, f.Value)
		case inChart:
			is = slices.Contains(d.Charts, f.Value)
		case inProvider:
			is = slices.Contains(d.Providers, f.Value)
		case inResource:
			is = slices.Contains(d.Resources, f.Value)
		}
		if is {
			ids = append(ids, id)
		}
	}
	if len(ids) != 1 {
		return ""
	}
	return ids[0]
}

// placeOf returns the address a fact gives for a plugin that takes one, or "". A name without a dot is one of a Compose file or somebody's own machine, unless the plugin asks for an account.
func (r recogniser) placeOf(id string, f fact) string {
	settings, port := r.declarations[id].Settings, r.declarations[id].Port
	if f.Kind != inURL || len(settings.Names()) == 0 {
		return ""
	}
	u, err := url.Parse(f.Value)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return ""
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	if settings.Account != "" {
		host = strings.TrimSuffix(strings.TrimSuffix(host, ".snowflakecomputing.com"), ".SNOWFLAKECOMPUTING.COM")
		if !accountName.MatchString(host) || onlyNearby.MatchString(host) || numbers.MatchString(host) {
			return ""
		}
		return host
	}
	if !hostName.MatchString(host) || onlyNearby.MatchString(host) {
		return ""
	}
	if u.Port() != "" {
		n, err := strconv.Atoi(u.Port())
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
		port = n
	}
	if port == 0 || slices.Contains(r.declarations[id].OtherPorts, port) {
		return ""
	}
	return address{host, port}.String()
}

var (
	// hostName has a dot and ends in a word, which no form of an IP address does.
	hostName    = regexp.MustCompile(`(?i)^(?:[a-z0-9](?:[a-z0-9_-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])$`)
	accountName = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9._-]{0,150}[a-z0-9])?$`)
	numbers     = regexp.MustCompile(`^[0-9.]+$`)
	// onlyNearby are names that mean something else, or nothing, on another machine: this one, those Docker gives out and the services of a cluster.
	onlyNearby = regexp.MustCompile(`(?i)(?:^|\.)localhost(?:$|\.)|\.(?:localdomain|local|svc|test|invalid|example)$|\.(?:docker|containers)\.internal$|\.svc\.cluster\.`)
)

func (r recogniser) settingsFor(id, at string) map[string]any {
	settings := r.declarations[id].Settings
	if settings.Account != "" {
		return map[string]any{settings.Account: at}
	}
	host, port, err := net.SplitHostPort(at)
	n, bad := strconv.Atoi(port)
	if err != nil || bad != nil {
		return map[string]any{}
	}
	return settings.For(host, n)
}
