package modelconn

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/crypto"
)

// Service keeps model connections and resolves which model answers a request.
type Service struct {
	db        *pgxpool.Pool
	settings  settings.Store
	encryptor *crypto.Encryptor

	mu       sync.RWMutex
	provided []Provided
}

// NewService keeps connections in db. encryptor may be nil, in which case connections without an API key still work and saving a key is refused.
func NewService(db *pgxpool.Pool, store settings.Store, encryptor *crypto.Encryptor) *Service {
	return &Service{db: db, settings: store, encryptor: encryptor}
}

// AddProvided lists connections that Marmot's configuration or a distribution supplies. Their ids must not be UUIDs, so they can never collide with a stored connection.
func (s *Service) AddProvided(p ...Provided) error {
	for _, c := range p {
		if _, err := uuid.Parse(c.Connection.ID); err == nil || c.Connection.ID == "" || c.Build == nil {
			return fmt.Errorf("a provided connection needs an id that is not a UUID and a Build function")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range p {
		c.Connection.ReadOnly = true
		s.provided = append(s.provided, c)
	}
	return nil
}

func (s *Service) providedByID(id string) (Provided, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.provided {
		if p.Connection.ID == id {
			return p, true
		}
	}
	return Provided{}, false
}

const selectColumns = `id, name, protocol, base_url, model, context_tokens, max_output_tokens, effort,
	input_price_per_mtok::float8, output_price_per_mtok::float8, api_key_encrypted IS NOT NULL,
	last_test_at, last_test_ok, last_test_message, created_by, created_at, updated_at`

func scan(row pgx.Row) (Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.Name, &c.Protocol, &c.BaseURL, &c.Model, &c.ContextTokens, &c.MaxOutputTokens, &c.Effort,
		&c.InputPricePerMTok, &c.OutputPricePerMTok, &c.HasAPIKey,
		&c.LastTestAt, &c.LastTestOK, &c.LastTestMessage, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

// List returns every connection, provided ones first, then stored ones by name.
func (s *Service) List(ctx context.Context) ([]Connection, error) {
	s.mu.RLock()
	out := make([]Connection, 0, len(s.provided))
	for _, p := range s.provided {
		out = append(out, p.Connection)
	}
	s.mu.RUnlock()
	rows, err := s.db.Query(ctx, `SELECT `+selectColumns+` FROM model_connections ORDER BY lower(name)`)
	if err != nil {
		return nil, fmt.Errorf("listing model connections: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("reading a model connection: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Get returns one connection.
func (s *Service) Get(ctx context.Context, id string) (*Connection, error) {
	if p, ok := s.providedByID(id); ok {
		c := p.Connection
		return &c, nil
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, ErrNotFound
	}
	c, err := scan(s.db.QueryRow(ctx, `SELECT `+selectColumns+` FROM model_connections WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading model connection: %w", err)
	}
	return &c, nil
}

func (s *Service) encryptKey(key *string) (*string, error) {
	if key == nil || *key == "" {
		return nil, nil
	}
	if s.encryptor == nil {
		return nil, ErrNoEncryption
	}
	enc, err := s.encryptor.EncryptString(*key)
	if err != nil {
		return nil, fmt.Errorf("encrypting the API key: %w", err)
	}
	return &enc, nil
}

func nameTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// Create stores a new connection.
func (s *Service) Create(ctx context.Context, in Input, createdBy string) (*Connection, error) {
	if err := normalise(&in); err != nil {
		return nil, err
	}
	key, err := s.encryptKey(in.APIKey)
	if err != nil {
		return nil, err
	}
	c, err := scan(s.db.QueryRow(ctx, `
		INSERT INTO model_connections (name, protocol, base_url, model, context_tokens, max_output_tokens, effort,
			input_price_per_mtok, output_price_per_mtok, api_key_encrypted, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+selectColumns,
		in.Name, in.Protocol, in.BaseURL, in.Model, in.ContextTokens, in.MaxOutputTokens, in.Effort,
		in.InputPricePerMTok, in.OutputPricePerMTok, key, createdBy))
	if nameTaken(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, fmt.Errorf("creating model connection: %w", err)
	}
	return &c, nil
}

// Update changes a connection. A change to where it points, or to its protocol, keeps the stored key only when the change carries no new one and does not clear it, so a key is never sent somewhere it was not set for: with a new base URL the key must be given again.
func (s *Service) Update(ctx context.Context, id string, in Input) (*Connection, error) {
	if _, ok := s.providedByID(id); ok {
		return nil, ErrReadOnly
	}
	current, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := normalise(&in); err != nil {
		return nil, err
	}
	moved := current.BaseURL != in.BaseURL || current.Protocol != in.Protocol
	if moved && current.HasAPIKey && in.APIKey == nil && !in.ClearAPIKey {
		return nil, invalid("api_key", "the base URL or protocol changed, so give the API key again or clear it")
	}
	key, err := s.encryptKey(in.APIKey)
	if err != nil {
		return nil, err
	}
	setKey := in.APIKey != nil || in.ClearAPIKey
	c, err := scan(s.db.QueryRow(ctx, `
		UPDATE model_connections SET
			name = $2, protocol = $3, base_url = $4, model = $5, context_tokens = $6, max_output_tokens = $7, effort = $8,
			input_price_per_mtok = $9, output_price_per_mtok = $10,
			api_key_encrypted = CASE WHEN $11 THEN $12 ELSE api_key_encrypted END,
			last_test_at = NULL, last_test_ok = NULL, last_test_message = '',
			updated_at = NOW()
		WHERE id = $1
		RETURNING `+selectColumns,
		id, in.Name, in.Protocol, in.BaseURL, in.Model, in.ContextTokens, in.MaxOutputTokens, in.Effort,
		in.InputPricePerMTok, in.OutputPricePerMTok, setKey, key))
	switch {
	case nameTaken(err):
		return nil, ErrNameTaken
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("updating model connection: %w", err)
	}
	return &c, nil
}

// Delete removes a connection and clears any default that named it.
func (s *Service) Delete(ctx context.Context, id string, by string) error {
	if _, ok := s.providedByID(id); ok {
		return ErrReadOnly
	}
	if _, err := uuid.Parse(id); err != nil {
		return ErrNotFound
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM model_connections WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("deleting model connection: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	d, err := s.Defaults(ctx)
	if err != nil {
		return err
	}
	changed := false
	if d.ChatModelID == id {
		d.ChatModelID, changed = "", true
	}
	if d.TasksModelID == id {
		d.TasksModelID, changed = "", true
	}
	if changed {
		return s.settings.Set(ctx, SettingsKey, d, by)
	}
	return nil
}

// Defaults returns the chosen defaults; an empty id means none was chosen.
func (s *Service) Defaults(ctx context.Context) (Defaults, error) {
	var d Defaults
	if _, err := s.settings.Get(ctx, SettingsKey, &d); err != nil {
		return Defaults{}, err
	}
	return d, nil
}

// SetDefaults chooses the defaults. Each id must name a connection or be empty.
func (s *Service) SetDefaults(ctx context.Context, d Defaults, by string) (Defaults, error) {
	d.ChatModelID = strings.TrimSpace(d.ChatModelID)
	d.TasksModelID = strings.TrimSpace(d.TasksModelID)
	for field, id := range map[string]string{"chat_model_id": d.ChatModelID, "tasks_model_id": d.TasksModelID} {
		if id == "" {
			continue
		}
		if _, err := s.Get(ctx, id); errors.Is(err, ErrNotFound) {
			return Defaults{}, invalid(field, "choose a connected model")
		} else if err != nil {
			return Defaults{}, err
		}
	}
	if err := s.settings.Set(ctx, SettingsKey, d, by); err != nil {
		return Defaults{}, err
	}
	return d, nil
}

// Resolve returns the model that answers for purpose: the connection id names when it is not empty, otherwise the purpose's default, otherwise the only connection there is. With several connections and no default it returns ErrNoModel rather than pick one.
func (s *Service) Resolve(ctx context.Context, purpose Purpose, id string) (*Resolved, error) {
	if id == "" {
		d, err := s.Defaults(ctx)
		if err != nil {
			return nil, err
		}
		id = d.ChatModelID
		if purpose == PurposeTasks {
			id = d.TasksModelID
		}
	}
	if id == "" {
		all, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		if len(all) != 1 {
			return nil, ErrNoModel
		}
		id = all[0].ID
	}
	return s.resolveID(ctx, purpose, id)
}

func (s *Service) resolveID(ctx context.Context, purpose Purpose, id string) (*Resolved, error) {
	if p, ok := s.providedByID(id); ok {
		m, err := p.Build(purpose)
		if err != nil {
			return nil, fmt.Errorf("building model %s: %w", p.Connection.Name, err)
		}
		return &Resolved{Model: m, Connection: p.Connection}, nil
	}
	c, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	key, err := s.key(ctx, id)
	if err != nil {
		return nil, err
	}
	m, err := build(*c, key, 0)
	if err != nil {
		return nil, fmt.Errorf("building model %s: %w", c.Name, err)
	}
	return &Resolved{Model: m, Connection: *c}, nil
}

// key returns a stored connection's API key in clear, for building its model only.
func (s *Service) key(ctx context.Context, id string) (string, error) {
	var enc *string
	if err := s.db.QueryRow(ctx, `SELECT api_key_encrypted FROM model_connections WHERE id = $1`, id).Scan(&enc); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("reading the API key: %w", err)
	}
	if enc == nil {
		return "", nil
	}
	if s.encryptor == nil {
		return "", ErrNoEncryption
	}
	key, err := s.encryptor.DecryptString(*enc)
	if err != nil {
		return "", fmt.Errorf("decrypting the API key: %w", err)
	}
	return key, nil
}

// testOutputTokens leaves room for a reasoning model to think before it says OK.
const testOutputTokens = 512

// Test checks a stored connection and records the result on it.
func (s *Service) Test(ctx context.Context, id string) (*TestResult, error) {
	var res TestResult
	if p, ok := s.providedByID(id); ok {
		m, err := p.Build(PurposeChat)
		if err != nil {
			return &TestResult{Message: "The model could not be set up: " + short(err.Error())}, nil
		}
		res = testModel(ctx, p.Connection, m)
		return &res, nil
	}
	c, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	key, err := s.key(ctx, id)
	if err != nil {
		return nil, err
	}
	m, err := build(*c, key, testOutputTokens)
	if err != nil {
		res = TestResult{Message: "The model could not be set up: " + short(err.Error())}
	} else {
		res = testModel(ctx, *c, m)
	}
	message := res.Message
	if res.Warning != "" {
		message += " " + res.Warning
	}
	if _, err := s.db.Exec(ctx, `UPDATE model_connections SET last_test_at = NOW(), last_test_ok = $2, last_test_message = $3 WHERE id = $1`, id, res.OK, message); err != nil {
		return nil, fmt.Errorf("recording the test: %w", err)
	}
	return &res, nil
}

// TestInput checks a connection before it is saved. When id names a stored connection and in carries no key and does not clear it, the stored key is used, but only if the connection still points where it did.
func (s *Service) TestInput(ctx context.Context, in Input, id string) (*TestResult, error) {
	if err := normalise(&in); err != nil {
		return nil, err
	}
	key := ""
	if in.APIKey != nil {
		key = *in.APIKey
	} else if id != "" && !in.ClearAPIKey {
		current, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if current.ReadOnly {
			return nil, ErrReadOnly
		}
		if current.HasAPIKey {
			if current.BaseURL != in.BaseURL || current.Protocol != in.Protocol {
				return nil, invalid("api_key", "the base URL or protocol changed, so give the API key again or clear it")
			}
			if key, err = s.key(ctx, id); err != nil {
				return nil, err
			}
		}
	}
	c := Connection{Name: in.Name, Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model, ContextTokens: in.ContextTokens, Effort: in.Effort}
	m, err := build(c, key, testOutputTokens)
	if err != nil {
		return &TestResult{Message: "The model could not be set up: " + short(err.Error())}, nil
	}
	res := testModel(ctx, c, m)
	return &res, nil
}

// CheckContext reports whether a model's context window can hold a prompt and tools that need about need tokens, plus room for a reply, as an error that says what to change.
func CheckContext(c Connection, need int) error {
	reply := c.MaxOutputTokens
	if reply == 0 {
		reply = llm.DefaultMaxOutputTokens
	}
	if need+reply > c.ContextTokens {
		return fmt.Errorf("model %s has a %d-token context window, but this needs about %d tokens for its instructions and tools plus %d for the reply: connect a model with a larger window or raise the window the server runs it with", c.Name, c.ContextTokens, need, reply)
	}
	return nil
}
