// Package githubconnect is "Connect to GitHub": a GitHub pipeline holds a grant from a GitHub App instead of an access token, and Marmot trades the grant for a short-lived installation token before the plugin sees its config.
//
// Where grants come from is a Provider. Open source Marmot has one, the instance's own GitHub App (package githubapp); Marmot Cloud adds its broker as a fallback, used when no instance app is set up. Grants carry their provider's prefix, so a pipeline keeps working whichever provider is the default when it runs.
//
// Grants and tokens are credentials. Nothing here logs them, and no error returned includes them.
package githubconnect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Installation is the GitHub App installation a grant was made for.
type Installation struct {
	ID          int64  `json:"id"`
	Account     string `json:"account"`
	AccountType string `json:"account_type"`
}

// Redemption is what redeeming a finished connect returns. Grant is a credential: it is stored only in a pipeline's encrypted config.
type Redemption struct {
	Grant             string       `json:"grant"`
	Installation      Installation `json:"installation"`
	Repositories      int          `json:"repositories"`
	WriteRepositories int          `json:"write_repositories"`
}

// Token is a GitHub installation token minted from a grant.
type Token struct {
	Value     string
	ExpiresAt time.Time
	// AppSlug names the GitHub App the token acts as, whose bot writes the plugin's comments; empty when the provider does not say.
	AppSlug string
}

// Error is a provider answer other than success, with an HTTP-like status so callers can tell a refusal from an outage. Message never carries a credential.
type Error struct {
	Op      string
	Status  int
	Message string
	// Missing names the GitHub permissions the App lacks for what was asked, such as contents write; Message then says how to grant them.
	Missing []string
	// Reason is why a tool gets no token, empty for anything else.
	Reason Reason
	// Person is who connected GitHub, by their login there, for those who manage pipelines only.
	Person string
	// Account is whose installation of the App it is about.
	Account string
	// RetryAfter is how long GitHub asked to be left alone, zero when it did not say.
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("github connect: %s: status %d", e.Op, e.Status)
	}
	return fmt.Sprintf("github connect: %s: status %d: %s", e.Op, e.Status, e.Message)
}

// Provider runs the connect flow and mints tokens from the grants it issued.
type Provider interface {
	// Session starts a connect and returns the URL to open in the user's browser. The browser comes back to returnURL with code and state query parameters, state being clientState.
	Session(ctx context.Context, returnURL, clientState string, write bool) (string, error)
	// Redeem trades the code the browser came back with for a grant.
	Redeem(ctx context.Context, code string) (*Redemption, error)
	// Token mints an installation token from a grant this provider issued.
	Token(ctx context.Context, grant string, write bool) (*Token, error)
	// GrantPrefix is how this provider's grants start, such as "mga1.".
	GrantPrefix() string
}

// Kind names where connections come from, for the UI.
type Kind string

const (
	// KindNone means connecting is not set up on this server.
	KindNone Kind = ""
	// KindApp is a GitHub App the instance's administrators set up.
	KindApp Kind = "app"
	// KindMarmot is Marmot's own GitHub App, through the Marmot Cloud broker.
	KindMarmot Kind = "marmot"
)

// AppProvider is the instance's own GitHub App, which an administrator may set up or remove at any time, so whether it is there is asked on every call.
type AppProvider interface {
	Provider
	// Configured reports whether an app is set up.
	Configured(ctx context.Context) (bool, error)
}

// Providers picks the provider for a new connect and routes each grant to the provider that issued it.
type Providers struct {
	// App is the instance's own GitHub App. It wins when set up.
	App AppProvider
	// Fallback is used when no app is set up; Marmot Cloud sets its broker here.
	Fallback Provider
}

// ErrNotAvailable is returned when no provider can start a connect.
var ErrNotAvailable = errors.New("connecting to GitHub is not set up on this server")

// Active returns the provider new connects go through, and its kind.
func (p *Providers) Active(ctx context.Context) (Provider, Kind, error) {
	if p == nil {
		return nil, KindNone, nil
	}
	if p.App != nil {
		ok, err := p.App.Configured(ctx)
		if err != nil {
			return nil, KindNone, err
		}
		if ok {
			return p.App, KindApp, nil
		}
	}
	if p.Fallback != nil {
		return p.Fallback, KindMarmot, nil
	}
	return nil, KindNone, nil
}

// For returns the provider that issued grant, by its prefix.
func (p *Providers) For(grant string) Provider {
	if p == nil {
		return nil
	}
	for _, pr := range []Provider{p.App, p.Fallback} {
		if pr != nil && strings.HasPrefix(grant, pr.GrantPrefix()) {
			return pr
		}
	}
	return nil
}

// Token mints from grant through the provider that issued it.
func (p *Providers) Token(ctx context.Context, grant string, write bool) (*Token, error) {
	pr := p.For(grant)
	if pr == nil {
		return nil, ErrNotConfigured
	}
	return pr.Token(ctx, grant, write)
}
