package tasks

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// An alert source lets an alerting system, or anything that can sign a request, start tasks. It belongs to the instance, not to a task: one Alertmanager is set up once, by an administrator, and any task can name it. A request starts only the tasks that listen to its source and chooses nothing about them: not which, nor who they run as, what they may use or which model answers. Anyone who has the URL and the secret can send to it, so what arrives is treated as untrusted from end to end: it is authenticated before it is parsed, bounded, deduplicated and rate limited, and every label is text for the model, never an instruction and never a target beyond what a task's bindings already allow.

const (
	// MaxWebhookBody bounds a webhook request body.
	MaxWebhookBody = 256 << 10
	// webhookMaxSkew is how old or how far ahead a signature's timestamp may be.
	webhookMaxSkew = 5 * time.Minute
	// maxWebhookAlerts bounds the alerts one request may carry that are looked at; the rest are ignored.
	maxWebhookAlerts = 50
	maxLabels        = 32
	maxLabelKey      = 100
	maxLabelValue    = 300
	maxAlertDetail   = 1000
	// maxPayload is how much of a generic webhook's body is kept for the agent.
	maxPayload = 4000
	// maxIdempotencyKey bounds an Idempotency-Key.
	maxIdempotencyKey = 255

	// Per endpoint, per replica: a burst, then a steady rate. Generous for an alerting system, small for anyone trying to flood a task.
	webhookBurst  = 20
	webhookPerMin = 60
)

// Webhook headers.
const (
	// HeaderWebhookSecret carries a Datadog webhook's secret, set as a custom header in Datadog's webhook integration.
	HeaderWebhookSecret = "X-Marmot-Webhook-Secret" //nolint:gosec // G101: a header name, not a secret
	// HeaderGrafanaSignature and HeaderGrafanaTimestamp are Grafana's HMAC headers: hex HMAC-SHA256 over "<timestamp>:<body>".
	HeaderGrafanaSignature = "X-Grafana-Alerting-Signature"
	HeaderGrafanaTimestamp = "X-Grafana-Alerting-Timestamp"
	// HeaderWebhookSignature and HeaderWebhookTimestamp sign a request to a generic webhook: "sha256=" and the hex HMAC-SHA256 over "<timestamp>.<body>", with the timestamp in Unix seconds.
	HeaderWebhookSignature = "X-Marmot-Signature"
	HeaderWebhookTimestamp = "X-Marmot-Timestamp"
	// HeaderIdempotencyKey names what a generic webhook's request is about, so the same thing sent again counts once. Without it, that is the body.
	HeaderIdempotencyKey = "Idempotency-Key"
)

// Alert providers: the alerting systems an alert source can be, and generic for anything else that can sign a request.
const (
	ProviderAlertmanager = "alertmanager"
	ProviderGrafana      = "grafana"
	ProviderDatadog      = "datadog"
	ProviderGeneric      = "generic"
)

// AlertProviders lists the providers, in the order the picker shows them.
var AlertProviders = []string{ProviderAlertmanager, ProviderGrafana, ProviderDatadog, ProviderGeneric}

const maxAlertSources = 50

