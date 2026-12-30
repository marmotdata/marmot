package modelconn

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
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
	// fixed holds the defaults the configuration sets; an empty id leaves that default to the console.
	fixed Defaults
	// fixedRule holds what the configuration sets of where sensitive data may go; an empty field leaves that to the console.
	fixedRule SensitiveData
	// managed refuses every change to the connections, which then come only from AddProvided.
	managed bool
	// finding lets Found look for models at the addresses look knows.
	finding bool
	look    func(context.Context) []llm.FoundModel
	// classifier tells sensitive data from the rest for the gate; nil counts everything as sensitive.
	classifier sensitivity.Classifier
	// onRefusal is told what the gate refused to send, or nil.
	onRefusal func(context.Context, Refusal)

	// usage is the ledger every call is recorded in. It is nil only without a database, as in a test.
	usage *modelusage.Ledger
	// windows remembers the context windows servers were asked for.
	windows windows

	unsaved unsavedTests
}

// NewService keeps connections in db. encryptor may be nil, in which case connections without an API key still work and saving a key is refused.
func NewService(db *pgxpool.Pool, store settings.Store, encryptor *crypto.Encryptor) *Service {
	s := &Service{db: db, settings: store, encryptor: encryptor, classifier: sensitivity.NewClassifier(noCatalog{}), look: llm.FindModels}
	if db != nil {
		s.usage = modelusage.New(db)
	}
	return s
}

// Usage is the ledger of what the connections' models used and cost. The server starts and stops its clean-up.
func (s *Service) Usage() *modelusage.Ledger { return s.usage }

// noCatalog stands in until SetClassifier is called, so whatever has to be looked up counts as sensitive.
type noCatalog struct{}

func (noCatalog) Asset(context.Context, string) (*sensitivity.Asset, error) {
	return nil, errors.New("the catalog is not connected")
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
		c.Connection = c.Connection.suggest()
		if i := slices.IndexFunc(s.provided, func(p Provided) bool { return p.Connection.ID == c.Connection.ID }); i >= 0 {
			s.provided[i] = c
			continue
		}
		s.provided = append(s.provided, c)
	}
	return nil
}

// SetManaged says whether only provided connections may be added: creating, changing, deleting and trying out any other is then refused with ErrManaged. Connections already there still answer and can be tested, and the defaults can still be chosen among them. Once set, a configuration that leaves models.managed out does not clear it.
func (s *Service) SetManaged(managed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.managed = managed
}

// Managed reports whether only provided connections may be added.
func (s *Service) Managed() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.managed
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
	input_price_per_mtok::float8, output_price_per_mtok::float8, cached_input_price_per_mtok::float8, location, private_data, api_key_encrypted IS NOT NULL,
	last_test_at, last_test_ok, last_test_message, created_by, created_at, updated_at, COALESCE(right(api_key_encrypted, 24), '')`

func scan(row pgx.Row) (Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.Name, &c.Protocol, &c.BaseURL, &c.Model, &c.ContextTokens, &c.MaxOutputTokens, &c.Effort,
		&c.InputPricePerMTok, &c.OutputPricePerMTok, &c.CachedInputPricePerMTok, &c.Location, &c.PrivateData, &c.HasAPIKey,
		&c.LastTestAt, &c.LastTestOK, &c.LastTestMessage, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &c.keyMark)
	return c.suggest(), err
}

// nameProvided reports whether a provided connection has name, ignoring case.
func (s *Service) nameProvided(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.provided {
		if strings.EqualFold(p.Connection.Name, name) {
			return true
		}
	}
	return false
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
		c.NameConflict = s.nameProvided(c.Name)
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
	c.NameConflict = s.nameProvided(c.Name)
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

// defaultsLock is the Postgres advisory lock held while connections or the stored defaults change, so two changes at once each see what the other did.
const defaultsLock = 0x6d6f64656c73

// changeDefaults runs change in a transaction with the stored defaults, which it saves when change alters them. It holds defaultsLock throughout.
func (s *Service) changeDefaults(ctx context.Context, by string, change func(tx pgx.Tx, stored *Defaults) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(defaultsLock)); err != nil {
			return fmt.Errorf("locking the model defaults: %w", err)
		}
		store := settings.NewStore(tx)
		var stored Defaults
		if _, err := store.Get(ctx, SettingsKey, &stored); err != nil {
			return err
		}
		before := stored
		if err := change(tx, &stored); err != nil {
			return err
		}
		if stored == before {
			return nil
		}
		return store.Set(ctx, SettingsKey, stored, by)
	})
}

// keepInUse saves the only model connected before added as each default that is not set, because it answered until then and would stop once there are two. With none before, added is saved. A default whose model is gone is left for someone to choose again unless added is the only model.
func (s *Service) keepInUse(ctx context.Context, tx pgx.Tx, stored *Defaults, added string) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM model_connections WHERE id <> $1`, added)
	if err != nil {
		return fmt.Errorf("listing model connections: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("listing model connections: %w", err)
	}
	s.mu.RLock()
	for _, p := range s.provided {
		ids = append(ids, p.Connection.ID)
	}
	s.mu.RUnlock()
	if len(ids) > 1 {
		return nil
	}
	fixed := s.fixedDefaults()
	for _, d := range []struct {
		fixed  string
		stored *string
	}{{fixed.ChatModelID, &stored.ChatModelID}, {fixed.TasksModelID, &stored.TasksModelID}} {
		switch {
		case d.fixed != "":
		case len(ids) == 0:
			*d.stored = added
		case *d.stored == "":
			*d.stored = ids[0]
		}
	}
	return nil
}

