package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// LoginBinding ties one sign-in at an identity provider to the browser that started it. The PKCE verifier means only whoever started the sign-in can redeem its code, and the nonce means an ID token issued for another sign-in is not accepted for this one. Both are kept by that browser alone, in a cookie scripts cannot read.
type LoginBinding struct {
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
}

var (
	// ErrNotBound means a callback arrived with no sign-in to check it against, so it was not started by this browser.
	ErrNotBound = errors.New("this sign-in was not started here")
	// ErrNonceMismatch means the ID token was issued for a different sign-in.
	ErrNonceMismatch = errors.New("the ID token was not issued for this sign-in")
	// ErrIssuedToAnotherClient means the ID token's authorised party is a client other than Marmot.
	ErrIssuedToAnotherClient = errors.New("the ID token was issued to another client")
)

// NewLoginBinding returns a fresh verifier and nonce for one sign-in.
func NewLoginBinding() LoginBinding {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return LoginBinding{Verifier: oauth2.GenerateVerifier(), Nonce: base64.RawURLEncoding.EncodeToString(nonce)}
}

// Valid reports whether the binding came from NewLoginBinding rather than being missing.
func (b LoginBinding) Valid() bool {
	return len(b.Verifier) >= 43 && b.Nonce != ""
}

// authOptions are the authorization request parameters that bind the sign-in: an S256 challenge always and the nonce for an OIDC provider.
func (b LoginBinding) authOptions(withNonce bool, extra ...oauth2.AuthCodeOption) []oauth2.AuthCodeOption {
	opts := append([]oauth2.AuthCodeOption{oauth2.AccessTypeOnline, oauth2.S256ChallengeOption(b.Verifier)}, extra...)
	if withNonce {
		opts = append(opts, oidc.Nonce(b.Nonce))
	}
	return opts
}

// exchange redeems the code with the binding's verifier, refusing first when there is no binding to redeem it with.
func (b LoginBinding) exchange(ctx context.Context, cfg *oauth2.Config, code string) (*oauth2.Token, error) {
	if !b.Valid() {
		return nil, ErrNotBound
	}
	return cfg.Exchange(ctx, code, oauth2.VerifierOption(b.Verifier))
}

// checkIDToken refuses an ID token that does not carry this sign-in's nonce or was issued to another client: OpenID Connect has the authorised party, azp, name the client the token was issued to, and when the token names several audiences it must say which one that is.
func (b LoginBinding) checkIDToken(idToken *oidc.IDToken, clientID string) error {
	if !b.Valid() || subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(b.Nonce)) != 1 {
		return ErrNonceMismatch
	}
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return fmt.Errorf("reading ID token claims: %w", err)
	}
	if claims.AuthorizedParty != "" && claims.AuthorizedParty != clientID {
		return ErrIssuedToAnotherClient
	}
	if claims.AuthorizedParty == "" && len(idToken.Audience) > 1 {
		return ErrIssuedToAnotherClient
	}
	return nil
}