// AlertSource is an alerting system set up to send to Marmot, without its secret.
type AlertSource struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	// URL is where the alerting system sends to. Its last part is unguessable and, with the secret, authenticates the sender. Only returned to administrators.
	URL       string    `json:"url,omitempty"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	RotatedAt time.Time `json:"rotated_at"`
	// Auth is how the secret is sent, for the provider.
	Auth string `json:"auth,omitempty"`
} // @name TaskAlertSource

// AlertSourceSecret is an alert source with its secret, returned once when it is made or rotated. Marmot keeps a hash of it, with an encrypted copy for the providers that sign with it, and never shows it again.
type AlertSourceSecret struct {
	AlertSource
	Secret string `json:"secret"`
} // @name TaskAlertSourceSecret

// AlertSourceInput names a new alert source.
type AlertSourceInput struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
} // @name TaskAlertSourceInput

func authFor(provider string) string {
	switch provider {
	case ProviderAlertmanager:
		return "Authorization: Bearer <secret> (http_config.authorization.credentials in Alertmanager)"
	case ProviderGrafana:
		return "HMAC-SHA256 signature: set the contact point's HMAC secret, header " + HeaderGrafanaSignature + " and timestamp header " + HeaderGrafanaTimestamp
	case ProviderDatadog:
		return "custom header " + HeaderWebhookSecret + ": <secret>"
	case ProviderGeneric:
		return "HMAC-SHA256 signature: header " + HeaderWebhookTimestamp + ": <Unix seconds> and header " + HeaderWebhookSignature + ": sha256=<hex HMAC-SHA256 of the timestamp, a full stop and the raw body, keyed with the secret>"
	}
	return ""
}

// signsWithSecret reports whether checking a provider's requests takes the secret itself, which is then kept encrypted. For the others its hash is enough.
func signsWithSecret(provider string) bool {
	return provider == ProviderGrafana || provider == ProviderGeneric
}

// mayManageSources returns nil for an administrator.
func mayManageSources(actor Actor) error {
	if actor.Principal == nil || !actor.Principal.IsAdmin() {
		return ErrAlertSourceAdminOnly
	}
	return nil
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Service) webhookURL(endpoint string) string {
	return strings.TrimRight(s.cfg.Actions.WebhookBaseURL, "/") + "/api/v1/hooks/tasks/" + endpoint
}

// newSecret makes an endpoint, a secret, its hash and, for a provider that signs with it, its sealed copy.
func (s *Service) newSecret(provider string) (endpoint, secret string, sum [sha256.Size]byte, sealed string, err error) {
	if endpoint, err = randomToken(); err != nil {
		return
	}
	if secret, err = randomToken(); err != nil {
		return
	}
	sum = sha256.Sum256([]byte(secret))
	if signsWithSecret(provider) {
		if s.secrets == nil {
			err = ErrWebhookNeedsKey
			return
		}
		if sealed, err = s.secrets.Encrypt([]byte(secret)); err != nil {
			err = fmt.Errorf("encrypting the alert source secret: %w", err)
		}
	}
	return
}

// CreateAlertSource sets up an alerting system to send to Marmot and returns its URL and secret, which are shown this once. Only an administrator may.
func (s *Service) CreateAlertSource(ctx context.Context, actor Actor, in AlertSourceInput) (*AlertSourceSecret, error) {
	if err := mayManageSources(actor); err != nil {
		return nil, err
	}
	name := strings.Join(strings.Fields(in.Name), " ")
	if err := checkText("name", name, 1, 100, false); err != nil {
		return nil, err
	}
	if !slices.Contains(AlertProviders, in.Provider) {
		return nil, invalid("provider", "must be "+strings.Join(AlertProviders, ", "))
	}
	endpoint, secret, sum, sealed, err := s.newSecret(in.Provider)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	var n int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_alert_sources`).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxAlertSources {
		return nil, invalid("name", fmt.Sprintf("an instance may have at most %d alert sources", maxAlertSources))
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO task_alert_sources (name, provider, endpoint_id, secret_sha256, secret_encrypted, created_by, created_at, rotated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7) RETURNING id`,
		name, in.Provider, endpoint, sum[:], sealed, actor.name(), now).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return nil, ErrAlertSourceExists
	}
	if err != nil {
		return nil, fmt.Errorf("saving the alert source: %w", err)
	}
	if err := actions.Append(ctx, tx, now, actions.Entry{Kind: EventAlertSourceCreated, Actor: actor.name(),
		Detail: map[string]any{"alert_source": name, "provider": in.Provider}}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	src, err := s.GetAlertSource(ctx, id)
	if err != nil {
		return nil, err
	}
	return &AlertSourceSecret{AlertSource: *src, Secret: secret}, nil
}

// RotateAlertSource replaces an alert source's URL and secret. The old ones stop working at once. Only an administrator may.
func (s *Service) RotateAlertSource(ctx context.Context, actor Actor, id string) (*AlertSourceSecret, error) {
	if err := mayManageSources(actor); err != nil {
		return nil, err
	}
	src, err := s.GetAlertSource(ctx, id)
	if err != nil {
		return nil, err
	}
	endpoint, secret, sum, sealed, err := s.newSecret(src.Provider)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if _, err := tx.Exec(ctx, `
		UPDATE task_alert_sources SET endpoint_id = $2, secret_sha256 = $3, secret_encrypted = $4, rotated_at = $5
		WHERE id = $1`, id, endpoint, sum[:], sealed, now); err != nil {
		return nil, fmt.Errorf("rotating the alert source: %w", err)
	}
	if err := actions.Append(ctx, tx, now, actions.Entry{Kind: EventAlertSourceRotated, Actor: actor.name(),
		Detail: map[string]any{"alert_source": src.Name, "provider": src.Provider}}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if src, err = s.GetAlertSource(ctx, id); err != nil {
		return nil, err
	}
	return &AlertSourceSecret{AlertSource: *src, Secret: secret}, nil
}

const alertSourceColumns = `id, name, provider, endpoint_id, created_by, created_at, rotated_at`

func (s *Service) scanAlertSource(row pgx.Row) (*AlertSource, error) {
	var (
		src      AlertSource
		endpoint string
	)
	if err := row.Scan(&src.ID, &src.Name, &src.Provider, &endpoint, &src.CreatedBy, &src.CreatedAt, &src.RotatedAt); err != nil {
		return nil, err
	}
	src.URL, src.Auth = s.webhookURL(endpoint), authFor(src.Provider)
	utc(&src.CreatedAt, &src.RotatedAt)
	return &src, nil
}

// GetAlertSource returns an alert source with its URL, without its secret.
func (s *Service) GetAlertSource(ctx context.Context, id string) (*AlertSource, error) {
	src, err := s.scanAlertSource(s.store.db.QueryRow(ctx, `SELECT `+alertSourceColumns+` FROM task_alert_sources WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
		return nil, ErrAlertSourceNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading the alert source: %w", err)
	}
	return src, nil
}

