package user

import (
	"context"
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestSSODisplayName(t *testing.T) {
	cases := []struct {
		claims map[string]interface{}
		want   string
	}{
		{map[string]interface{}{"name": "Joe Bloggs", "given_name": "Joseph", "family_name": "Bloggs"}, "Joe Bloggs"},
		{map[string]interface{}{"given_name": "Joe", "family_name": "Bloggs"}, "Joe Bloggs"},
		{map[string]interface{}{"name": "  ", "given_name": " Joe ", "family_name": "Bloggs"}, "Joe Bloggs"},
		{map[string]interface{}{"given_name": "Joe"}, "Joe"},
		{map[string]interface{}{"family_name": "Bloggs"}, "Bloggs"},
		{map[string]interface{}{"email": "joe@example.com"}, ""},
		{map[string]interface{}{"name": 42}, ""},
	}
	for _, c := range cases {
		if got := SSODisplayName(c.claims); got != c.want {
			t.Errorf("SSODisplayName(%v) = %q, want %q", c.claims, got, c.want)
		}
	}
}

// TestSSOProfile_Postgres checks the name a member gets from their identity provider at the first sign-in and every one after, against a real schema.
func TestSSOProfile_Postgres(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db))

	providerData := func(provider, id string) map[string]interface{} {
		t.Helper()
		var got map[string]interface{}
		if err := db.QueryRow(ctx, `SELECT provider_data FROM user_identities WHERE provider = $1 AND provider_user_id = $2`, provider, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("first sign-in with only given and family names", func(t *testing.T) {
		u, err := svc.AuthenticateOAuth(ctx, "generic_oidc", "sub-1", map[string]interface{}{
			"email": "joe@example.com", "given_name": "Joe", "family_name": "Bloggs",
		})
		if err != nil {
			t.Fatal(err)
		}
		if u.Name != "Joe Bloggs" {
			t.Fatalf("name = %q, want %q", u.Name, "Joe Bloggs")
		}
	})

	t.Run("name wins over given and family names", func(t *testing.T) {
		u, err := svc.AuthenticateOAuth(ctx, "generic_oidc", "sub-2", map[string]interface{}{
			"email": "jane@example.com", "name": "Jane Doe", "given_name": "Janet", "family_name": "Doe",
		})
		if err != nil {
			t.Fatal(err)
		}
		if u.Name != "Jane Doe" {
			t.Fatalf("name = %q, want %q", u.Name, "Jane Doe")
		}
	})

	t.Run("returning member whose provider name changed is updated", func(t *testing.T) {
		u, err := svc.AuthenticateOAuth(ctx, "generic_oidc", "sub-1", map[string]interface{}{
			"email": "joe.renamed@example.com", "name": "Joseph Bloggs", "department": "data",
		})
		if err != nil {
			t.Fatal(err)
		}
		stored, err := svc.Get(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if u.Name != "Joseph Bloggs" || stored.Name != "Joseph Bloggs" {
			t.Fatalf("returned name = %q, stored name = %q, want %q", u.Name, stored.Name, "Joseph Bloggs")
		}
		if stored.Username != "joe@example.com" {
			t.Fatalf("username = %q, want it left as joe@example.com", stored.Username)
		}
		if got := providerData("generic_oidc", "sub-1"); got["department"] != "data" {
			t.Fatalf("provider data = %v, want the claims from this sign-in", got)
		}
	})

	t.Run("returning member whose provider sends no name keeps theirs", func(t *testing.T) {
		u, err := svc.AuthenticateOAuth(ctx, "generic_oidc", "sub-2", map[string]interface{}{"email": "jane@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		stored, err := svc.Get(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if u.Name != "Jane Doe" || stored.Name != "Jane Doe" {
			t.Fatalf("returned name = %q, stored name = %q, want %q kept", u.Name, stored.Name, "Jane Doe")
		}
	})

	t.Run("inactive member is refused and left as they are", func(t *testing.T) {
		u, err := svc.GetUserByProviderID(ctx, "generic_oidc", "sub-2")
		if err != nil {
			t.Fatal(err)
		}
		inactive := false
		if _, err := svc.Update(ctx, u.ID, UpdateUserInput{Active: &inactive}); err != nil {
			t.Fatal(err)
		}
		claims := map[string]interface{}{"email": "jane@example.com", "name": "Someone Else"}
		if _, err := svc.AuthenticateOAuth(ctx, "generic_oidc", "sub-2", claims); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("err = %v, want ErrUnauthorized", err)
		}

		// The providers leave refusing an inactive member to the session check, so the refresh they call on the way must not touch them either.
		u, err = svc.GetUserByProviderID(ctx, "generic_oidc", "sub-2")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RefreshSSOProfile(ctx, u, "generic_oidc", "sub-2", claims); err != nil {
			t.Fatal(err)
		}
		stored, err := svc.Get(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Name != "Jane Doe" {
			t.Fatalf("inactive member's name = %q, want %q kept", stored.Name, "Jane Doe")
		}
		if got := providerData("generic_oidc", "sub-2"); got["name"] == "Someone Else" {
			t.Fatal("inactive member's provider data was refreshed")
		}
	})
}
