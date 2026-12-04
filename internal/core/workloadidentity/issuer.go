// Package workloadidentity makes Marmot an OIDC issuer for its own
// workloads. A pipeline, secret store or service account gets a
// short-lived token naming it, which the system it signs in to verifies
// against the keys Marmot publishes, so no long-lived credential exists on
// either side. The package keeps the signing keys, rotates them with an
// overlap, mints tokens and records every mint.
package workloadidentity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// TokenTTL is the token lifetime. Tokens are exchanged or presented at
// once and re-minted while a call runs, so this only needs to cover a
// refresh and clock skew.
const TokenTTL = 5 * time.Minute

// Claim names, prefixed to stay out of the standard namespace.
const (
	ClaimKind             = "marmot.io/kind"
	ClaimSecretStore      = "marmot.io/secret_store"
	ClaimSecretStoreID    = "marmot.io/secret_store_id"
	ClaimSecretStoreType  = "marmot.io/secret_store_type"
	ClaimPipeline         = "marmot.io/pipeline"
	ClaimPipelineID       = "marmot.io/pipeline_id"
	ClaimServiceAccount   = "marmot.io/service_account"
	ClaimServiceAccountID = "marmot.io/service_account_id"
	ClaimOperation        = "marmot.io/operation"
)

// Operations a token can be minted for.
const (
	OperationGet = "get"
	OperationPut = "put"
	// OperationDiscover and OperationSample are the pipeline runs: a
	// scheduled or triggered discovery, and a data preview for one asset.
	OperationDiscover = "discover"
	OperationSample   = "sample"
	// OperationTest is a connection test from the add or edit pipeline
	// form, made as the pipeline being set up.
	OperationTest = "test"
	// OperationQuery is a query run against the pipeline's source.
	OperationQuery = "query"
	// OperationTool is a Task's call to one of a pipeline's tools run
	// built in to Marmot, made as the pipeline.
	OperationTool = "tool"
)

// Kinds of workload. The kind prefixes the subject, so a binding on
// "secretStore:gcp-prod" cannot be satisfied by a service account of that name.
const (
	KindSecretStore    = "secretStore"
	KindServiceAccount = "serviceAccount"
	// KindPipeline is a pipeline whose plugin config signs in with
	// Marmot's identity.
	KindPipeline = "pipeline"
)

// Pipeline subject forms (Options.PipelineSubject).
const (
	// PipelineSubjectName is pipeline:<name>. Names are readable, but a
	// renamed pipeline loses its grants, and a new pipeline given a deleted
	// one's name gains them.
	PipelineSubjectName = "name"
	// PipelineSubjectID is pipeline-id:<uuid>, fixed for the pipeline's
	// life and never reused.
	PipelineSubjectID = "id"
)

// subjectKindPipelineID prefixes an id-based pipeline subject. It differs
// from KindPipeline so a binding on one form can never match the other.
const subjectKindPipelineID = "pipeline-id"

var (
	ErrNoAudience     = errors.New("workload identity token needs an audience")
	ErrInvalidIssuer  = errors.New("invalid workload identity issuer")
	ErrNoKeyAvailable = errors.New("workload identity signing key is not available")
	// ErrNoPipelineID is returned for a pipeline token in the id subject
	// form before the pipeline has been saved and so has no id.
	ErrNoPipelineID = errors.New("this server names pipelines by id in identity tokens, so save the pipeline first")
)

// Claims describes the workload a token is minted for. The subject is
// Kind plus the matching name or id; ids ride along so a binding can also
// be made on something a rename cannot change.
type Claims struct {
	Kind      string
	Store     string
	StoreID   string
	StoreType string
	// Pipeline is the schedule's name, which whoever may create a pipeline
	// chooses; PipelineID is fixed for its life.
	Pipeline   string
	PipelineID string
	// ServiceAccount also names the account reading through a store.
	ServiceAccount   string
	ServiceAccountID string
	// Operation is one of the Operation constants.
	Operation string
	Audience  string
	// Actor is who the call is made for, such as a user or a task run, for
	// the mint audit only: it is not a claim.
	Actor string
}

