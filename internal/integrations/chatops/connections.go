package chatops

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	maxNameLength  = 100
	maxURLLength   = 2048
	maxErrorLength = 500
)

// Connections keeps the bots Marmot is connected to: those people connect here, with their tokens encrypted, and those its configuration sets, whose tokens are never stored. It is the ConnectionSource of an instance that keeps its bots itself.
type Connections struct {
	db        *pgxpool.Pool
	encryptor *crypto.Encryptor
	platforms platforms
	watchDSN  string

	mu sync.RWMutex
	// waiting are the configuration's bots whose workspace is not known yet, with why. provided are the others by connection id, and they win over whatever is stored under it.
	waiting  []waitingBot
	provided map[string]configBot
}

type waitingBot struct {
	configBot
	lastError string
}

var _ ConnectionSource = (*Connections)(nil)

// NewConnections keeps connections in db. encryptor may be nil, in which case only the configuration can set up bots.
func NewConnections(db *pgxpool.Pool, encryptor *crypto.Encryptor, adapters ...chat.Platform) *Connections {
	return &Connections{db: db, encryptor: encryptor, platforms: newPlatforms(adapters), provided: map[string]configBot{}}
}

// WatchOn has Watch connect with dsn, which must reach the database itself: a pooler that hands each transaction any connection takes a LISTEN and then never passes anything on. Call it before Watch.
func (c *Connections) WatchOn(dsn string) { c.watchDSN = dsn }

// UseConfig takes the configuration's bots. Call it once, before Sync.
func (c *Connections) UseConfig(bots ConfigBots) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range bots.bots {
		c.waiting = append(c.waiting, waitingBot{configBot: b})
	}
}

// notifyChannel is the Postgres channel a replica notifies when somebody adds, changes or removes a bot, so that the one that listens to chat follows without waiting for its next look.
const notifyChannel = "chat_connections"

// Watch implements watcher, on a connection of its own rather than one taken from the pool.
func (c *Connections) Watch(ctx context.Context, changed func()) error {
	cfg := c.db.Config().ConnConfig.Copy()
	if c.watchDSN != "" {
		var err error
		if cfg, err = pgx.ParseConfig(c.watchDSN); err != nil {
			return fmt.Errorf("reading the address of the database: %w", err)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connecting to the database: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx)) //nolint:errcheck // it is over either way
	if _, err := conn.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		return fmt.Errorf("listening on %s: %w", notifyChannel, err)
	}
	for {
		changed()
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return fmt.Errorf("waiting on %s: %w", notifyChannel, err)
		}
	}
}

const connectionColumns = `id, provider, name, workspace_id, workspace_name, bot_user_id, bot_name, bot_url, app_token_encrypted IS NOT NULL,
	bot_token_encrypted IS NOT NULL, link_base, enabled, provided, last_ok_at, last_error, created_by, created_at, updated_at`

func (c *Connections) scan(row pgx.Row) (Connection, error) {
	var (
		out    Connection
		stored bool
	)
	if err := row.Scan(&out.ID, &out.Provider, &out.Name, &out.WorkspaceID, &out.WorkspaceName, &out.BotUserID, &out.BotName, &out.BotURL, &out.HasAppToken,
		&stored, &out.LinkBase, &out.Enabled, &out.ReadOnly, &out.LastOKAt, &out.LastError, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return Connection{}, err
	}
	b, configured := c.providedBot(out.ID)
	switch {
	case configured:
		out.ReadOnly, out.Enabled, out.HasAppToken, out.OK = true, true, b.tokens.app != "", out.LastError == ""
		out.Name = b.name
	case out.ReadOnly:
		// Its tokens went with the configuration, so it can only be removed or given new ones
		out.ReadOnly, out.GoneFromConfig = false, true
	default:
		out.OK = stored && c.encryptor != nil && out.LastError == ""
	}
	return out, nil
}

func (c *Connections) providedBot(id string) (configBot, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	b, ok := c.provided[id]
	return b, ok
}