// ListAlertSources returns every alert source, by name. withURL adds each one's URL, which only an administrator is given.
func (s *Service) ListAlertSources(ctx context.Context, withURL bool) ([]*AlertSource, error) {
	rows, err := s.store.db.Query(ctx, `SELECT `+alertSourceColumns+` FROM task_alert_sources ORDER BY lower(name)`)
	if err != nil {
		return nil, fmt.Errorf("listing alert sources: %w", err)
	}
	defer rows.Close()
	out := []*AlertSource{}
	for rows.Next() {
		src, err := s.scanAlertSource(rows)
		if err != nil {
			return nil, fmt.Errorf("reading an alert source: %w", err)
		}
		if !withURL {
			src.URL, src.Auth = "", ""
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// DeleteAlertSource removes an alert source; its URL stops working. Tasks that name it are left as they are and hear nothing from it. Only an administrator may.
func (s *Service) DeleteAlertSource(ctx context.Context, actor Actor, id string) error {
	if err := mayManageSources(actor); err != nil {
		return err
	}
	src, err := s.GetAlertSource(ctx, id)
	if err != nil {
		return err
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if _, err := tx.Exec(ctx, `DELETE FROM task_alert_sources WHERE id = $1`, id); err != nil {
		return fmt.Errorf("deleting the alert source: %w", err)
	}
	if err := actions.Append(ctx, tx, s.now(), actions.Entry{Kind: EventAlertSourceDeleted, Actor: actor.name(),
		Detail: map[string]any{"alert_source": src.Name, "provider": src.Provider}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReadWebhookBody reads the body of a request to a webhook, before anything is known of its sender: at most MaxWebhookBody of it, and none of one that says it is longer. It returns ErrWebhookTooLarge past that.
func ReadWebhookBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.ContentLength > MaxWebhookBody {
		return nil, ErrWebhookTooLarge
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxWebhookBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, ErrWebhookTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("reading the webhook's body: %w", err)
	}
	return body, nil
}

// HandleWebhook authenticates and handles one request to an alert source and returns how many of its alerts matched a task. body comes from ReadWebhookBody. ErrWebhookUnauthorised is the answer for a caller without the URL and the secret, whichever was wrong; ErrWebhookNotFound is one too.
func (s *Service) HandleWebhook(ctx context.Context, endpoint string, header http.Header, body []byte) (int, error) {
	now := s.now().UTC()
	if !s.hooks.Allow("endpoint:"+endpoint, now) {
		return 0, ErrWebhookRateLimited
	}
	if len(body) > MaxWebhookBody {
		return 0, ErrWebhookTooLarge
	}
	if len(endpoint) < 40 || len(endpoint) > 64 {
		return 0, ErrWebhookNotFound
	}
	var (
		id, name, provider, sealed string
		secretSum                  []byte
	)
	err := s.store.db.QueryRow(ctx, `
		SELECT id, name, provider, secret_sha256, secret_encrypted FROM task_alert_sources WHERE endpoint_id = $1`, endpoint).
		Scan(&id, &name, &provider, &secretSum, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrWebhookNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("reading the alert source: %w", err)
	}
	rejected := func(why error) {
		if err := s.store.logEvent(ctx, now, actions.Entry{Kind: EventWebhookRejected, Actor: "webhook",
			Detail: map[string]any{"alert_source": name, "provider": provider, "reason": why.Error()}}); err != nil {
			log.Warn().Err(err).Msg("Recording a rejected webhook failed")
		}
	}
	signed, err := s.verifyWebhook(provider, secretSum, sealed, header, body, now)
	if err != nil {
		rejected(err)
		return 0, ErrWebhookUnauthorised
	}
	accepted, err := s.deliverWebhook(ctx, id, name, provider, header, body, signed, now)
	if errors.Is(err, ErrWebhookReplayed) {
		rejected(err)
	}
	return accepted, err
}

// deliverWebhook starts the tasks that listen to the source with what an authenticated request says. The signature of a generic one is used up in the transaction that records what it says, so a request Marmot failed to record may be sent again as it is, and one it recorded may not.
func (s *Service) deliverWebhook(ctx context.Context, id, name, provider string, header http.Header, body []byte, signed webhookSignature, now time.Time) (int, error) {
	var (
		alerts []*AlertEvent
		err    error
	)
	if provider == ProviderGeneric {
		alerts, err = parseGenericWebhook(header, body, now)
	} else {
		alerts, err = parseWebhook(provider, body, now)
	}
	if err != nil {
		return 0, invalid("body", err.Error())
	}
	tasks, err := s.store.eventTasks(ctx, SourceAlert)
	if err != nil {
		return 0, err
	}
	type heard struct {
		ev      *incoming
		matched []*Task
		id      string
	}
	events := make([]*heard, 0, len(alerts))
	for _, a := range alerts {
		a.Plugin, a.Source = provider, name
		a.Fingerprint = webhookFingerprint(id, provider, a.Event+"|"+a.Fingerprint)
		ev := a.incoming(SourceAlert)
		if matched := listening(tasks, ev); len(matched) > 0 {
			events = append(events, &heard{ev: ev, matched: matched})
		}
	}
	// Each is recorded under a lock on its fingerprint, taken in one order so that two requests with the same alerts never wait for each other
	inOrder := slices.SortedStableFunc(slices.Values(events), func(a, b *heard) int { return strings.Compare(a.ev.fingerprint, b.ev.fingerprint) })
	if _, err := s.store.inTx(ctx, func(tx pgx.Tx) (string, error) {
		if provider == ProviderGeneric {
			if err := useSignature(ctx, tx, id, signed); err != nil {
				return "", err
			}
		}
		for _, h := range inOrder {
			var err error
			if h.id, err = recordEvent(ctx, tx, h.ev, "", h.matched, s.now()); err != nil {
				return "", err
			}
		}
		return "", nil
	}); err != nil {
		return 0, err
	}
	accepted := 0
	for _, h := range events {
		if h.id != "" {
			accepted++
			s.decideAll(ctx, h.matched, h.ev, h.id)
		}
	}
	return accepted, nil
}

func webhookFingerprint(sourceID, provider, alert string) string {
	h := sha256.New()
	for _, part := range []string{"marmot alert source fingerprint v1", sourceID, provider, alert} {
		fmt.Fprintf(h, "%d:%s;", len(part), part)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// webhookSignature is a signature that verified and the time it was made for.
type webhookSignature struct {
	mac []byte
	at  time.Time
}

// verifyWebhook checks a request carries the webhook's secret, in the way its kind sends it, and returns the signature of one that is signed. Every comparison is constant time, and a webhook without a secret on record fails rather than letting anything through. The errors say what was wrong for the action log and never hold what was sent.
func (s *Service) verifyWebhook(kind string, secretSum []byte, sealed string, header http.Header, body []byte, now time.Time) (webhookSignature, error) {
	none := webhookSignature{}
	if len(secretSum) != sha256.Size {
		return none, errors.New("the webhook has no secret")
	}
	matches := func(presented string) bool {
		if presented == "" {
			return false
		}
		sum := sha256.Sum256([]byte(presented))
		return subtle.ConstantTimeCompare(sum[:], secretSum) == 1
	}
	switch kind {
	case ProviderAlertmanager:
		token, ok := strings.CutPrefix(header.Get("Authorization"), "Bearer ")
		if !ok || !matches(strings.TrimSpace(token)) {
			return none, errors.New("no valid bearer secret")
		}
		return none, nil
	case ProviderDatadog:
		if !matches(header.Get(HeaderWebhookSecret)) {
			return none, errors.New("no valid secret header")
		}
		return none, nil
	case ProviderGrafana:
		return s.verifySignature(secretSum, sealed, header.Get(HeaderGrafanaTimestamp), ":", header.Get(HeaderGrafanaSignature), body, now)
	case ProviderGeneric:
		sig, ok := strings.CutPrefix(strings.TrimSpace(header.Get(HeaderWebhookSignature)), "sha256=")
		if !ok {
			return none, errors.New("no valid signature")
		}
		return s.verifySignature(secretSum, sealed, header.Get(HeaderWebhookTimestamp), ".", sig, body, now)
	}
	return none, errors.New("unknown alert provider")
}

// verifySignature checks sig is the hex HMAC-SHA256, keyed with the webhook's secret, of the timestamp, sep and the body, and that the timestamp is close to now.
func (s *Service) verifySignature(secretSum []byte, sealed, timestamp, sep, sig string, body []byte, now time.Time) (webhookSignature, error) {
	none := webhookSignature{}
	if s.secrets == nil || sealed == "" {
		return none, errors.New("the webhook's secret cannot be read")
	}
	secret, err := s.secrets.Decrypt(sealed)
	if err != nil {
		return none, errors.New("the webhook's secret cannot be read")
	}
	// The secret read back must still be the one whose hash is kept, so a swapped ciphertext cannot change what is accepted.
	if sum := sha256.Sum256(secret); subtle.ConstantTimeCompare(sum[:], secretSum) != 1 {
		return none, errors.New("the webhook's secret does not match its record")
	}
	sec, err := strconv.ParseInt(timestamp, 10, 64)
	// The upper bound keeps the arithmetic below from overflowing
	if err != nil || sec < 0 || sec > math.MaxInt32*2 {
		return none, errors.New("no valid signature timestamp")
	}
	at := time.Unix(sec, 0)
	if now.Sub(at) > webhookMaxSkew || at.Sub(now) > webhookMaxSkew {
		return none, errors.New("the signature timestamp is too old or too far ahead")
	}
	presented, err := hex.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(presented) != sha256.Size {
		return none, errors.New("no valid signature")
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp + sep))
	mac.Write(body)
	sum := mac.Sum(nil)
	if !hmac.Equal(sum, presented) {
		return none, errors.New("the signature does not verify")
	}
	return webhookSignature{mac: sum, at: at}, nil
}

// useSignature records that a request signed with sig was accepted, and returns ErrWebhookReplayed when it was before, whichever replica took it. The record outlives the time the timestamp counts by as much again, for replicas whose clocks differ.
func useSignature(ctx context.Context, tx pgx.Tx, sourceID string, sig webhookSignature) error {
	tag, err := tx.Exec(ctx, `
		INSERT INTO task_webhook_signatures (source_id, signature, expires_at) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`, sourceID, sig.mac, sig.at.Add(2*webhookMaxSkew))
	if err != nil {
		return fmt.Errorf("recording a webhook's signature: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrWebhookReplayed
	}
	return nil
}

// pruneSignatures forgets the signatures whose timestamps no longer count.
func (s *store) pruneSignatures(ctx context.Context, now time.Time) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM task_webhook_signatures WHERE expires_at < $1`, now); err != nil {
		return fmt.Errorf("pruning webhook signatures: %w", err)
	}
	return nil
}

// parseGenericWebhook makes the event of a request to a generic webhook. Its body is text for the agent and nothing is read out of it, so it names no target. Two requests are the same event when their Idempotency-Key is, or their body when they have none; the key is not signed, which is safe because a signature is accepted once whatever the key says.
func parseGenericWebhook(header http.Header, body []byte, now time.Time) ([]*AlertEvent, error) {
	if !utf8.Valid(body) {
		return nil, errors.New("must be UTF-8 text, such as JSON")
	}
	same := "body|" + hex.EncodeToString(sha256Of(body))
	if key := header.Get(HeaderIdempotencyKey); key != "" {
		if len(key) > maxIdempotencyKey {
			return nil, fmt.Errorf("the %s header is longer than %d bytes", HeaderIdempotencyKey, maxIdempotencyKey)
		}
		same = "key|" + key
	}
	// Credentials are taken out of the whole text before it is cut, so none is left half cut and unrecognised
	payload := llm.RedactSecrets(llm.Scrub(sanitizeText(string(body))))
	cut := truncate(payload, maxPayload)
	return []*AlertEvent{{
		Origin: AlertOriginWebhook, Event: EventWebhookReceived, Fingerprint: same, ObservedAt: now,
		Payload: cut, PayloadCut: cut != payload,
	}}, nil
}

func sha256Of(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// parseWebhook reads the alerts out of a body, each as starting to fire or resolving; a task chooses which of the two start it.
func parseWebhook(kind string, body []byte, now time.Time) ([]*AlertEvent, error) {
	switch kind {
	case ProviderAlertmanager, ProviderGrafana:
		// Grafana's webhook contact point sends Alertmanager's shape.
		var msg struct {
			Alerts []struct {
				Status      string            `json:"status"`
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
				StartsAt    time.Time         `json:"startsAt"`
				Fingerprint string            `json:"fingerprint"`
			} `json:"alerts"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			return nil, errors.New("not an alert notification")
		}
		var out []*AlertEvent
		for i, a := range msg.Alerts {
			if i >= maxWebhookAlerts {
				break
			}
			event := EventAlertFiring
			switch a.Status {
			case "firing":
			case "resolved":
				event = EventAlertResolved
			default:
				continue
			}
			labels := boundLabels(a.Labels)
			fp := a.Fingerprint
			if fp == "" {
				fp = labelsFingerprint(labels)
			}
			observed := a.StartsAt
			if observed.IsZero() || observed.After(now.Add(time.Minute)) {
				observed = now
			}
			out = append(out, &AlertEvent{
				Origin: AlertOriginWebhook, Event: event, Labels: labels, Fingerprint: truncate(fp, 200), ObservedAt: observed.UTC(),
				Detail: untrustedDetail(a.Annotations["summary"] + " " + a.Annotations["description"]),
				Target: targetFromLabels(labels),
			})
		}
		return out, nil
	case ProviderDatadog:
		var msg struct {
			ID         string          `json:"id"`
			AlertID    string          `json:"alert_id"`
			Transition string          `json:"alert_transition"`
			Title      string          `json:"title"`
			Tags       json.RawMessage `json:"tags"`
			Aggregate  string          `json:"aggreg_key"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			return nil, errors.New("not a Datadog alert: send the documented payload")
		}
		event := EventAlertFiring
		switch msg.Transition {
		case "Triggered", "Re-Triggered":
		case "Recovered":
			event = EventAlertResolved
		default:
			return nil, nil
		}
		labels := map[string]string{}
		var tags []string
		var joined string
		if json.Unmarshal(msg.Tags, &tags) != nil && json.Unmarshal(msg.Tags, &joined) == nil {
			tags = strings.Split(joined, ",")
		}
		for _, tag := range tags {
			if k, v, ok := strings.Cut(strings.TrimSpace(tag), ":"); ok && k != "" {
				labels[k] = v
			}
		}
		labels["alertname"] = msg.Title
		labels = boundLabels(labels)
		fp := msg.Aggregate
		if fp == "" {
			fp = msg.AlertID + "|" + labelsFingerprint(labels)
		}
		return []*AlertEvent{{
			Origin: AlertOriginWebhook, Event: event, Labels: labels, Fingerprint: truncate(fp, 200), ObservedAt: now,
			Detail: untrustedDetail(msg.Title), Target: targetFromLabels(labels),
		}}, nil
	}
	return nil, errors.New("unknown alert provider")
}

// boundLabels keeps a bounded number of labels, each bounded and printable.
func boundLabels(in map[string]string) map[string]string {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]string{}
	for _, k := range keys {
		if len(out) >= maxLabels {
			break
		}
		key := truncate(sanitizeLine(k), maxLabelKey)
		if key == "" {
			continue
		}
		out[key] = truncate(sanitizeLine(in[k]), maxLabelValue)
	}
	return out
}

func labelsFingerprint(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%d:%s=%d:%s;", len(k), k, len(labels[k]), labels[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// targetKinds are the labels a webhook alert's target is read from, in the order tried. The target only ever narrows what a run may act on: the binding's own scope still decides what is allowed at all, so a label can make a proposal impossible but never widen one.
var targetKinds = []string{"deployment", "statefulset", "daemonset", "cronjob", "job", "pod", "node"}

func targetFromLabels(labels map[string]string) *agent.AlertTarget {
	for _, k := range targetKinds {
		if name := labels[k]; name != "" {
			t := &agent.AlertTarget{Kind: "kubernetes/" + k, Name: name}
			if k != "node" {
				t.Namespace = labels["namespace"]
			}
			return t
		}
	}
	return nil
}

// untrustedDetail bounds the text that came with an event and takes credentials out of it: it is stored with the run it starts and shown to whoever may read that run.
func untrustedDetail(s string) string {
	return truncate(llm.RedactSecrets(sanitizeText(s)), maxAlertDetail)
}

// sanitizeText keeps printable text, with newlines.
func sanitizeText(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f) {
			out = append(out, r)
		}
	}
	return strings.TrimSpace(string(out))
}
