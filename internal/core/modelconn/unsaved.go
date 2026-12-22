package modelconn

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// unsavedTestTTL is how long the test of unsaved settings can still be recorded when they are saved.
const unsavedTestTTL = 30 * time.Minute

// unsavedTests remembers what the latest test of settings nobody had saved yet found, so that saving exactly those settings shows the test. It is in memory: with several replicas, one that did not run the test shows the connection as not tested.
type unsavedTests struct {
	mu   sync.Mutex
	byID map[[sha256.Size]byte]unsavedTest
}

type unsavedTest struct {
	at  time.Time
	res TestResult
}

// settingsID identifies normalised settings together with the API key in use, without keeping the key. Every field counts, so any change makes it another connection than the one tested.
func settingsID(in Input, key string) [sha256.Size]byte {
	in.APIKey, in.ClearAPIKey = &key, false
	b, _ := json.Marshal(in) //nolint:errcheck,gosec // strings and checked numbers always marshal, and the key leaves here only as part of the hash
	return sha256.Sum256(b)
}

func (u *unsavedTests) remember(in Input, key string, res TestResult) {
	now := time.Now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.byID == nil {
		u.byID = map[[sha256.Size]byte]unsavedTest{}
	}
	for id, t := range u.byID {
		if now.Sub(t.at) > unsavedTestTTL {
			delete(u.byID, id)
		}
	}
	u.byID[settingsID(in, key)] = unsavedTest{at: now, res: res}
}

// take returns the test of these settings and forgets it.
func (u *unsavedTests) take(in Input, key string) (unsavedTest, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	id := settingsID(in, key)
	t, ok := u.byID[id]
	delete(u.byID, id)
	return t, ok && time.Since(t.at) <= unsavedTestTTL
}

func (u *unsavedTests) empty() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.byID) == 0
}

// keepTest records on saved, which was stored from in, the test of exactly those settings and key when there is one. The connection is saved either way, so a failure here only leaves it shown as not tested.
func (s *Service) keepTest(ctx context.Context, in Input, saved Connection) *Connection {
	if s.unsaved.empty() {
		return &saved
	}
	key, err := s.key(ctx, saved.ID)
	if err != nil {
		log.Warn().Err(err).Str("model", saved.ID).Msg("Could not record the test of a model connection")
		return &saved
	}
	t, ok := s.unsaved.take(in, key)
	if !ok {
		return &saved
	}
	// updated_at still being that of this save means neither the settings nor the key read above changed since
	c, err := scan(s.db.QueryRow(ctx, `UPDATE model_connections SET last_test_at = $3, last_test_ok = $4, last_test_message = $5
		WHERE id = $1 AND updated_at = $2 AND last_test_at IS NULL RETURNING `+selectColumns, saved.ID, saved.UpdatedAt, t.at, t.res.OK, recorded(t.res)))
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			log.Warn().Err(err).Str("model", saved.ID).Msg("Could not record the test of a model connection")
		}
		return &saved
	}
	c.NameConflict = saved.NameConflict
	return &c
}
