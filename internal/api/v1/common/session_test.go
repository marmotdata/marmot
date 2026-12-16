package common

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
)

func TestRequireJWTSession(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		cred         *auth.Credential
		want         int
	}{
		{name: "no credential", method: "local", want: http.StatusForbidden},
		{name: "api key", method: "", cred: &auth.Credential{Type: auth.CredentialUserAPIKey}, want: http.StatusForbidden},
		{name: "sso", method: "local", cred: &auth.Credential{Type: auth.CredentialSession, AuthMethod: "sso"}, want: http.StatusForbidden},
		{name: "local", method: "local", cred: &auth.Credential{Type: auth.CredentialSession, AuthMethod: "local"}, want: http.StatusNoContent},
		{name: "admin sso", cred: &auth.Credential{Type: auth.CredentialSession, AuthMethod: "sso"}, want: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			if tc.cred != nil {
				r = r.WithContext(withCredential(r.Context(), *tc.cred))
			}
			w := httptest.NewRecorder()
			RequireJWTSession(tc.method)(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
		})
	}
}