// Create stores a new connection. A default that is not set is saved as the model in use until then, so adding a model never changes or stops what answers.
func (s *Service) Create(ctx context.Context, in Input, createdBy string) (*Connection, error) {
	if s.Managed() {
		return nil, ErrManaged
	}
	if err := normalise(&in); err != nil {
		return nil, err
	}
	if s.nameProvided(in.Name) {
		return nil, ErrNameTaken
	}
	key, err := s.encryptKey(in.APIKey)
	if err != nil {
		return nil, err
	}
	var c Connection
	// The saved default has no author, since nobody chose it
	err = s.changeDefaults(ctx, "", func(tx pgx.Tx, stored *Defaults) error {
		var err error
		c, err = scan(tx.QueryRow(ctx, `
		INSERT INTO model_connections (name, protocol, base_url, model, context_tokens, max_output_tokens, effort,
			input_price_per_mtok, output_price_per_mtok, api_key_encrypted, created_by, cached_input_price_per_mtok, location, private_data)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, COALESCE($14, ''))
		RETURNING `+selectColumns,
			in.Name, in.Protocol, in.BaseURL, in.Model, in.ContextTokens, in.MaxOutputTokens, in.Effort,
			in.InputPricePerMTok, in.OutputPricePerMTok, key, createdBy, in.CachedInputPricePerMTok, in.Location, in.PrivateData))
		if err != nil {
			return err
		}
		return s.keepInUse(ctx, tx, stored, c.ID)
	})
	if nameTaken(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, fmt.Errorf("creating model connection: %w", err)
	}
	return s.keepTest(ctx, in, c), nil
}

