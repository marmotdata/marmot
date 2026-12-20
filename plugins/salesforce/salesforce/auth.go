package salesforce

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	tokenPath = "/services/oauth2/token" //nolint:gosec // G101: the token endpoint's path, not a credential
	// assertionLifetime is how long a JWT bearer assertion is valid; Salesforce allows at most three minutes.
	assertionLifetime = 3 * time.Minute
	jwtBearerGrant    = "urn:ietf:params:oauth:grant-type:jwt-bearer" //nolint:gosec // G101: the grant type's name, not a credential
)

// parsePrivateKey reads an RSA private key in PKCS #1 or PKCS #8 PEM form.
func parsePrivateKey(raw string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(raw)))
	if block == nil {
		return nil, errors.New("private_key: not a PEM private key")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("private_key: not an RSA private key in PKCS #1 or PKCS #8 form")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private_key: the JWT bearer flow signs with RS256, so the key must be RSA")
	}
	return key, nil
}

// assertion is the JWT the bearer flow presents: the app as issuer, the user as subject and the login server as audience, signed with the app's key.
func assertion(st *settings, now time.Time) (string, error) {
	claims := jwt.RegisteredClaims{
		Issuer:    st.ClientID,
		Subject:   st.Username,
		Audience:  jwt.ClaimStrings{st.login.String()},
		ExpiresAt: jwt.NewNumericDate(now.Add(assertionLifetime)),
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(st.key)
	if err != nil {
		return "", fmt.Errorf("signing the JWT bearer assertion: %w", err)
	}
	return signed, nil
}

// signIn trades the configured credentials for an access token and the org's instance URL. A connected config already carries both.
func (c *client) signIn(ctx context.Context) error {
	st := c.settings
	if st.flow == flowConnected {
		u, err := c.source.instanceURL(st.InstanceURL)
		if err != nil {
			return err
		}
		c.token, c.base = st.AccessToken, u
		return nil
	}
	form := url.Values{}
	switch st.flow {
	case flowJWT:
		a, err := assertion(st, c.source.clock())
		if err != nil {
			return err
		}
		form.Set("grant_type", jwtBearerGrant)
		form.Set("assertion", a)
	case flowClientCredentials:
		form.Set("grant_type", "client_credentials")
		form.Set("client_id", st.ClientID)
		form.Set("client_secret", st.ClientSecret)
	default:
		return fmt.Errorf("unknown sign-in flow %q", st.flow)
	}
	u := *st.login
	u.Path = tokenPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("building a Salesforce token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("signing in to Salesforce: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("reading Salesforce's token response: %w", err)
	}
	var out struct {
		AccessToken      string `json:"access_token"`
		InstanceURL      string `json:"instance_url"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		msg := http.StatusText(resp.StatusCode)
		if out.Error != "" {
			msg = capText(stripControl(strings.TrimSpace(out.Error+": "+out.ErrorDescription)), maxErrorMessage)
		}
		return &apiError{Status: resp.StatusCode, Message: "signing in: " + msg}
	}
	instance, err := c.source.instanceURL(out.InstanceURL)
	if err != nil {
		return fmt.Errorf("signing in: Salesforce's token response names an instance the plugin will not call: %w", err)
	}
	c.token, c.base = out.AccessToken, instance
	return nil
}
