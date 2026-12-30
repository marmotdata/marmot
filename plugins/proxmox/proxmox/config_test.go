package proxmox

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHost(t *testing.T) {
	for host, want := range map[string]string{
		"pve.lan": "pve.lan:8006", "192.0.2.10": "192.0.2.10:8006", "pve.lan:443": "pve.lan:443",
		"https://pve.lan:8006": "pve.lan:8006", "https://pve.lan:8006/": "pve.lan:8006",
		"https://pve.lan:8006/#v1:0:=node%2Fpve:4:5:=x%": "pve.lan:8006",
		"https://pve.example.com":                        "pve.example.com:443", "https://[2001:db8::1]:8006": "[2001:db8::1]:8006",
	} {
		s, err := parseConfig(pluginsdk.RawConfig{"host": host, "token": secret})
		require.NoError(t, err, host)
		assert.Equal(t, want, s.address, host)
	}
}

func TestToken(t *testing.T) {
	for token, want := range map[string]string{
		secret:                              "root@pam!marmot",
		"root@pam!other=" + secret:          "root@pam!other",
		" PVEAPIToken=me@pve!a.b=" + secret: "me@pve!a.b",
		"a!b=c@my-realm!x1=" + secret:       "a!b=c@my-realm!x1",
	} {
		s, err := parseConfig(pluginsdk.RawConfig{"host": "pve", "token": token})
		require.NoError(t, err, token)
		assert.Equal(t, want, s.apiToken.name)
		assert.Equal(t, secret, s.secret)
	}
}

func TestValidateRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		config pluginsdk.RawConfig
		says   string
	}{
		"no address":         {pluginsdk.RawConfig{"token": canary}, "host is required"},
		"no token":           {pluginsdk.RawConfig{"host": "pve"}, "token is required"},
		"plain http":         {pluginsdk.RawConfig{"host": "http://pve:8006", "token": canary}, "only over https"},
		"password":           {pluginsdk.RawConfig{"host": "https://me:" + canary + "@pve:8006", "token": canary}, "leave the user and password out"},
		"broken address":     {pluginsdk.RawConfig{"host": "https://me:" + canary + "@pve:x", "token": canary}, "must look like"},
		"path":               {pluginsdk.RawConfig{"host": "https://pve:8006/api2", "token": canary}, "a name and a port only"},
		"half a token":       {pluginsdk.RawConfig{"host": "pve", "token": "root@pam!" + canary}, "the token must be"},
		"half a tools token": {pluginsdk.RawConfig{"host": "pve", "token": secret, "tools": obj{"token": canary}}, "the whole of it"},
		"a guest by name":    {pluginsdk.RawConfig{"host": "pve", "token": secret, "tools": obj{"marmot_guest": "docker"}}, "number of the guest"},
		"SHA-1":              {pluginsdk.RawConfig{"host": "pve", "token": canary, "certificate_fingerprint": strings.Repeat("ab:", 19) + "ab"}, "SHA-1"},
		"not one":            {pluginsdk.RawConfig{"host": "pve", "token": canary, "certificate_fingerprint": "yes"}, "64 characters"},
	} {
		_, err := (&Source{}).Validate(tc.config)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), tc.says, name)
		assert.NotContains(t, err.Error(), canary, name)
	}
}

func TestFieldsInView(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateConfigSpec(Meta().ConfigSpec))
	var inView []string
	for _, f := range Meta().ConfigSpec {
		assert.NotEmpty(t, f.Description, f.Name)
		assert.Equal(t, f.Name == "token", f.Sensitive, f.Name)
		if f.Name == "tools" {
			assert.Equal(t, "Tools", f.Group)
			assert.False(t, f.Required)
			for _, child := range f.Fields {
				assert.NotEmpty(t, child.Description, child.Name)
				assert.Equal(t, child.Name == "token", child.Sensitive, child.Name)
			}
			assert.Len(t, f.Fields, 2)
			continue
		}
		if f.Group == "" {
			inView = append(inView, f.Name)
			continue
		}
		assert.Equal(t, "Advanced", f.Group, f.Name)
		assert.False(t, f.Required, f.Name)
	}
	assert.ElementsMatch(t, []string{"host", "token", "certificate_fingerprint"}, inView)
}

// The token is sent only to a server whose certificate was checked or whose fingerprint a person confirmed.
func TestCertificateTrust(t *testing.T) {
	f := home(t)
	print := strings.ReplaceAll(fingerprintOf(f.Certificate()), " ", ":")

	_, err := (&Source{}).Discover(t.Context(), f.config(obj{"certificate_fingerprint": ""}))
	require.ErrorContains(t, err, print)
	assert.ErrorContains(t, err, "To trust it, compare it with the one Proxmox shows for this node under System, Certificates")
	var untrusted *pluginsdk.CertificateError
	require.ErrorAs(t, err, &untrusted, "Marmot has to be able to read the fingerprint")
	assert.Equal(t, print, untrusted.Fingerprint)
	assert.Empty(t, f.calls, "nothing is sent before the certificate is trusted")

	_, err = (&Source{}).Discover(t.Context(), f.config(obj{"certificate_fingerprint": strings.Repeat("ab", 32)}))
	require.ErrorContains(t, err, "not the one you trusted")
	require.ErrorAs(t, err, &untrusted)
	assert.True(t, untrusted.Changed)
	require.ErrorContains(t, err, print)
	assert.Empty(t, f.calls)

	discoverFake(t, f)
}

// A redirect is not followed, so the token never goes elsewhere.
func TestRedirectIsNotFollowed(t *testing.T) {
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	defer elsewhere.Close()
	s := httptest.NewTLSServer(http.RedirectHandler(elsewhere.URL, http.StatusFound))
	defer s.Close()
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": s.URL, "token": secret, "certificate_fingerprint": fingerprintOf(s.Certificate())})
	assert.ErrorContains(t, err, "not Proxmox VE")
}

func TestNotProxmox(t *testing.T) {
	page := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>" + canary)) }))
	_, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": page.URL, "token": secret, "certificate_fingerprint": fingerprintOf(page.Certificate())})
	require.ErrorIs(t, err, errAnswer)
	page.Close()
	_, err = (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": page.URL, "token": secret})
	require.ErrorContains(t, err, "cannot reach Proxmox")
	assert.ErrorContains(t, err, "port 8006")
}