// List returns every connection by platform and name, those of the configuration that have not reached their platform included.
func (c *Connections) List(ctx context.Context) ([]Connection, error) {
	rows, err := c.db.Query(ctx, `SELECT `+connectionColumns+` FROM chat_connections`)
	if err != nil {
		return nil, fmt.Errorf("listing chat connections: %w", err)
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		conn, err := c.scan(rows)
		if err != nil {
			return nil, fmt.Errorf("reading a chat connection: %w", err)
		}
		out = append(out, conn)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing chat connections: %w", err)
	}
	c.mu.RLock()
	for _, b := range c.waiting {
		out = append(out, b.connection())
	}
	c.mu.RUnlock()
	slices.SortFunc(out, func(a, b Connection) int {
		return strings.Compare(a.Provider+"\x00"+strings.ToLower(a.Name)+"\x00"+a.ID, b.Provider+"\x00"+strings.ToLower(b.Name)+"\x00"+b.ID)
	})
	return out, nil
}

func (b waitingBot) connection() Connection {
	return Connection{ID: configID(b.name), Provider: b.provider, Name: b.name, HasAppToken: b.tokens.app != "", Enabled: true, ReadOnly: true, LastError: b.lastError}
}

// Get returns one connection.
func (c *Connections) Get(ctx context.Context, id string) (*Connection, error) {
	if strings.HasPrefix(id, configPrefix) {
		c.mu.RLock()
		defer c.mu.RUnlock()
		for _, b := range c.waiting {
			if configID(b.name) == id {
				conn := b.connection()
				return &conn, nil
			}
		}
		return nil, ErrNotFound
	}
	conn, err := c.scan(c.db.QueryRow(ctx, `SELECT `+connectionColumns+` FROM chat_connections WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a chat connection: %w", err)
	}
	return &conn, nil
}

// ask has the platform say which bot the tokens belong to. Its error is for the person who gave them.
func (c *Connections) ask(ctx context.Context, provider string, t tokens) (*chat.Bot, error) {
	bot, err := c.platforms[provider].Verify(ctx, &chat.Credentials{Workspace: chat.Workspace{Provider: provider}, BotToken: t.bot, AppToken: t.app})
	if err != nil {
		return nil, &VerifyError{Provider: provider, Refused: errors.Is(err, chat.ErrFatal), err: t.clean(err)}
	}
	if bot == nil {
		return nil, &VerifyError{Provider: provider, err: errors.New("it did not say whose it is")}
	}
	for _, list := range [][]string{bot.Missing, bot.Notes} {
		for i := range list {
			list[i] = t.scrub(list[i])
		}
	}
	return bot, nil
}

// askReady is ask for a bot that is about to be used, so nothing may be missing.
func (c *Connections) askReady(ctx context.Context, provider string, t tokens) (*chat.Bot, error) {
	bot, err := c.ask(ctx, provider, t)
	if err != nil {
		return nil, err
	}
	if len(bot.Missing) > 0 {
		return nil, &VerifyError{Provider: provider, Missing: bot.Missing, err: errors.New(strings.Join(bot.Missing, " "))}
	}
	if bot.WorkspaceID == "" {
		return nil, &VerifyError{Provider: provider, err: errors.New("it did not say which workspace the bot is in")}
	}
	return bot, nil
}

// Verify checks tokens before they are saved: whose bot it is, where, and what is missing. With id, tokens in leaves out are the stored ones.
func (c *Connections) Verify(ctx context.Context, id string, in ConnectionInput) (*BotCheck, error) {
	in.Provider = strings.ToLower(strings.TrimSpace(in.Provider))
	provider, t, err := c.given(ctx, id, in)
	if err != nil {
		return nil, err
	}
	bot, err := c.ask(ctx, provider, t)
	if err != nil {
		return nil, err
	}
	return &BotCheck{
		Name: botName(bot), WorkspaceID: bot.WorkspaceID, WorkspaceName: bot.WorkspaceName, URL: bot.URL,
		Ready: len(bot.Missing) == 0 && bot.WorkspaceID != "", Missing: append([]string{}, bot.Missing...), Notes: append([]string{}, bot.Notes...),
	}, nil
}

func botName(bot *chat.Bot) string {
	if bot.Name != "" {
		return bot.Name
	}
	return bot.Username
}

// given returns the provider and tokens in would have a connection use.
func (c *Connections) given(ctx context.Context, id string, in ConnectionInput) (string, tokens, error) {
	provider, t := in.Provider, tokens{}
	if id != "" {
		current, err := c.Get(ctx, id)
		if err != nil {
			return "", tokens{}, err
		}
		if current.ReadOnly {
			return "", tokens{}, ErrReadOnly
		}
		if in.Provider != "" && in.Provider != current.Provider {
			return "", tokens{}, invalid("provider", "a connection keeps its platform: add another one instead")
		}
		provider = current.Provider
		if in.BotToken == nil || in.AppToken == nil {
			if t, err = c.stored(ctx, id); err != nil && (!errors.Is(err, ErrConnection) || in.BotToken == nil) {
				return "", tokens{}, err
			}
		}
	}
	if in.BotToken != nil {
		t.bot = strings.TrimSpace(*in.BotToken)
	}
	if in.AppToken != nil {
		t.app = strings.TrimSpace(*in.AppToken)
	}
	return provider, t, c.platforms.check(provider, t)
}

func (c *Connections) seal(token string) (*string, error) {
	if token == "" {
		return nil, nil
	}
	if c.encryptor == nil {
		return nil, ErrNoEncryption
	}
	sealed, err := c.encryptor.EncryptString(token)
	if err != nil {
		return nil, fmt.Errorf("encrypting a chat token: %w", err)
	}
	return &sealed, nil
}

// stored returns the tokens kept for a connection, or ErrConnection when it has none.
func (c *Connections) stored(ctx context.Context, id string) (tokens, error) {
	var bot, app *string
	err := c.db.QueryRow(ctx, `SELECT bot_token_encrypted, app_token_encrypted FROM chat_connections WHERE id = $1`, id).Scan(&bot, &app)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && bot == nil) {
		return tokens{}, ErrConnection
	}
	if err != nil {
		return tokens{}, fmt.Errorf("reading a chat connection: %w", err)
	}
	if c.encryptor == nil {
		return tokens{}, ErrNoEncryption
	}
	var t tokens
	for _, f := range []struct {
		sealed *string
		token  *string
	}{{bot, &t.bot}, {app, &t.app}} {
		if f.sealed == nil {
			continue
		}
		if *f.token, err = c.encryptor.DecryptString(*f.sealed); err != nil {
			return tokens{}, fmt.Errorf("decrypting a chat token: %w", err)
		}
	}
	return t, nil
}

func checkConnectionInput(in *ConnectionInput) error {
	in.Provider = strings.ToLower(strings.TrimSpace(in.Provider))
	in.Name = strings.TrimSpace(in.Name)
	in.LinkBase = strings.TrimRight(strings.TrimSpace(in.LinkBase), "/")
	if len([]rune(in.Name)) > maxNameLength {
		return invalid("name", fmt.Sprintf("use at most %d characters", maxNameLength))
	}
	if in.LinkBase != "" {
		u, err := url.Parse(in.LinkBase)
		if err != nil || len(in.LinkBase) > maxURLLength || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return invalid("link_base", "use Marmot's own http:// or https:// address")
		}
	}
	return nil
}

// Create connects a bot after its platform confirmed the tokens. A bot the configuration used to set up and no longer does is taken over, with its channels and links.
func (c *Connections) Create(ctx context.Context, by Editor, in ConnectionInput) (*Connection, error) {
	if err := checkConnectionInput(&in); err != nil {
		return nil, err
	}
	if c.encryptor == nil {
		return nil, ErrNoEncryption
	}
	provider, t, err := c.given(ctx, "", in)
	if err != nil {
		return nil, err
	}
	bot, err := c.askReady(ctx, provider, t)
	if err != nil {
		return nil, err
	}
	name := in.Name
	if name == "" {
		name = defaultName(provider, bot)
	}
	id := ""
	err = pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		current, err := lockWorkspace(ctx, tx, provider, bot.WorkspaceID)
		if err != nil {
			return err
		}
		if current != nil {
			if _, configured := c.providedBot(current.id); configured {
				return ErrReadOnly
			}
			if !current.provided {
				return ErrConnected
			}
		}
		id, err = c.save(ctx, tx, current, row{
			provider: provider, name: name, bot: bot, tokens: t, linkBase: in.LinkBase, enabled: in.Enabled == nil || *in.Enabled, by: by,
		})
		return err
	})
	if err != nil {
		return nil, unwrapUnique(err)
	}
	return c.Get(ctx, id)
}

// Update changes a connection. New tokens must be for the same bot's workspace, so that its channels and links go on meaning what they did. The caller asks for a recent sign-in when in carries a token.
func (c *Connections) Update(ctx context.Context, by Editor, id string, in ConnectionInput) (*Connection, error) {
	if err := checkConnectionInput(&in); err != nil {
		return nil, err
	}
	current, err := c.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.ReadOnly {
		return nil, ErrReadOnly
	}
	next := row{provider: current.Provider, name: in.Name, linkBase: in.LinkBase, enabled: current.Enabled, by: by}
	if next.name == "" {
		next.name = current.Name
	}
	if in.Enabled != nil {
		next.enabled = *in.Enabled
	}
	if in.BotToken != nil || in.AppToken != nil {
		if _, next.tokens, err = c.given(ctx, id, in); err != nil {
			return nil, err
		}
		if next.bot, err = c.askReady(ctx, current.Provider, next.tokens); err != nil {
			return nil, err
		}
		if next.bot.WorkspaceID != current.WorkspaceID {
			return nil, invalid("bot_token", "that token is for another workspace or bot: add it as a connection of its own")
		}
	} else if current.GoneFromConfig {
		return nil, invalid("bot_token", "Marmot's configuration no longer sets this bot up, so give its token here")
	}
	err = pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		locked, err := lockWorkspace(ctx, tx, current.Provider, current.WorkspaceID)
		if err != nil {
			return err
		}
		if locked == nil || locked.id != id {
			return ErrNotFound
		}
		// The configuration may have taken it over, on this replica or another, since it was read
		if locked.provided && !current.GoneFromConfig {
			return ErrReadOnly
		}
		_, err = c.save(ctx, tx, locked, next)
		return err
	})
	if err != nil {
		return nil, err
	}
	return c.Get(ctx, id)
}

// Delete removes a connection with everything that belongs to it: its channels, its threads, messages and buttons and the events it took in. Accounts people linked in the workspace stay, and work again if a bot is connected there.
func (c *Connections) Delete(ctx context.Context, by Editor, id string) error {
	if _, configured := c.providedBot(id); configured || strings.HasPrefix(id, configPrefix) {
		return ErrReadOnly
	}
	return pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		var provider, workspace string
		err := tx.QueryRow(ctx, `DELETE FROM chat_connections WHERE id = $1 RETURNING provider, workspace_id`, id).Scan(&provider, &workspace)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("removing a chat connection: %w", err)
		}
		if err := forget(ctx, tx, id); err != nil {
			return err
		}
		return recordConnection(ctx, tx, id, provider, workspace, "removed", by)
	})
}

// forget removes what the bot with this id left behind, in the order the tables refer to each other.
func forget(ctx context.Context, tx pgx.Tx, id string) error {
	for _, table := range []string{"chat_buttons", "chat_posts", "chat_threads", "chat_seen", "chat_channels", "chat_destinations"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE connection_id = $1`, id); err != nil { //nolint:gosec // G202: the name is from the list above
			return fmt.Errorf("clearing what a chat connection left: %w", err)
		}
	}
	return nil
}

