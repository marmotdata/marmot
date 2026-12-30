package suggest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/webaddresses"
	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

const (
	// leastThings and leastAddresses are how many assets have to point into one place of a plugin, and at how many different addresses, before connecting it is worth a word. Fewer for a small catalog would let the images of one vendor through: 10 containers built from its code are all that points anywhere on many a home server.
	leastThings    = 25
	leastAddresses = 5
	// stale is after how long without an asset read or changed what it points at says nothing of today.
	stale = 180 * 24 * time.Hour

	// CountEvery is how often what assets point at is counted again.
	CountEvery = time.Hour
	// CountAfter is how long after a start that is done first.
	CountAfter = 5 * time.Minute

	// week is the time in which only so many new requests come up, more of them while a Marmot is new.
	week         = 7 * 24 * time.Hour
	newFor       = 14 * 24 * time.Hour
	perWeek      = 1
	perWeekAtNew = 5

	// wouldHelpKey is the setting that holds the request, so that Home reads one row.
	wouldHelpKey = "suggest.would_help"
)

// WouldHelp is a source that nobody has connected and that the things in the catalog point at again and again.
type WouldHelp struct {
	// ID is what DELETE /ingestion/suggestions/{id} takes, which stops it for everyone and for good.
	ID       string `json:"id" example:"5f2b8c0d1e3a4b69"`
	PluginID string `json:"plugin_id" example:"googledrive"`
	Name     string `json:"name" example:"Google Drive"`
	// Things is how many assets point there, and From what those are from where two providers at most hold them all.
	Things int      `json:"things" example:"340"`
	From   []string `json:"from,omitempty" example:"Jira"`
	// Hosts are where they point, without the name of an account.
	Hosts []string `json:"hosts" example:"docs.google.com"`
	// Readable is at how many different addresses of a form that the plugin reads. It is the most that connecting it can bring.
	Readable int `json:"readable" example:"212"`
} // @name SourceWouldHelp

// Pointers tells what the assets of the catalog point at.
type Pointers interface {
	Declared(ctx context.Context, declared map[string][]recognise.Address, things, addresses int) ([]webaddresses.Pointed, error)
	Beside(ctx context.Context, p webaddresses.Pointed) (webaddresses.Beside, error)
}

// WithPointers has sources requested that the catalog points at.
func (s *Service) WithPointers(p Pointers) *Service {
	s.pointers = p
	return s
}

// undoubted are the forms of addresses by plugin, without those that two plugins declare: which of them to name is a doubt, and a doubt is no suggestion.
func undoubted(declared map[string]*recognise.Declaration) map[string][]recognise.Address {
	all := map[string][]recognise.Address{}
	for id, d := range declared {
		if forms, err := d.Forms(); err == nil && len(forms) > 0 {
			all[id] = forms
		}
	}
	out := map[string][]recognise.Address{}
	for id, forms := range all {
		for _, form := range forms {
			doubt := false
			for other, theirs := range all {
				doubt = doubt || other != id && slices.ContainsFunc(theirs, form.Overlaps)
			}
			if !doubt {
				out[id] = append(out[id], form)
			}
		}
	}
	return out
}

// request is what is stored of it.
type request struct {
	WouldHelp *WouldHelp `json:"would_help"`
	// Opened is when each plugin was first asked for, so that new ones come up seldom.
	Opened    map[string]time.Time `json:"opened"`
	CountedAt time.Time            `json:"counted_at"`
}

// Count works out anew what to ask for: the request that stands, while it still holds, or else the best that nothing speaks against. Run it on one server at a time.
func (s *Service) Count(ctx context.Context) error {
	if s.pointers == nil || len(s.addresses) == 0 {
		return nil
	}
	var stored []byte
	var now, since time.Time
	if err := s.db.QueryRow(ctx, `SELECT (SELECT value FROM instance_settings WHERE key = $1), now(), COALESCE((SELECT min(created_at) FROM users), now())`, wouldHelpKey).Scan(&stored, &now, &since); err != nil {
		return fmt.Errorf("reading what was asked for: %w", err)
	}
	was := request{}
	if stored != nil {
		if err := json.Unmarshal(stored, &was); err != nil {
			log.Warn().Err(err).Msg("What was asked for can't be read and is worked out anew")
			was = request{}
		}
	}
	// Each server has a clock of its own for this
	if now.Sub(was.CountedAt) < CountEvery*9/10 {
		return nil
	}
	next, err := s.next(ctx, was, now, since)
	if errors.Is(err, webaddresses.ErrNotRead) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, wouldHelpKey, next); err != nil {
		return fmt.Errorf("keeping what to ask for: %w", err)
	}
	return nil
}

