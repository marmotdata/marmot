package googleworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	admin "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	drive "google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iamcredentials/v1"
	"google.golang.org/api/option"
)

// Google OAuth scopes, asked for per operation, so the domain-wide delegation entry needs only those its pipeline uses.
const (
	scopeGroupRead   = admin.AdminDirectoryGroupReadonlyScope
	scopeOrgUnitRead = admin.AdminDirectoryOrgunitReadonlyScope
	scopeUserRead    = admin.AdminDirectoryUserReadonlyScope
	scopeMemberWrite = admin.AdminDirectoryGroupMemberScope
	scopeDriveRead   = drive.DriveReadonlyScope
	scopeReportsRead = reports.AdminReportsAuditReadonlyScope

	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	// googleTokenURL is where a signed delegation assertion is traded for an access token. There is no setting to change it, so an assertion is only ever sent to Google.
	googleTokenURL = "https://oauth2.googleapis.com/token"         //nolint:gosec // G101: a URL, not a credential
	jwtBearerGrant = "urn:ietf:params:oauth:grant-type:jwt-bearer" //nolint:gosec // G101: an OAuth URN, not a credential

	// pageSize is what a directory list asks for; Google caps groups and members at 200.
	pageSize = 200
	// maxPages bounds one list, so a server that keeps sending a page token cannot keep a run going for ever.
	maxPages = 1000
	// requestTimeout bounds one request.
	requestTimeout = 60 * time.Second
	userAgent      = "marmot-plugin-googleworkspace"
)

// services holds Google's official API clients, each built for the scopes one operation needs.
type services struct {
	dir     *admin.Service
	drive   *drive.Service
	reports *reports.Service
}

// connect builds the clients for one operation. Every request, the token requests included, leaves through the SDK's HTTP client, so a sandboxed plugin reaches Google through the host.
func (s *Source) connect(ctx context.Context, config *Config, scopes []string, agent string) (*services, error) {
	ts, err := s.tokenSource(ctx, config, scopes)
	if err != nil {
		return nil, err
	}
	base := pluginsdk.HTTPClient(ctx)
	hc := &http.Client{
		Transport: &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, ts), Base: base.Transport},
		Timeout:   requestTimeout,
		// A redirect would carry the bearer token to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	opts := func(path string) []option.ClientOption {
		o := []option.ClientOption{option.WithHTTPClient(hc), option.WithUserAgent(agent)}
		if s.endpoint != "" {
			o = append(o, option.WithEndpoint(strings.TrimRight(s.endpoint, "/")+path))
		}
		return o
	}
	out := &services{}
	if out.dir, err = admin.NewService(ctx, opts("/")...); err != nil {
		return nil, fmt.Errorf("creating the Directory API client: %w", err)
	}
	if out.drive, err = drive.NewService(ctx, opts("/drive/v3/")...); err != nil {
		return nil, fmt.Errorf("creating the Drive API client: %w", err)
	}
	if out.reports, err = reports.NewService(ctx, opts("/")...); err != nil {
		return nil, fmt.Errorf("creating the Reports API client: %w", err)
	}
	return out, nil
}

// tokenSource signs in as the service account acting as admin_email, which is what domain-wide delegation is for: with a key, the key signs the assertion; federated, the pipeline's principal has Google sign it as the service account, so no key exists anywhere.
func (s *Source) tokenSource(ctx context.Context, config *Config, scopes []string) (oauth2.TokenSource, error) {
	if s.tokens != nil {
		return s.tokens, nil
	}
	// The token requests leave the same way as every other request.
	tokenCtx := context.WithValue(ctx, oauth2.HTTPClient, pluginsdk.HTTPClient(ctx))
	creds := config.Credentials
	if creds.Federated() {
		account := creds.ServiceAccount
		// The federated principal itself calls signJwt, so it must not first become the service account.
		creds.ServiceAccount = ""
		base, err := creds.TokenSource(tokenCtx, cloudPlatformScope)
		if err != nil {
			return nil, err
		}
		return newDelegatedTokens(tokenCtx, base, "", googleTokenURL, account, config.AdminEmail, scopes, time.Now)
	}
	key := []byte(creds.CredentialsJSON)
	if len(key) == 0 {
		data, err := os.ReadFile(creds.CredentialsFile)
		if err != nil {
			return nil, fmt.Errorf("reading the service account key file: %w", err)
		}
		key = data
	}
	jwt, err := google.JWTConfigFromJSON(key, scopes...)
	if err != nil {
		return nil, fmt.Errorf("parsing the service account key: %w", err)
	}
	jwt.Subject = config.AdminEmail
	return jwt.TokenSource(tokenCtx), nil
}