// Subject returns the token subject for a kind and name.
func Subject(kind, name string) string {
	return kind + ":" + name
}

// PipelineSubject returns a pipeline's subject in the given form. It is
// empty in the id form for a pipeline not yet saved.
func PipelineSubject(form, name, id string) string {
	if form == PipelineSubjectID {
		if id == "" {
			return ""
		}
		return Subject(subjectKindPipelineID, id)
	}
	return Subject(KindPipeline, name)
}

func (c Claims) subject(pipelineForm string) (string, error) {
	switch c.Kind {
	case KindSecretStore:
		if c.Store == "" {
			return "", fmt.Errorf("workload identity token for a store needs the store name")
		}
		return Subject(KindSecretStore, c.Store), nil
	case KindServiceAccount:
		if c.ServiceAccount == "" {
			return "", fmt.Errorf("workload identity token for a service account needs the account name")
		}
		return Subject(KindServiceAccount, c.ServiceAccount), nil
	case KindPipeline:
		if pipelineForm == PipelineSubjectID {
			if c.PipelineID == "" {
				return "", ErrNoPipelineID
			}
			return PipelineSubject(pipelineForm, c.Pipeline, c.PipelineID), nil
		}
		if c.Pipeline == "" {
			return "", fmt.Errorf("workload identity token for a pipeline needs the pipeline name")
		}
		return PipelineSubject(pipelineForm, c.Pipeline, c.PipelineID), nil
	default:
		return "", fmt.Errorf("workload identity token needs a kind")
	}
}

// Options configure an Issuer beyond its URL and keys.
type Options struct {
	// Audit records every mint. Nil records nothing, for tests and tools
	// that never mint.
	Audit Auditor
	// PipelineSubject is PipelineSubjectName (the default) or
	// PipelineSubjectID.
	PipelineSubject string
}

// Issuer mints tokens and publishes the keys to verify them.
type Issuer struct {
	issuer string
	keys   KeyStore
	opts   Options
	now    func() time.Time

	mu       sync.RWMutex
	set      *keySet
	loadedAt time.Time
}