func (s *Service) next(ctx context.Context, was request, now, since time.Time) (request, error) {
	next := request{Opened: maps.Clone(was.Opened), CountedAt: now}
	if next.Opened == nil {
		next.Opened = map[string]time.Time{}
	}
	open, err := s.open(ctx)
	if err != nil || len(open) == 0 {
		return next, err
	}
	found, err := s.pointers.Declared(ctx, open, leastThings, leastAddresses)
	if err != nil {
		return next, err
	}
	// The one that stands goes on, so that nobody finds another each time they look
	slices.SortStableFunc(found, func(a, b webaddresses.Pointed) int {
		stands := func(p webaddresses.Pointed) int {
			if was.WouldHelp != nil && p.Plugin == was.WouldHelp.PluginID {
				return 0
			}
			return 1
		}
		return stands(a) - stands(b)
	})
	lately, most := 0, perWeek
	for _, at := range next.Opened {
		if now.Sub(at) < week {
			lately++
		}
	}
	if now.Sub(since) < newFor {
		most = perWeekAtNew
	}
	for _, p := range found {
		if _, before := next.Opened[p.Plugin]; !before && lately >= most {
			continue
		}
		b, err := s.pointers.Beside(ctx, p)
		if err != nil {
			return next, err
		}
		if now.Sub(b.Lately) > stale {
			continue
		}
		if _, before := next.Opened[p.Plugin]; !before {
			next.Opened[p.Plugin] = now
		}
		next.WouldHelp = &WouldHelp{ID: idOf(pluginKey(p.Plugin)), PluginID: p.Plugin, Name: p.Plugin, Things: p.Things, Hosts: b.Hosts, Readable: p.Addresses}
		if len(b.Providers) <= 2 {
			next.WouldHelp.From = b.Providers
		}
		if summary := s.known.manifest.Plugins[p.Plugin].Summary; summary != nil {
			next.WouldHelp.Name = summary.Name
		}
		break
	}
	return next, nil
}

// open are the forms of the plugins that nobody has connected or refused.
func (s *Service) open(ctx context.Context) (map[string][]recognise.Address, error) {
	connected, err := s.pipelines(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT thing, COALESCE(facts->>'plugin', '') FROM source_clues WHERE kind = 'ignored'`)
	if err != nil {
		return nil, fmt.Errorf("reading what is ignored: %w", err)
	}
	refused := map[string]bool{}
	var thing, plugin string
	if _, err := pgx.ForEachRow(rows, []any{&thing, &plugin}, func() error {
		refused[thing], refused[pluginKey(plugin)] = true, true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading what is ignored: %w", err)
	}
	open := maps.Clone(s.addresses)
	maps.DeleteFunc(open, func(id string, _ []recognise.Address) bool {
		return refused[pluginKey(id)] || slices.ContainsFunc(connected, func(p pipeline) bool { return p.plugin == id })
	})
	return open, nil
}

// WouldHelp returns the source to ask for now, or nil. It reads what was counted last, unless that was long ago and may no longer hold, and what was connected or refused since is gone at once. It checks no rights: it tells of the whole catalog, so the caller makes sure that the person may connect a source and that no asset is closed to them.
func (s *Service) WouldHelp(ctx context.Context) (*WouldHelp, error) {
	var stored []byte
	err := s.db.QueryRow(ctx, `
		SELECT s.value->'would_help' FROM instance_settings s, LATERAL (SELECT s.value->'would_help'->>'plugin_id' AS id) p
		WHERE s.key = $1 AND p.id IS NOT NULL AND (s.value->>'counted_at')::timestamptz > now() - interval '1 day'
			AND NOT EXISTS (SELECT 1 FROM ingestion_schedules WHERE plugin_id = p.id)
			AND NOT EXISTS (SELECT 1 FROM source_clues WHERE kind = 'ignored' AND (thing = 'plugin:' || p.id OR facts->>'plugin' = p.id))`, wouldHelpKey).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading what would help: %w", err)
	}
	var out *WouldHelp
	if err := json.Unmarshal(stored, &out); err != nil {
		return nil, fmt.Errorf("decoding what would help: %w", err)
	}
	return out, nil
}