// Update changes a connection. A change to where it points, or to its protocol, keeps the stored key only when the change carries no new one and does not clear it, so a key is never sent somewhere it was not set for: with a new base URL the key must be given again. What was allowed for the old address is not carried over either, unless in says so.
func (s *Service) Update(ctx context.Context, id string, in Input) (*Connection, error) {
	if s.Managed() {
		return nil, ErrManaged
	}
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
	if !strings.EqualFold(in.Name, current.Name) && s.nameProvided(in.Name) {
		return nil, ErrNameTaken
	}
	moved := current.BaseURL != in.BaseURL || current.Protocol != in.Protocol
	if moved && current.HasAPIKey && in.APIKey == nil && !in.ClearAPIKey {
		return nil, invalid("api_key", "the address or protocol changed, so give the API key again or remove it")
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
			cached_input_price_per_mtok = $13, location = $14,
			private_data = CASE WHEN $15::text IS NOT NULL THEN $15
				WHEN private_data = 'allowed' AND (base_url <> $4 OR protocol <> $3) THEN ''
				ELSE private_data END,
			last_test_at = NULL, last_test_ok = NULL, last_test_message = '',
			updated_at = NOW()
		WHERE id = $1
		RETURNING `+selectColumns,
		id, in.Name, in.Protocol, in.BaseURL, in.Model, in.ContextTokens, in.MaxOutputTokens, in.Effort,
		in.InputPricePerMTok, in.OutputPricePerMTok, setKey, key, in.CachedInputPricePerMTok, in.Location, in.PrivateData))
	switch {
	case nameTaken(err):
		return nil, ErrNameTaken
	case errors.Is(err, pgx.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("updating model connection: %w", err)
	}
	c.NameConflict = s.nameProvided(c.Name)
	return s.keepTest(ctx, in, c), nil
}

// Delete removes a connection. A default that named it then has no model until someone chooses another.
func (s *Service) Delete(ctx context.Context, id string, by string) error {
	if s.Managed() {
		return ErrManaged
	}
	if _, ok := s.providedByID(id); ok {
		return ErrReadOnly
	}
	if _, err := uuid.Parse(id); err != nil {
		return ErrNotFound
	}
	return s.changeDefaults(ctx, by, func(tx pgx.Tx, _ *Defaults) error {
		tag, err := tx.Exec(ctx, `DELETE FROM model_connections WHERE id = $1`, id)
		if err != nil {
			return fmt.Errorf("deleting model connection: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// storedDefaults returns the defaults chosen in the console, whether or not they are in force.
func (s *Service) storedDefaults(ctx context.Context) (Defaults, error) {
	var d Defaults
	if _, err := s.settings.Get(ctx, SettingsKey, &d); err != nil {
		return Defaults{}, err
	}
	return d, nil
}

func (s *Service) fixedDefaults() Defaults {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.fixed
}

// Defaults returns the defaults in force; an empty id means there is none.
func (s *Service) Defaults(ctx context.Context) (Defaults, error) {
	st, err := s.DefaultsState(ctx)
	return st.Defaults, err
}

// DefaultsState returns the defaults in force and where they come from: the configuration's when it sets one, otherwise the one chosen in the console, unless that model is no longer connected. Resolve answers with the models it reports in use, so what people are shown is what is used.
func (s *Service) DefaultsState(ctx context.Context) (DefaultsState, error) {
	stored, err := s.storedDefaults(ctx)
	if err != nil {
		return DefaultsState{}, err
	}
	fixed := s.fixedDefaults()
	var st DefaultsState
	for _, d := range []struct {
		fixed, stored string
		id            *string
		fromConfig    *bool
		removed       *bool
	}{
		{fixed.ChatModelID, stored.ChatModelID, &st.ChatModelID, &st.ChatFromConfig, &st.ChatRemoved},
		{fixed.TasksModelID, stored.TasksModelID, &st.TasksModelID, &st.TasksFromConfig, &st.TasksRemoved},
		{fixed.PlanningModelID, stored.PlanningModelID, &st.PlanningModelID, &st.PlanningFromConfig, &st.PlanningRemoved},
	} {
		if d.fixed != "" {
			*d.id, *d.fromConfig = d.fixed, true
			continue
		}
		if d.stored == "" {
			continue
		}
		switch _, err := s.Get(ctx, d.stored); {
		case errors.Is(err, ErrNotFound):
			*d.removed = true
		case err != nil:
			return DefaultsState{}, err
		default:
			*d.id = d.stored
		}
	}
	st.ChatInUseID, st.TasksInUseID = st.ChatModelID, st.TasksModelID
	// A default whose model is gone is not replaced by the only model left, because nobody chose that one
	useOnlyChat, useOnlyTasks := st.ChatInUseID == "" && !st.ChatRemoved, st.TasksInUseID == "" && !st.TasksRemoved
	if useOnlyChat || useOnlyTasks {
		all, err := s.List(ctx)
		if err != nil {
			return DefaultsState{}, err
		}
		if len(all) == 1 {
			if useOnlyChat {
				st.ChatInUseID = all[0].ID
			}
			if useOnlyTasks {
				st.TasksInUseID = all[0].ID
			}
		}
	}
	return st, nil
}

// SetDefaults chooses the defaults. Each id must name a connection or be empty, and a default the configuration sets must be sent as it is. The choice stored under such a default is kept, so it applies again if the configuration stops setting it.
func (s *Service) SetDefaults(ctx context.Context, d Defaults, by string) (Defaults, error) {
	d.ChatModelID = strings.TrimSpace(d.ChatModelID)
	d.TasksModelID = strings.TrimSpace(d.TasksModelID)
	d.PlanningModelID = strings.TrimSpace(d.PlanningModelID)
	fixed := s.fixedDefaults()
	for _, f := range []struct{ field, setting, fixed, id string }{
		{"chat_model_id", settingDefaultChat, fixed.ChatModelID, d.ChatModelID},
		{"tasks_model_id", settingDefaultAgents, fixed.TasksModelID, d.TasksModelID},
		{"planning_model_id", settingDefaultPlanning, fixed.PlanningModelID, d.PlanningModelID},
	} {
		if f.fixed != "" {
			if f.id != f.fixed {
				return Defaults{}, &FixedDefaultError{Setting: f.setting}
			}
			continue
		}
		if f.id == "" {
			continue
		}
		if _, err := s.Get(ctx, f.id); errors.Is(err, ErrNotFound) {
			return Defaults{}, invalid(f.field, "choose a connected model")
		} else if err != nil {
			return Defaults{}, err
		}
	}
	st, err := s.DefaultsState(ctx)
	if err != nil {
		return Defaults{}, err
	}
	err = s.changeDefaults(ctx, by, func(_ pgx.Tx, stored *Defaults) error {
		// Choosing one default leaves the other as it was, also when that one's model is gone
		if fixed.ChatModelID == "" && (d.ChatModelID != "" || !st.ChatRemoved) {
			stored.ChatModelID = d.ChatModelID
		}
		if fixed.TasksModelID == "" && (d.TasksModelID != "" || !st.TasksRemoved) {
			stored.TasksModelID = d.TasksModelID
		}
		if fixed.PlanningModelID == "" && (d.PlanningModelID != "" || !st.PlanningRemoved) {
			stored.PlanningModelID = d.PlanningModelID
		}
		return nil
	})
	if err != nil {
		return Defaults{}, err
	}
	return d, nil
}

// Resolve returns the model that answers for purpose: the connection id names when it is not empty, otherwise the purpose's default, otherwise the only connection there is. With several connections and no default it returns ErrNoDefault rather than pick one.
func (s *Service) Resolve(ctx context.Context, purpose Purpose, id string) (*Resolved, error) {
	if id == "" {
		st, err := s.DefaultsState(ctx)
		if err != nil {
			return nil, err
		}
		id = st.ChatInUseID
		if purpose == PurposeTasks {
			id = st.TasksInUseID
		}
		if id == "" {
			all, err := s.List(ctx)
			if err != nil {
				return nil, err
			}
			if len(all) == 0 {
				return nil, ErrNoModel
			}
			return nil, ErrNoDefault
		}
	}
	return s.resolveID(ctx, purpose, id)
}

func (s *Service) resolveID(ctx context.Context, purpose Purpose, id string) (*Resolved, error) {
	c, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if p, ok := s.providedByID(id); ok {
		m, err := p.Build(purpose)
		if err != nil {
			return nil, fmt.Errorf("building model %s: %w", c.Name, err)
		}
		return &Resolved{Model: m, Connection: *c}, nil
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

// recorded is the text kept as a connection's last test.
func recorded(res TestResult) string {
	if res.Warning == "" {
		return res.Message
	}
	return res.Message + " " + res.Warning
}

// recordProvidedTest keeps the result of a provided connection's test in memory, since it has no row to store it on.
func (s *Service) recordProvidedTest(id string, res TestResult) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.provided {
		if c := &s.provided[i].Connection; c.ID == id {
			c.LastTestAt, c.LastTestOK, c.LastTestMessage = &now, &res.OK, recorded(res)
		}
	}
}

// Test checks a connection and records the result on it. by is the id of the person who asked for it.
func (s *Service) Test(ctx context.Context, id, by string) (*TestResult, error) {
	var res TestResult
	if p, ok := s.providedByID(id); ok {
		m, err := p.Build(PurposeChat)
		if err != nil {
			res = TestResult{Message: "The model could not be set up: " + short(err.Error())}
		} else {
			res = s.testModel(ctx, &Resolved{Model: m, Connection: p.Connection}, by, s.Get)
		}
		s.recordProvidedTest(id, res)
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
		res = s.testModel(ctx, &Resolved{Model: m, Connection: *c}, by, s.Get)
	}
	if _, err := s.db.Exec(ctx, `UPDATE model_connections SET last_test_at = NOW(), last_test_ok = $2, last_test_message = $3 WHERE id = $1`, id, res.OK, recorded(res)); err != nil {
		return nil, fmt.Errorf("recording the test: %w", err)
	}
	return &res, nil
}

// keyFor is the API key settings that are not saved go with: their own, or the one stored for the connection id names, but only if they still point where it does.
func (s *Service) keyFor(ctx context.Context, in Input, id string) (string, error) {
	if in.APIKey != nil {
		return *in.APIKey, nil
	}
	if id == "" || in.ClearAPIKey {
		return "", nil
	}
	current, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if current.ReadOnly {
		return "", ErrReadOnly
	}
	if !current.HasAPIKey {
		return "", nil
	}
	if current.BaseURL != in.BaseURL || current.Protocol != in.Protocol {
		return "", invalid("api_key", "the address or protocol changed, so give the API key again or remove it")
	}
	return s.key(ctx, id)
}

// TestInput checks a connection before it is saved. It calls the address in carries, so it is refused when nobody may save one. When id names a stored connection and in carries no key and does not clear it, the stored key is used, but only if the connection still points where it did. The result is recorded on the connection if it is then saved exactly as it was tested. by is the id of the person who asked for it.
func (s *Service) TestInput(ctx context.Context, in Input, id, by string) (*TestResult, error) {
	if s.Managed() {
		return nil, ErrManaged
	}
	if err := normalise(&in); err != nil {
		return nil, err
	}
	key, err := s.keyFor(ctx, in, id)
	if err != nil {
		return nil, err
	}
	c := Connection{Name: in.Name, Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model, ContextTokens: in.ContextTokens, Effort: in.Effort, HasAPIKey: key != "",
		InputPricePerMTok: in.InputPricePerMTok, OutputPricePerMTok: in.OutputPricePerMTok, CachedInputPricePerMTok: in.CachedInputPricePerMTok, Location: in.Location}
	m, err := build(c, key, testOutputTokens)
	if err != nil {
		return &TestResult{Message: "The model could not be set up: " + short(err.Error())}, nil
	}
	res := s.testModel(ctx, &Resolved{Model: m, Connection: c}, by, func(context.Context, string) (*Connection, error) { return &c, nil })
	s.unsaved.remember(in, key, res)
	return &res, nil
}

// ReplyTokens is how many tokens a model's reply may take.
func ReplyTokens(c Connection) int {
	if c.MaxOutputTokens == 0 {
		return llm.DefaultReplyTokens(c.BaseURL)
	}
	return c.MaxOutputTokens
}

// CheckContext reports whether a model's context window can hold a prompt and tools that need about need tokens, plus room for a reply, as an error that says what to change.
func CheckContext(c Connection, need int) error {
	reply := ReplyTokens(c)
	if need+reply > c.ContextTokens {
		return fmt.Errorf("model %s has a %d-token context window, but this needs about %d tokens for its instructions and tools plus %d for the reply: connect a model with a larger window or raise the window the server runs it with", c.Name, c.ContextTokens, need, reply)
	}
	return nil
}