// delegatedTokens is keyless domain-wide delegation: the IAM Credentials API signs, as the service account, the same assertion a key would sign, naming the admin as its subject, and Google's token endpoint trades it for the admin's access token.
type delegatedTokens struct {
	ctx      context.Context
	iam      *iamcredentials.Service
	http     *http.Client
	tokenURL string
	account  string
	subject  string
	scope    string
	now      func() time.Time
}

func newDelegatedTokens(ctx context.Context, base oauth2.TokenSource, iamEndpoint, tokenURL, account, subject string, scopes []string, now func() time.Time) (oauth2.TokenSource, error) {
	hc := pluginsdk.HTTPClient(ctx)
	iamClient := &http.Client{
		Transport:     &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, base), Base: hc.Transport},
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	opts := []option.ClientOption{option.WithHTTPClient(iamClient), option.WithUserAgent(userAgent)}
	if iamEndpoint != "" {
		opts = append(opts, option.WithEndpoint(iamEndpoint))
	}
	svc, err := iamcredentials.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("creating the IAM Credentials client: %w", err)
	}
	d := &delegatedTokens{
		ctx: ctx, iam: svc, tokenURL: tokenURL, account: account, subject: subject,
		scope: strings.Join(scopes, " "), now: now,
		http: &http.Client{Transport: hc.Transport, Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	return oauth2.ReuseTokenSource(nil, d), nil
}

// Token signs a fresh assertion and trades it for an access token.
func (d *delegatedTokens) Token() (*oauth2.Token, error) {
	now := d.now().UTC()
	claims, err := json.Marshal(map[string]any{
		"iss":   d.account,
		"sub":   d.subject,
		"scope": d.scope,
		"aud":   d.tokenURL,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return nil, err
	}
	signed, err := d.iam.Projects.ServiceAccounts.SignJwt("projects/-/serviceAccounts/"+d.account, &iamcredentials.SignJwtRequest{Payload: string(claims)}).Context(d.ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("signing the delegation assertion as %s: %w", d.account, err)
	}
	form := url.Values{"grant_type": {jwtBearerGrant}, "assertion": {signed.SignedJwt}}
	req, err := http.NewRequestWithContext(d.ctx, http.MethodPost, d.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := d.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("trading the delegation assertion for a token: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading the token answer: %w", err)
	}
	var body struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &body)
	if resp.StatusCode != http.StatusOK || body.AccessToken == "" {
		msg := capText(oneLine(body.Error+": "+body.Description), 300)
		return nil, fmt.Errorf("trading the delegation assertion for a token: Google answered %d %s; check that the service account is authorised for domain-wide delegation with these scopes", resp.StatusCode, msg)
	}
	tok := &oauth2.Token{AccessToken: body.AccessToken, TokenType: body.TokenType}
	if body.ExpiresIn > 0 {
		tok.Expiry = now.Add(time.Duration(body.ExpiresIn) * time.Second)
	}
	return tok, nil
}

// statusOf returns the HTTP status of a Google API error, or 0 for any other error.
func statusOf(err error) int {
	var e *googleapi.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

// listPages reads every page of a list. call reads one page from a page token ("" for the first) and returns the next token.
func listPages(op string, call func(token string) (string, error)) error {
	token := ""
	seen := map[string]bool{}
	for range maxPages {
		next, err := call(token)
		if err != nil {
			return fmt.Errorf("%s: %w", op, err)
		}
		if next == "" {
			return nil
		}
		if seen[next] {
			return fmt.Errorf("%s: Google sent the same page token twice", op)
		}
		seen[next] = true
		token = next
	}
	return fmt.Errorf("%s: more than %d pages", op, maxPages)
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// oneLine drops control characters and folds whitespace, so text from Google cannot forge log lines or break a list.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
