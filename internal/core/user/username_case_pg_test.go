package user

import (
	"context"
	"errors"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestUsernameIgnoresLetterCase_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db)
	svc := NewService(repo)

	ana, err := svc.Create(ctx, CreateUserInput{Username: "Ana@Example.com", Name: "Ana", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, CreateUserInput{Username: "ana@example.com", Name: "Ana", Password: "a-long-password", RoleNames: []string{"user"}}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("the same email in other letter case: got %v, want ErrAlreadyExists", err)
	}
	got, err := repo.GetUserByUsername(ctx, "ANA@example.COM")
	if err != nil || got.ID != ana.ID {
		t.Fatalf("GetUserByUsername in other letter case = %v, %v; want %s", got, err, ana.ID)
	}

	// Installations from before this check can hold two accounts that differ only in case: each must still sign in as itself.
	bob, err := svc.Create(ctx, CreateUserInput{Username: "Bob@example.com", Name: "Bob", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Create(ctx, CreateUserInput{Username: "other@example.com", Name: "Bob", Password: "a-long-password", RoleNames: []string{"user"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE users SET username = 'bob@example.com' WHERE id = $1", other.ID); err != nil {
		t.Fatal(err)
	}
	for username, want := range map[string]string{"Bob@example.com": bob.ID, "bob@example.com": other.ID} {
		got, err := repo.GetUserByUsername(ctx, username)
		if err != nil || got.ID != want {
			t.Fatalf("GetUserByUsername(%q) = %v, %v; want %s", username, got, err, want)
		}
	}
}
