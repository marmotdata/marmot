package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/mfa"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/pquerna/otp/totp"
)

func stepUpError(t *testing.T, body []byte) string {
	t.Helper()
	var e StepUpErrorResponse
	_ = json.Unmarshal(body, &e)
	return e.Code
}

func TestStepUpPasswordAsksForTheSecondFactorLoginWould(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	var id string
	if err := db.QueryRow(ctx, `UPDATE users SET must_change_password=false WHERE username='admin' RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := crypto.NewEncryptor(key)
	if err != nil {
		t.Fatal(err)
	}
	svc := mfa.NewService(db, enc, "Marmot test")

	rig := newStepUpRig(t)
	rig.h.config.Auth.TOTP.Enabled = true
	rig.h.WithMFA(svc)
	rig.addUser(id, "Ada")
	rig.addUser("u2", "Bob")
	session := "session-" + id
	password := func(body string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", session, body)
	}
	second := func(token, mfaToken, code string, handoff bool) *httptest.ResponseRecorder {
		body, _ := json.Marshal(StepUpTOTPRequest{MFAToken: mfaToken, Code: code, Handoff: handoff})
		return rig.call(t, http.MethodPost, "/api/v1/auth/step-up/totp", token, string(body))
	}
	challenge := func() string {
		t.Helper()
		rec := password(`{"password":"right"}`)
		var res StepUpTokenResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if rec.Code != http.StatusOK || !res.RequiresTOTP || res.MFAToken == "" || res.AccessToken != "" {
			t.Fatalf("password with TOTP on: %d %s", rec.Code, rec.Body.String())
		}
		return res.MFAToken
	}

	if rec := password(`{"password":"right"}`); rec.Code != http.StatusOK || len(rig.minted) != 1 {
		t.Fatalf("password only: %d %s, minted %v", rec.Code, rec.Body.String(), rig.minted)
	}

	setup, err := svc.Setup(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	code, _ := totp.GenerateCode(setup.Secret, at)
	recovery, err := svc.Confirm(ctx, id, code)
	if err != nil {
		t.Fatal(err)
	}
	minted := len(rig.minted)

	token := challenge()
	if rec := password(`{"password":"right","handoff":true}`); rec.Code != http.StatusOK || handoffCookie(rec) {
		t.Fatalf("handoff before the second factor: %d, cookie %v", rec.Code, handoffCookie(rec))
	}
	if len(rig.minted) != minted {
		t.Fatalf("a token was minted before the second factor: %v", rig.minted)
	}

	// The handoff request above issued a new challenge, which replaced the first
	if rec := second(session, token, "abcdef", false); rec.Code != http.StatusForbidden || stepUpError(t, rec.Body.Bytes()) != CodeTOTPExpired {
		t.Fatalf("replaced challenge: %d %s", rec.Code, rec.Body.String())
	}
	token = challenge()
	if rec := second(session, token, "abcdef", false); rec.Code != http.StatusForbidden || stepUpError(t, rec.Body.Bytes()) != CodeWrongTOTP {
		t.Fatalf("wrong code: %d %s", rec.Code, rec.Body.String())
	}
	if len(rig.minted) != minted {
		t.Fatalf("a wrong code minted a token: %v", rig.minted)
	}

	next, _ := totp.GenerateCode(setup.Secret, at.Add(30*time.Second))
	rec := second(session, token, next, false)
	var res StepUpTokenResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || res.AccessToken != "fresh-token-for-"+id || len(rig.minted) != minted+1 {
		t.Fatalf("valid code: %d %s", rec.Code, rec.Body.String())
	}
	if rec := second(session, token, recovery[0], false); rec.Code != http.StatusForbidden || stepUpError(t, rec.Body.Bytes()) != CodeTOTPExpired {
		t.Fatalf("reused challenge: %d %s", rec.Code, rec.Body.String())
	}

	token = challenge()
	if rec := second("session-u2", token, recovery[1], false); rec.Code != http.StatusForbidden || stepUpError(t, rec.Body.Bytes()) != CodeTOTPExpired {
		t.Fatalf("someone else's challenge: %d %s", rec.Code, rec.Body.String())
	}

	token = challenge()
	handoffRec := second(session, token, recovery[2], true)
	if handoffRec.Code != http.StatusNoContent || !handoffCookie(handoffRec) {
		t.Fatalf("recovery code with handoff: %d %s", handoffRec.Code, handoffRec.Body.String())
	}
	exReq := httptest.NewRequest(http.MethodPost, "/auth/exchange", nil)
	for _, c := range handoffRec.Result().Cookies() {
		exReq.AddCookie(c)
	}
	exRec := httptest.NewRecorder()
	rig.h.handleLoginExchange(exRec, exReq)
	if exRec.Code != http.StatusOK || rig.lastMethod != "local" {
		t.Fatalf("handoff exchange: %d method=%q", exRec.Code, rig.lastMethod)
	}

	token = challenge()
	if _, err := db.Exec(ctx, `UPDATE user_auth_challenges SET expires_at=now()-interval '1 minute' WHERE user_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if rec := second(session, token, recovery[3], false); rec.Code != http.StatusForbidden || stepUpError(t, rec.Body.Bytes()) != CodeTOTPExpired {
		t.Fatalf("expired challenge: %d %s", rec.Code, rec.Body.String())
	}
	if len(rig.minted) != minted+2 {
		t.Fatalf("minted %v", rig.minted)
	}
}

func TestStepUpPasswordWithTOTPOnAndNoService(t *testing.T) {
	rig := newStepUpRig(t)
	rig.h.config.Auth.TOTP.Enabled = true
	rig.addUser("u1", "Ada")
	if rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u1", `{"password":"right"}`); rec.Code != http.StatusServiceUnavailable || len(rig.minted) != 0 {
		t.Fatalf("%d, minted %v", rec.Code, rig.minted)
	}
}
