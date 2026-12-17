package oauth2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/ory/fosite"
	"github.com/rs/zerolog/log"
)

const (
	// authorizeCodeLifespan is both the lifespan fosite is configured with and
	// the TTL of the rows behind a code, so the two cannot drift apart.
	authorizeCodeLifespan = 10 * time.Minute

	// PendingAuthorizeTTL is how long a browser has to finish signing in. It is
	// also the MaxAge of the oauth_session cookie pointing at the request.
	PendingAuthorizeTTL = 10 * time.Minute

	// LoginHandoffTTL is the window a browser has to redeem the ticket the SSO
	// callback set, which is one redirect away. It is also the MaxAge of the
	// cookie carrying the ticket.
	LoginHandoffTTL = 60 * time.Second

	// registrationTTL is how long a freshly registered client lives before
	// anyone has signed in with it. Registration is unauthenticated, so this
	// is the only thing bounding what an anonymous caller can leave behind:
	// it has to be short. Going from register to authorize takes seconds.
	registrationTTL = 10 * time.Minute

	// clientTTL is the life a client gets once a sign-in has completed with
	// it, measured from that sign-in. An MCP client that keeps signing in
	// never expires; the row the CLI leaves behind is gone the next day.
	clientTTL = 24 * time.Hour
)

// builtinCLIClient is the static client used by older CLI versions that skip
// dynamic registration. It never expires, so it is answered without a query.
var builtinCLIClient = &fosite.DefaultClient{
	ID:            "marmot-cli",
	Public:        true,
	RedirectURIs:  []string{"http://localhost"},
	GrantTypes:    []string{"authorization_code"},
	ResponseTypes: []string{"code"},
	Scopes:        []string{"openid"},
}

// Store is the fosite storage backend. It keeps nothing itself: every lookup
// goes to the Repository so that any replica can continue a login another
// replica started.
type Store struct {
	repo Repository
}

func NewStore(repo Repository) *Store {
	return &Store{repo: repo}
}

func (s *Store) GetClient(ctx context.Context, id string) (fosite.Client, error) {
	if id == builtinCLIClient.ID {
		return builtinCLIClient, nil
	}
	rec, err := s.repo.GetClient(ctx, id)
	if errors.Is(err, ErrNoRecord) {
		return nil, fosite.ErrNotFound
	}
	if err != nil {
		// Fosite turns any error here into "The requested OAuth 2.0 Client
		// does not exist", which is also what a genuinely unknown client
		// looks like. Log it so a database problem is not mistaken for one.
		log.Error().Err(err).Str("client_id", id).Msg("Failed to look up OAuth client")
		return nil, err
	}
	return rec.toFosite(), nil
}

// BuiltinCLIClientName is shown for the static client older CLI versions use, which never registers a name.
const BuiltinCLIClientName = "Marmot CLI"

// ClientName returns the name a client registered with, or "" when it gave none or has expired.
func (s *Store) ClientName(ctx context.Context, id string) string {
	if id == builtinCLIClient.ID {
		return BuiltinCLIClientName
	}
	rec, err := s.repo.GetClient(ctx, id)
	if err != nil {
		return ""
	}
	return rec.Name
}

// maxUnclaimedClients caps the clients registered and not yet signed in with. Registration is unauthenticated and rate limiting is off by default, so a new registration makes room by deleting the oldest unclaimed clients rather than being refused: a flood of registrations then cannot stop a real client registering, and what it costs is that a client registered and then left alone may have to register again. An unclaimed client has no grants or tokens, and neither a client someone signed in with nor one with a sign-in waiting on the consent screen is deleted, so those are bounded by their own leases and by rate limiting rather than by this cap. A var so tests can lower it.
var maxUnclaimedClients = 1000

// RegisterClient stores a dynamically registered client on a short lease, first trimming the oldest clients nobody has signed in with so it fits under maxUnclaimedClients.
// KeepClientAlive extends it once someone actually signs in.
func (s *Store) RegisterClient(ctx context.Context, client *ClientRecord) error {
	if err := s.repo.TrimUnclaimedClients(ctx, registrationTTL, maxUnclaimedClients-1); err != nil {
		return err
	}
	return s.repo.PutClient(ctx, client, registrationTTL)
}

// KeepClientAlive extends a client's life after a sign-in completed with it.
// Only authenticated steps call this. Reading a client does not extend it,
// because reading happens on the unauthenticated authorize endpoint and an
// anonymous caller could otherwise keep any number of rows alive for ever.
func (s *Store) KeepClientAlive(ctx context.Context, clientID string) error {
	if clientID == builtinCLIClient.ID {
		return nil
	}
	return s.repo.TouchClient(ctx, clientID, clientTTL)
}

