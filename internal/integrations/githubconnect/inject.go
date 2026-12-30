package githubconnect

import (
	"context"
	"errors"
	"fmt"
)

const (
	// PluginID is the plugin whose config can carry a connection.
	PluginID = "github"
	// ConnectionKey holds the grant in the GitHub plugin's config. It is a sensitive field, so it is encrypted at rest and masked in responses.
	ConnectionKey = "connection"
	// TokenKey is where the minted installation token goes.
	TokenKey = "token"
	// mask is what a sensitive field reads as in an API response; a config still holding it was never restored from what is stored.
	mask = "********"
	// baseURLKey is the plugin's API URL setting.
	baseURLKey = "base_url"
	// ownerKey is the plugin's setting for the user or organisation it reads.
	ownerKey = "owner"
	// appSlugKey tells the plugin which App's bot it writes as, so it only ever deletes its own comments. Only Marmot sets it, alongside a token it minted.
	appSlugKey = "app_slug"
)

// githubAPI lists the only base_url values a connection's token may be sent to. GitHub Apps connected here live on github.com, so their tokens are only good there; anything else would let whoever can edit or test a pipeline send a token minted from someone else's connection to a server of their own. Exact strings, not parsed URLs, so nothing can be smuggled past a parser.
var githubAPI = map[string]bool{"": true, "https://api.github.com": true, "https://api.github.com/": true}

var errOtherAPI = errors.New("a pipeline connected with Connect to GitHub only talks to api.github.com; clear the API URL, or use an access token for GitHub Enterprise Server")

// talksToGitHub reports whether a connection's token may be sent where config says. Every reserved key is matched in each spelling the plugin would read as it (see configKeys), or one Marmot does not see could win.
func talksToGitHub(config map[string]any) bool {
	for _, k := range configKeys(config, baseURLKey) {
		if base := config[k]; base != nil {
			if s, ok := base.(string); !ok || !githubAPI[s] {
				return false
			}
		}
	}
	return true
}

// ErrNotConfigured is returned for a config with a connection that no provider on this server issued.
var ErrNotConfigured = errors.New("this pipeline is connected with Connect to GitHub, but this Marmot cannot use the connection; connect to GitHub again or set an access token")

// minter is the part of *Providers injection needs.
type minter interface {
	Token(ctx context.Context, grant string, write bool) (*Token, error)
}

// Injector trades a GitHub pipeline's connection for an installation token just before the config reaches the plugin.
type Injector struct {
	minter minter
}

// NewInjector returns an injector minting through p. A nil p is a server that cannot connect: configs without a connection pass untouched and configs with one fail with ErrNotConfigured.
func NewInjector(p *Providers) *Injector {
	if p == nil {
		return &Injector{}
	}
	return &Injector{minter: p}
}

// Inject sets the token in a decrypted, in-memory GitHub config that has a connection and no token, and removes the connection, which the plugin never needs. It returns the keys it set, for the caller to redact from anything it records. Other plugins, and GitHub configs without a connection or with their own token, are left alone.
//
// write asks for a token that can push to the grant's write set; discovery, connection tests and queries ask for read.
//
// The config must never be persisted after this: the token is a live credential.
func (i *Injector) Inject(ctx context.Context, pluginID string, config map[string]any, write bool) ([]string, error) {
	if pluginID != PluginID {
		return nil, nil
	}
	return i.InjectConnection(ctx, config, write)
}

// InjectConnection is Inject for any plugin whose config takes a GitHub connection the same way the GitHub plugin's does, in its connection and token settings: a community plugin that declares the github sign-in. The caller decides that the plugin may have one.
func (i *Injector) InjectConnection(ctx context.Context, config map[string]any, write bool) ([]string, error) {
	if config == nil {
		return nil, nil
	}
	raw, present := config[ConnectionKey]
	if !present || raw == nil {
		return nil, nil
	}
	grant, ok := raw.(string)
	if !ok {
		return nil, errors.New("the GitHub connection is not a string")
	}
	if grant == "" {
		DeleteConfigKey(config, ConnectionKey)
		return nil, nil
	}
	if token, _ := config[TokenKey].(string); token != "" {
		// An access token set alongside wins; the plugin uses it as is.
		DeleteConfigKey(config, ConnectionKey)
		return nil, nil
	}
	if grant == mask {
		return nil, errors.New("the GitHub connection was not restored from the saved pipeline; connect to GitHub again")
	}
	if !talksToGitHub(config) {
		return nil, errOtherAPI
	}
	if i == nil || i.minter == nil {
		return nil, ErrNotConfigured
	}
	tok, err := i.minter.Token(ctx, grant, write)
	if err != nil {
		if errors.Is(err, ErrNotConfigured) {
			return nil, err
		}
		var ce *Error
		if errors.As(err, &ce) && len(ce.Missing) > 0 {
			// The App itself lacks the permission, so connecting again would not help; the message says how to grant it.
			return nil, errors.New(ce.Message)
		}
		if errors.As(err, &ce) && ce.Status == 403 && write {
			return nil, fmt.Errorf("the GitHub connection does not allow changes; connect to GitHub again and allow write access: %w", err)
		}
		return nil, fmt.Errorf("getting a GitHub token for the connection: %w", err)
	}
	SetConfigKey(config, TokenKey, tok.Value)
	DeleteConfigKey(config, ConnectionKey)
	if tok.AppSlug != "" {
		SetConfigKey(config, appSlugKey, tok.AppSlug)
	} else {
		DeleteConfigKey(config, appSlugKey)
	}
	return []string{TokenKey}, nil
}