// ParseIssuer normalises an issuer URL to what cloud providers accept:
// an https origin (http for loopback only) without trailing slash.
func ParseIssuer(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidIssuer, err)
	}
	host := u.Hostname()
	loopback := host == "localhost" || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
	switch {
	case u.Host == "":
		return "", fmt.Errorf("%w: %q has no host", ErrInvalidIssuer, raw)
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback:
	default:
		return "", fmt.Errorf("%w: %q must use https (http is allowed for localhost only)", ErrInvalidIssuer, raw)
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("%w: %q must be an origin with no path, query, fragment or credentials", ErrInvalidIssuer, raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// New returns an issuer for the URL where the well-known documents are
// served. Validate it with ParseIssuer first.
func New(issuer string, keys KeyStore, opts ...Options) *Issuer {
	i := &Issuer{issuer: strings.TrimSuffix(issuer, "/"), keys: keys, now: time.Now}
	if len(opts) > 0 {
		i.opts = opts[0]
	}
	if i.opts.PipelineSubject != PipelineSubjectID {
		i.opts.PipelineSubject = PipelineSubjectName
	}
	return i
}

// Prepare loads or generates the signing keys. Call it at startup so a
// broken key store fails the boot, not the first pipeline run.
func (i *Issuer) Prepare(ctx context.Context) error {
	_, err := i.keySet(ctx)
	return err
}

// IssuerURL is the iss claim and the base of the well-known documents.
func (i *Issuer) IssuerURL() string {
	return i.issuer
}

// JWKSURL is where the issuer publishes its public keys.
func (i *Issuer) JWKSURL() string {
	return i.issuer + "/.well-known/jwks.json"
}

// PipelineSubjectForm is the form pipeline subjects take on this server.
func (i *Issuer) PipelineSubjectForm() string {
	return i.opts.PipelineSubject
}

// PipelineSubject is the subject a pipeline's tokens carry on this server,
// empty in the id form for a pipeline not yet saved.
func (i *Issuer) PipelineSubject(name, id string) string {
	return PipelineSubject(i.opts.PipelineSubject, name, id)
}

// Mint signs a token for the workload described by c and records the mint.
// A mint that cannot be recorded is refused: every token a system trusts
// must be traceable to a call.
func (i *Issuer) Mint(ctx context.Context, c Claims) (string, error) {
	subject, err := c.subject(i.opts.PipelineSubject)
	if err != nil {
		return "", err
	}
	if c.Audience == "" {
		return "", ErrNoAudience
	}
	set, err := i.keySet(ctx)
	if err != nil {
		return "", err
	}
	now := i.now()
	key := set.signing(now)
	if key == nil {
		return "", ErrNoKeyAvailable
	}

	jti := uuid.NewString()
	// Every claim is present, empty when it does not apply: on GCP an
	// attribute mapping that reads a missing claim fails the exchange.
	claims := jwt.MapClaims{
		"iss":                 i.issuer,
		"sub":                 subject,
		"aud":                 c.Audience,
		"iat":                 now.Unix(),
		"nbf":                 now.Unix(),
		"exp":                 now.Add(TokenTTL).Unix(),
		"jti":                 jti,
		ClaimKind:             c.Kind,
		ClaimSecretStore:      c.Store,
		ClaimSecretStoreID:    c.StoreID,
		ClaimSecretStoreType:  c.StoreType,
		ClaimPipeline:         c.Pipeline,
		ClaimPipelineID:       c.PipelineID,
		ClaimServiceAccount:   c.ServiceAccount,
		ClaimServiceAccountID: c.ServiceAccountID,
		ClaimOperation:        c.Operation,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = key.id
	signed, err := token.SignedString(key.private)
	if err != nil {
		return "", fmt.Errorf("signing workload identity token: %w", err)
	}
	if i.opts.Audit != nil {
		if err := i.opts.Audit.RecordMint(ctx, MintRecord{
			MintedAt: now, JTI: jti, KeyID: key.id, Kind: c.Kind, Subject: subject,
			Audience: c.Audience, Operation: c.Operation, Actor: c.Actor,
		}); err != nil {
			return "", fmt.Errorf("recording the workload identity mint: %w", err)
		}
	}
	return signed, nil
}

// Discovery is the OpenID Provider Configuration: only what a relying
// party verifying tokens needs, so no authorization endpoint.
type Discovery struct {
	Issuer                           string   `json:"issuer"`
	JWKSURI                          string   `json:"jwks_uri"`
	ResponseTypesSupported           []string `json:"response_types_supported"`
	SubjectTypesSupported            []string `json:"subject_types_supported"`
	IDTokenSigningAlgValuesSupported []string `json:"id_token_signing_alg_values_supported"`
	ClaimsSupported                  []string `json:"claims_supported"`
	ScopesSupported                  []string `json:"scopes_supported"`
}

// Discovery returns the provider configuration for this issuer.
func (i *Issuer) Discovery() Discovery {
	return Discovery{
		Issuer:                           i.issuer,
		JWKSURI:                          i.JWKSURL(),
		ResponseTypesSupported:           []string{"id_token"},
		SubjectTypesSupported:            []string{"public"},
		IDTokenSigningAlgValuesSupported: []string{"RS256"},
		ClaimsSupported: []string{
			"iss", "sub", "aud", "iat", "nbf", "exp", "jti",
			ClaimKind, ClaimSecretStore, ClaimSecretStoreID, ClaimSecretStoreType,
			ClaimPipeline, ClaimPipelineID, ClaimServiceAccount, ClaimServiceAccountID, ClaimOperation,
		},
		ScopesSupported: []string{"openid"},
	}
}