func (s *Store) ClientAssertionJWTValid(_ context.Context, _ string) error {
	return nil
}

func (s *Store) SetClientAssertionJWT(_ context.Context, _ string, _ time.Time) error {
	return nil
}

func (s *Store) CreateAuthorizeCodeSession(ctx context.Context, code string, req fosite.Requester) error {
	data, err := encodeRequest(req)
	if err != nil {
		return err
	}
	return s.repo.PutSession(ctx, KindAuthorizeCode, code, data, authorizeCodeLifespan)
}

// GetAuthorizeCodeSession hydrates the session it is handed as well as the one
// it returns. Fosite validates the code against the caller's session before it
// swaps in the stored one, so leaving it empty would skip the expiry check.
func (s *Store) GetAuthorizeCodeSession(ctx context.Context, code string, session fosite.Session) (fosite.Requester, error) {
	data, err := s.repo.GetSession(ctx, KindAuthorizeCode, code)
	if errors.Is(err, ErrNoRecord) {
		return nil, fosite.ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	req, err := decodeRequest(ctx, data, s.GetClient)
	if err != nil {
		return nil, err
	}
	if stored, ok := req.GetSession().(*MarmotSession); ok {
		if into, ok := session.(*MarmotSession); ok && into != nil {
			stored.copyInto(into)
		}
	}
	return req, nil
}

// InvalidateAuthorizeCodeSession drops the code. Marmot mints its own JWT
// rather than calling fosite's NewAccessResponse, so fosite never reaches this;
// single use is enforced by GetPKCERequestSession consuming the PKCE row.
func (s *Store) InvalidateAuthorizeCodeSession(ctx context.Context, code string) error {
	return s.repo.DeleteSession(ctx, KindAuthorizeCode, code)
}

func (s *Store) CreatePKCERequestSession(ctx context.Context, signature string, req fosite.Requester) error {
	data, err := encodeRequest(req)
	if err != nil {
		return err
	}
	return s.repo.PutSession(ctx, KindPKCE, signature, data, authorizeCodeLifespan)
}

// GetPKCERequestSession consumes the row. This is what makes an authorization
// code single use: fosite reads the PKCE session once per token request and
// deletes it straight after, and doing both in one statement closes the window
// where two replicas redeem the same code at the same moment.
func (s *Store) GetPKCERequestSession(ctx context.Context, signature string, _ fosite.Session) (fosite.Requester, error) {
	data, err := s.repo.TakeSession(ctx, KindPKCE, signature)
	if errors.Is(err, ErrNoRecord) {
		return nil, fosite.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return decodeRequest(ctx, data, s.GetClient)
}

// DeletePKCERequestSession is a no-op: GetPKCERequestSession already removed
// the row.
func (s *Store) DeletePKCERequestSession(_ context.Context, _ string) error {
	return nil
}

// PutPendingAuthorize stores the authorize request a browser is signing in for,
// keyed by the id in the oauth_session cookie.
func (s *Store) PutPendingAuthorize(ctx context.Context, sessionID string, req fosite.AuthorizeRequester) error {
	data, err := encodeRequest(req)
	if err != nil {
		return err
	}
	return s.repo.PutSession(ctx, KindPendingAuth, sessionID, data, PendingAuthorizeTTL)
}

// GetPendingAuthorize returns ErrNoRecord when there is nothing pending.
func (s *Store) GetPendingAuthorize(ctx context.Context, sessionID string) (fosite.AuthorizeRequester, error) {
	data, err := s.repo.GetSession(ctx, KindPendingAuth, sessionID)
	if err != nil {
		return nil, err
	}
	return decodePendingAuthorize(ctx, data, s.GetClient)
}

func decodePendingAuthorize(ctx context.Context, data []byte, getClient clientLookup) (fosite.AuthorizeRequester, error) {
	req, err := decodeRequest(ctx, data, getClient)
	if err != nil {
		return nil, err
	}
	ar, ok := req.(fosite.AuthorizeRequester)
	if !ok {
		return nil, errors.New("stored pending authorize is not an authorize request")
	}
	return ar, nil
}

// TakePendingAuthorize reads and removes the pending request in one step, so approving it twice at once issues one code. It returns ErrNoRecord when it is already gone.
func (s *Store) TakePendingAuthorize(ctx context.Context, sessionID string) (fosite.AuthorizeRequester, error) {
	data, err := s.repo.TakeSession(ctx, KindPendingAuth, sessionID)
	if err != nil {
		return nil, err
	}
	return decodePendingAuthorize(ctx, data, s.GetClient)
}

func (s *Store) DeletePendingAuthorize(ctx context.Context, sessionID string) error {
	return s.repo.DeleteSession(ctx, KindPendingAuth, sessionID)
}

// MarkAppRevoked records that the person revoked the client at the given time. It is kept for as long as an authorization code lives, so a code the client was given before the revoke cannot be redeemed for a new grant afterwards.
func (s *Store) MarkAppRevoked(ctx context.Context, userID, clientID string, at time.Time) error {
	// The column is JSONB, so the time is stored as a JSON string
	data, err := json.Marshal(at.UTC())
	if err != nil {
		return err
	}
	return s.repo.PutSession(ctx, KindAppRevoked, appRevokedKey(userID, clientID), data, authorizeCodeLifespan)
}

// AppRevokedSince reports whether the person revoked the client at or after approvedAt, which means a code approved then must not be redeemed.
func (s *Store) AppRevokedSince(ctx context.Context, userID, clientID string, approvedAt time.Time) (bool, error) {
	data, err := s.repo.GetSession(ctx, KindAppRevoked, appRevokedKey(userID, clientID))
	if errors.Is(err, ErrNoRecord) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var revokedAt time.Time
	if err := json.Unmarshal(data, &revokedAt); err != nil {
		return false, err
	}
	return !revokedAt.Before(approvedAt), nil
}

func appRevokedKey(userID, clientID string) string {
	sum := sha256.Sum256([]byte(userID + "\x00" + clientID))
	return hex.EncodeToString(sum[:])
}

// PutLoginHandoff parks an authenticated user and how they signed in under a
// ticket, so the page it redirects to can trade the ticket for a token. The
// token is minted at redemption, so no credential sits in the database.
func (s *Store) PutLoginHandoff(ctx context.Context, ticket, userID, authMethod string) error {
	data, err := encodeLoginHandoff(userID, authMethod)
	if err != nil {
		return err
	}
	return s.repo.PutSession(ctx, KindLoginHandoff, hashTicket(ticket), data, LoginHandoffTTL)
}

// hashTicket keys a handoff by a digest rather than by the ticket itself. The
// ticket is what redeems a session, so a reader of the table should not be
// handed one. A fast hash is right here: the input is 32 bytes from
// crypto/rand, so there is no dictionary to attack.
func hashTicket(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return hex.EncodeToString(sum[:])
}

// TakeLoginHandoff redeems a ticket and returns the user id and auth method it
// was issued for. It returns ErrNoRecord when the ticket is unknown, expired or
// already spent.
func (s *Store) TakeLoginHandoff(ctx context.Context, ticket string) (userID, authMethod string, err error) {
	data, err := s.repo.TakeSession(ctx, KindLoginHandoff, hashTicket(ticket))
	if err != nil {
		return "", "", err
	}
	h, err := decodeLoginHandoff(data)
	return h.UserID, h.AuthMethod, err
}

// Marmot issues its own stateless JWTs rather than fosite access tokens, so
// nothing ever reads these back. They exist only to satisfy the interface.
func (s *Store) CreateAccessTokenSession(_ context.Context, _ string, _ fosite.Requester) error {
	return nil
}

func (s *Store) GetAccessTokenSession(_ context.Context, _ string, _ fosite.Session) (fosite.Requester, error) {
	return nil, fosite.ErrNotFound
}

func (s *Store) DeleteAccessTokenSession(_ context.Context, _ string) error {
	return nil
}

// Marmot does not issue refresh tokens; these are unused.
func (s *Store) CreateRefreshTokenSession(_ context.Context, _ string, _ string, _ fosite.Requester) error {
	return nil
}

func (s *Store) GetRefreshTokenSession(_ context.Context, _ string, _ fosite.Session) (fosite.Requester, error) {
	return nil, fosite.ErrNotFound
}

func (s *Store) DeleteRefreshTokenSession(_ context.Context, _ string) error {
	return nil
}

func (s *Store) RotateRefreshToken(_ context.Context, _ string, _ string) error {
	return nil
}

func (s *Store) RevokeRefreshToken(_ context.Context, _ string) error {
	return nil
}

func (s *Store) RevokeAccessToken(_ context.Context, _ string) error {
	return nil
}

func (s *Store) RevokeRefreshTokenMaybeGracePeriod(_ context.Context, _ string, _ string) error {
	return nil
}