// row is what a connection is saved as. A nil bot leaves the tokens and what the platform said as they are.
type row struct {
	provider string
	name     string
	bot      *chat.Bot
	tokens   tokens
	linkBase string
	enabled  bool
	provided bool
	by       Editor
}

type lockedRow struct {
	id       string
	provided bool
	tokenKey string
}

func lockWorkspace(ctx context.Context, tx pgx.Tx, provider, workspaceID string) (*lockedRow, error) {
	var l lockedRow
	err := tx.QueryRow(ctx, `SELECT id, provided, token_key FROM chat_connections WHERE provider = $1 AND workspace_id = $2 FOR UPDATE`, provider, workspaceID).Scan(&l.id, &l.provided, &l.tokenKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading a chat connection: %w", err)
	}
	return &l, nil
}

// save writes r over current, or as a new connection when there is none, and records who did what.
func (c *Connections) save(ctx context.Context, tx pgx.Tx, current *lockedRow, r row) (string, error) {
	if r.bot == nil {
		if _, err := tx.Exec(ctx, `UPDATE chat_connections SET name = $2, link_base = $3, enabled = $4, updated_at = NOW() WHERE id = $1`, current.id, r.name, r.linkBase, r.enabled); err != nil {
			return "", fmt.Errorf("saving a chat connection: %w", err)
		}
		return current.id, recordConnection(ctx, tx, current.id, r.provider, "", "changed", r.by)
	}
	var sealedBot, sealedApp *string
	if !r.provided {
		var err error
		if sealedBot, err = c.seal(r.tokens.bot); err != nil {
			return "", err
		}
		if sealedApp, err = c.seal(r.tokens.app); err != nil {
			return "", err
		}
	}
	id, action, key := "chat_"+strings.ReplaceAll(uuid.NewString(), "-", ""), "connected", r.tokens.key(r.provider)
	if current != nil {
		id, action = current.id, "token_changed"
		if current.tokenKey == key {
			action = "changed"
		}
	}
	// Where a poll carries on from belongs to the tokens it was made with
	if _, err := tx.Exec(ctx, `
		INSERT INTO chat_connections (id, provider, name, workspace_id, workspace_name, bot_user_id, bot_name, bot_url, bot_token_encrypted, app_token_encrypted,
			link_base, enabled, provided, token_key, last_ok_at, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NOW(), $15)
		ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, workspace_name = EXCLUDED.workspace_name, bot_user_id = EXCLUDED.bot_user_id, bot_name = EXCLUDED.bot_name, bot_url = EXCLUDED.bot_url,
			bot_token_encrypted = EXCLUDED.bot_token_encrypted, app_token_encrypted = EXCLUDED.app_token_encrypted,
			link_base = CASE WHEN EXCLUDED.provided THEN chat_connections.link_base ELSE EXCLUDED.link_base END,
			enabled = EXCLUDED.enabled, provided = EXCLUDED.provided,
			cursor = CASE WHEN chat_connections.token_key = EXCLUDED.token_key THEN chat_connections.cursor ELSE 0 END, token_key = EXCLUDED.token_key,
			last_ok_at = NOW(), last_error = '', updated_at = NOW()`,
		id, r.provider, r.name, r.bot.WorkspaceID, chat.Truncate(r.bot.WorkspaceName, 255), r.bot.UserID, chat.Truncate(botName(r.bot), 255), r.bot.URL, sealedBot, sealedApp,
		r.linkBase, r.enabled, r.provided, key, r.by.Name); err != nil {
		return "", fmt.Errorf("saving a chat connection: %w", err)
	}
	if r.provided && current != nil && current.provided && action == "changed" {
		// The same bot as before the restart, which is nothing to record
		return id, nil
	}
	return id, recordConnection(ctx, tx, id, r.provider, r.bot.WorkspaceID, action, r.by)
}

// recordConnection keeps who did what to a connection, for good, and tells the replica that listens once the change is committed. workspaceID may be empty for one that is still there.
func recordConnection(ctx context.Context, tx pgx.Tx, id, provider, workspaceID, action string, by Editor) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO chat_connection_events (connection_id, provider, workspace_id, action, actor_user_id, actor)
		VALUES ($1::varchar, $2, COALESCE(NULLIF($3, ''), (SELECT workspace_id FROM chat_connections WHERE id = $1::varchar), ''), $4, NULLIF($5, '')::uuid, $6)`,
		id, provider, workspaceID, action, by.UserID, by.Name); err != nil {
		return fmt.Errorf("recording a change to a chat connection: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, id); err != nil {
		return fmt.Errorf("telling the other replicas of a change to a chat connection: %w", err)
	}
	return nil
}

func unwrapUnique(err error) error {
	if uniqueViolation(err) == "chat_connections_workspace_key" {
		return ErrConnected
	}
	return err
}

func defaultName(provider string, bot *chat.Bot) string {
	for _, name := range []string{bot.WorkspaceName, botName(bot)} {
		if name != "" {
			return chat.Truncate(name, maxNameLength)
		}
	}
	return title(provider)
}

// configEditor is who a change made by the configuration is recorded as.
var configEditor = Editor{Name: "configuration"}

// Recognise takes over the bots of the configuration whose tokens the database already knows. It asks no platform, so none that is out of reach holds up the rest.
func (c *Connections) Recognise(ctx context.Context) error {
	c.mu.RLock()
	waiting := slices.Clone(c.waiting)
	c.mu.RUnlock()
	var errs []error
	for _, b := range waiting {
		id, err := c.recognise(ctx, b.configBot)
		if err != nil {
			errs = append(errs, fmt.Errorf("chat bot %s of the configuration: %w", b.name, err))
		} else if id != "" {
			c.settled(b.configBot, id)
		}
	}
	return errors.Join(errs...)
}

// failed keeps why a bot of the configuration is still waiting.
func (c *Connections) failed(b configBot, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting[slices.IndexFunc(c.waiting, func(w waitingBot) bool { return w.name == b.name })].lastError = shortError(err)
}

// settled has a bot of the configuration be the connection id from now on.
func (c *Connections) settled(b configBot, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting = slices.DeleteFunc(c.waiting, func(w waitingBot) bool { return w.name == b.name })
	c.provided[id] = b
}

// Sync has each bot of the configuration take the place of whatever is stored for its workspace, with none of its tokens stored. It asks the platform about a bot only until that has worked once, and is called again and again, since the platform may be out of reach at first and someone may meanwhile have saved the same bot by hand on a replica with another configuration.
func (c *Connections) Sync(ctx context.Context) error {
	c.mu.RLock()
	waiting := slices.Clone(c.waiting)
	settled := make([]string, 0, len(c.provided))
	for id := range c.provided {
		settled = append(settled, id)
	}
	c.mu.RUnlock()

	var errs []error
	if len(settled) > 0 {
		if _, err := c.db.Exec(ctx, `UPDATE chat_connections SET provided = TRUE, enabled = TRUE, bot_token_encrypted = NULL, app_token_encrypted = NULL, updated_at = NOW() WHERE id = ANY($1) AND NOT provided`, settled); err != nil {
			errs = append(errs, fmt.Errorf("keeping chat connections as the configuration sets them: %w", err))
		}
	}
	for _, b := range waiting {
		id, err := c.settle(ctx, b.configBot)
		if err == nil {
			c.settled(b.configBot, id)
			continue
		}
		errs = append(errs, fmt.Errorf("chat bot %s of the configuration: %w", b.name, err))
		c.failed(b.configBot, err)
	}
	return errors.Join(errs...)
}

// settle finds or makes the row of a bot from the configuration.
func (c *Connections) settle(ctx context.Context, b configBot) (string, error) {
	id, err := c.recognise(ctx, b)
	if id != "" || err != nil {
		return id, err
	}
	bot, err := c.askReady(ctx, b.provider, b.tokens)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		current, err := lockWorkspace(ctx, tx, b.provider, bot.WorkspaceID)
		if err != nil {
			return err
		}
		if current != nil {
			if other, taken := c.providedBot(current.id); taken {
				return fmt.Errorf("it is the same bot and workspace as %s, so remove one of them", other.name)
			}
		}
		id, err = c.save(ctx, tx, current, row{provider: b.provider, name: b.name, bot: bot, tokens: b.tokens, enabled: true, provided: true, by: configEditor})
		return err
	})
	return id, err
}

// recognise finds the row a bot with these very tokens already has, so that a restart need not ask the platform, which may be out of reach. It returns an empty id when there is none.
func (c *Connections) recognise(ctx context.Context, b configBot) (string, error) {
	id := ""
	err := pgx.BeginFunc(ctx, c.db, func(tx pgx.Tx) error {
		var provided bool
		err := tx.QueryRow(ctx, `SELECT id, provided FROM chat_connections WHERE provider = $1 AND token_key = $2 LIMIT 1 FOR UPDATE`, b.provider, b.tokens.key(b.provider)).Scan(&id, &provided)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading a chat connection: %w", err)
		}
		// A replica that starts with the same bot has changed nothing, and must not have a refused bot tried again
		if _, err := tx.Exec(ctx, `
			UPDATE chat_connections SET name = $2::varchar, provided = TRUE, enabled = TRUE, bot_token_encrypted = NULL, app_token_encrypted = NULL,
				updated_at = CASE WHEN provided AND name = $2::varchar THEN updated_at ELSE NOW() END WHERE id = $1`, id, b.name); err != nil {
			return fmt.Errorf("saving a chat connection: %w", err)
		}
		if provided {
			return nil
		}
		return recordConnection(ctx, tx, id, b.provider, "", "changed", configEditor)
	})
	return id, err
}

// ChatWorkspaces implements ConnectionSource.
func (c *Connections) ChatWorkspaces(ctx context.Context, provider string) ([]chat.Workspace, error) {
	rows, err := c.db.Query(ctx, `SELECT id, workspace_id, workspace_name, provided, enabled, bot_token_encrypted IS NOT NULL, updated_at FROM chat_connections WHERE provider = $1 ORDER BY created_at, id`, provider)
	if err != nil {
		return nil, fmt.Errorf("listing chat connections: %w", err)
	}
	defer rows.Close()
	var out []chat.Workspace
	for rows.Next() {
		w := chat.Workspace{Provider: provider}
		var provided, enabled, stored bool
		if err := rows.Scan(&w.ConnectionID, &w.WorkspaceID, &w.Name, &provided, &enabled, &stored, &w.ChangedAt); err != nil {
			return nil, fmt.Errorf("reading a chat connection: %w", err)
		}
		_, configured := c.providedBot(w.ConnectionID)
		w.OK = configured || (enabled && stored && !provided)
		out = append(out, w)
	}
	return out, rows.Err()
}

// ChatCredentials implements ConnectionSource. A bot the configuration sets is answered from the configuration alone, whatever is stored.
func (c *Connections) ChatCredentials(ctx context.Context, id string) (*chat.Credentials, error) {
	out := &chat.Credentials{}
	var enabled bool
	err := c.db.QueryRow(ctx, `SELECT id, provider, workspace_id, workspace_name, bot_user_id, enabled FROM chat_connections WHERE id = $1`, id).
		Scan(&out.ConnectionID, &out.Provider, &out.WorkspaceID, &out.Name, &out.BotUserID, &enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConnection
	}
	if err != nil {
		return nil, fmt.Errorf("reading a chat connection: %w", err)
	}
	var t tokens
	if b, configured := c.providedBot(id); configured {
		t = b.tokens
	} else {
		if !enabled {
			return nil, ErrConnection
		}
		if t, err = c.stored(ctx, id); err != nil {
			return nil, err
		}
	}
	out.BotToken, out.AppToken, out.OK = t.bot, t.app, true
	return out, nil
}

// ChatLinkBase implements linkBaser.
func (c *Connections) ChatLinkBase(ctx context.Context, id string) (string, error) {
	var base string
	if err := c.db.QueryRow(ctx, `SELECT link_base FROM chat_connections WHERE id = $1`, id).Scan(&base); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("reading a chat connection: %w", err)
	}
	return base, nil
}

// ChatHealth implements healthRecorder: a nil err is a connection that works. Nothing in what is kept can be a token.
func (c *Connections) ChatHealth(ctx context.Context, creds *chat.Credentials, err error) {
	text := ""
	if err != nil {
		text = shortError(tokens{bot: creds.BotToken, app: creds.AppToken}.clean(err))
	}
	if _, dbErr := c.db.Exec(ctx, `UPDATE chat_connections SET last_error = $2, last_ok_at = CASE WHEN $2 = '' THEN NOW() ELSE last_ok_at END WHERE id = $1`, creds.ConnectionID, text); dbErr != nil && ctx.Err() == nil {
		log.Warn().Err(dbErr).Str("connection_id", creds.ConnectionID).Msg("Recording whether a chat connection works failed")
	}
}

// ChatCursor implements cursors: where a poll with these tokens carries on from. It starts again when the tokens change.
func (c *Connections) ChatCursor(creds *chat.Credentials) chat.Cursor {
	return storedCursor{db: c.db, id: creds.ConnectionID, key: tokens{bot: creds.BotToken, app: creds.AppToken}.key(creds.Provider)}
}

type storedCursor struct {
	db  *pgxpool.Pool
	id  string
	key string
}

func (s storedCursor) Load(ctx context.Context) (int64, error) {
	var at int64
	err := s.db.QueryRow(ctx, `SELECT cursor FROM chat_connections WHERE id = $1 AND token_key = $2`, s.id, s.key).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading where a chat connection carries on: %w", err)
	}
	return at, nil
}

func (s storedCursor) Save(ctx context.Context, at int64) error {
	if _, err := s.db.Exec(ctx, `UPDATE chat_connections SET cursor = $3 WHERE id = $1 AND token_key = $2`, s.id, s.key, at); err != nil {
		return fmt.Errorf("saving where a chat connection carries on: %w", err)
	}
	return nil
}

func shortError(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	return chat.Truncate(text, maxErrorLength)
}
