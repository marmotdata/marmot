package auth

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func testEncryptor(t *testing.T) *crypto.Encryptor {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	enc, err := crypto.NewEncryptor(key)
	if err != nil {
		t.Fatalf("NewEncryptor: %v", err)
	}
	return enc
}

// signWith signs a token for subject with key the way the service does, so a test can hold a token issued before a change to how the key is stored.
func signWith(t *testing.T, key []byte, subject string) string {
	t.Helper()
	now := time.Now()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &Claims{RegisteredClaims: jwt.RegisteredClaims{
		Subject:   subject,
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now),
	}}).SignedString(key)
	if err != nil {
		t.Fatalf("signing: %v", err)
	}
	return token
}

// captureLog sends the global logger to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })
	return &buf
}

func TestNewSigningKeyIsStoredEncryptedWhenAnEncryptionKeyIsSet(t *testing.T) {
	ctx := context.Background()
	enc := testEncryptor(t)
	repo := &mockRepo{}
	svc := NewService(repo, nil, WithSigningKeyEncryptor(enc))

	token, err := svc.GenerateToken(ctx, &user.User{ID: "u1", Username: "alice"}, nil)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	key, err := svc.GetSigningKey(ctx)
	if err != nil {
		t.Fatalf("GetSigningKey: %v", err)
	}

	if !strings.HasPrefix(repo.key, sealedSigningKeyPrefix) {
		t.Fatalf("stored value %q is not marked as encrypted", repo.key)
	}
	if strings.Contains(repo.key, string(key)) {
		t.Fatal("the stored value contains the signing key in the clear")
	}

	// Another replica with the same encryption key verifies the token.
	other := NewService(repo, nil, WithSigningKeyEncryptor(enc))
	if _, err := other.ValidateToken(ctx, token); err != nil {
		t.Fatalf("ValidateToken on a second service: %v", err)
	}
}

func TestPlaintextSigningKeyStillVerifiesOnceAnEncryptionKeyIsSet(t *testing.T) {
	ctx := context.Background()
	plain := "c2lnbmluZy1rZXktdGhhdC13YXMtc3RvcmVkLWJlZm9yZQ=="
	repo := &mockRepo{key: plain}
	token := signWith(t, []byte(plain), "u1")

	svc := NewService(repo, nil, WithSigningKeyEncryptor(testEncryptor(t)))
	claims, err := svc.ValidateToken(ctx, token)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	if claims.Subject != "u1" {
		t.Errorf("Subject = %q, want u1", claims.Subject)
	}
}

func TestEncryptedSigningKeyIsNotReplacedWhenItCannotBeDecrypted(t *testing.T) {
	ctx := context.Background()
	writer := NewService(&mockRepo{}, nil, WithSigningKeyEncryptor(testEncryptor(t)))
	repo := writer.(*service).repo.(*mockRepo)
	token, err := writer.GenerateToken(ctx, &user.User{ID: "u1", Username: "alice"}, nil)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	stored := repo.key

	for name, enc := range map[string]*crypto.Encryptor{"another encryption key": testEncryptor(t), "no encryption key": nil} {
		t.Run(name, func(t *testing.T) {
			svc := NewService(repo, nil, WithSigningKeyEncryptor(enc))
			if _, err := svc.ValidateToken(ctx, token); err == nil {
				t.Fatal("ValidateToken accepted a token although the signing key could not be read")
			}
			if _, err := svc.GenerateToken(ctx, &user.User{ID: "u2", Username: "bob"}, nil); err == nil {
				t.Fatal("GenerateToken signed although the signing key could not be read")
			}
			if err := PrepareSigningKey(ctx, repo, enc); err == nil {
				t.Fatal("PrepareSigningKey returned no error for a signing key it cannot read")
			}
			if repo.key != stored {
				t.Fatal("the stored signing key was replaced")
			}
		})
	}
}

func TestSigningKeyStaysPlaintextWithoutAnEncryptionKeyAndWarnsOnce(t *testing.T) {
	ctx := context.Background()
	buf := captureLog(t)
	repo := &mockRepo{}

	if err := PrepareSigningKey(ctx, repo, nil); err != nil {
		t.Fatalf("PrepareSigningKey: %v", err)
	}
	svc := NewService(repo, nil)
	key, err := svc.GetSigningKey(ctx)
	if err != nil {
		t.Fatalf("GetSigningKey: %v", err)
	}
	if repo.key != string(key) {
		t.Fatalf("stored value %q is not the plaintext signing key", repo.key)
	}
	if got := strings.Count(buf.String(), `"level":"warn"`); got != 1 {
		t.Fatalf("got %d warnings, want 1: %s", got, buf.String())
	}
}

func TestPrepareSigningKeyWithAnEncryptionKeyDoesNotWarn(t *testing.T) {
	buf := captureLog(t)
	if err := PrepareSigningKey(context.Background(), &mockRepo{}, testEncryptor(t)); err != nil {
		t.Fatalf("PrepareSigningKey: %v", err)
	}
	if strings.Contains(buf.String(), `"level":"warn"`) {
		t.Fatalf("unexpected warning: %s", buf.String())
	}
}

func TestPrepareSigningKeyEncryptsAStoredPlaintextKeyInPlace(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(pool)

	before := NewService(repo, nil)
	token, err := before.GenerateToken(ctx, &user.User{ID: "u1", Username: "alice"}, nil)
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	plain, err := repo.GetSigningKey(ctx, JWTSigningKeyID)
	if err != nil {
		t.Fatalf("reading the stored key: %v", err)
	}

	enc := testEncryptor(t)
	if err := PrepareSigningKey(ctx, repo, enc); err != nil {
		t.Fatalf("PrepareSigningKey: %v", err)
	}
	sealed, err := repo.GetSigningKey(ctx, JWTSigningKeyID)
	if err != nil {
		t.Fatalf("reading the stored key: %v", err)
	}
	if !strings.HasPrefix(sealed, sealedSigningKeyPrefix) || strings.Contains(sealed, plain) {
		t.Fatalf("stored value %q was not encrypted", sealed)
	}

	after := NewService(repo, nil, WithSigningKeyEncryptor(enc))
	if _, err := after.ValidateToken(ctx, token); err != nil {
		t.Fatalf("a session from before the change stopped working: %v", err)
	}

	if err := PrepareSigningKey(ctx, repo, enc); err != nil {
		t.Fatalf("PrepareSigningKey again: %v", err)
	}
	again, err := repo.GetSigningKey(ctx, JWTSigningKeyID)
	if err != nil {
		t.Fatalf("reading the stored key: %v", err)
	}
	if again != sealed {
		t.Fatal("a second run changed the stored value")
	}
}

func TestReplicasStartingTogetherAgreeOnOneSigningKey(t *testing.T) {
	enc := testEncryptor(t)
	const replicas = 8

	for name, seed := range map[string]string{"no stored key": "", "plaintext stored key": "cGxhaW50ZXh0LXNpZ25pbmcta2V5LWZyb20tYmVmb3Jl"} {
		t.Run(name, func(t *testing.T) {
			pool := pgtest.TempDB(t)
			ctx := context.Background()
			if seed != "" {
				if err := NewPostgresRepository(pool).StoreSigningKey(ctx, JWTSigningKeyID, seed); err != nil {
					t.Fatalf("seeding: %v", err)
				}
			}

			keys := make([]string, replicas)
			errs := make([]error, replicas)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range replicas {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					repo := NewPostgresRepository(pool)
					if err := PrepareSigningKey(ctx, repo, enc); err != nil {
						errs[i] = err
						return
					}
					key, err := NewService(repo, nil, WithSigningKeyEncryptor(enc)).GetSigningKey(ctx)
					keys[i], errs[i] = string(key), err
				}()
			}
			close(start)
			wg.Wait()

			for i := range replicas {
				if errs[i] != nil {
					t.Fatalf("replica %d: %v", i, errs[i])
				}
				if keys[i] != keys[0] {
					t.Fatalf("replica %d uses a different signing key", i)
				}
			}
			if seed != "" && keys[0] != seed {
				t.Fatal("the stored plaintext key was replaced instead of encrypted")
			}
			stored, err := NewPostgresRepository(pool).GetSigningKey(ctx, JWTSigningKeyID)
			if err != nil {
				t.Fatalf("reading the stored key: %v", err)
			}
			if !strings.HasPrefix(stored, sealedSigningKeyPrefix) {
				t.Fatalf("stored value %q is not encrypted", stored)
			}
		})
	}
}

// interleavedRepo writes another key into the row just before the first replace, as a replica that created or changed the key between this replica's read and write would.
type interleavedRepo struct {
	Repository
	meanwhile string
	once      sync.Once
}

func (r *interleavedRepo) ReplaceSigningKey(ctx context.Context, key, old, value string) (bool, error) {
	var err error
	r.once.Do(func() { err = r.StoreSigningKey(ctx, key, r.meanwhile) })
	if err != nil {
		return false, err
	}
	return r.Repository.(signingKeySwapper).ReplaceSigningKey(ctx, key, old, value)
}

func TestReplicaEncryptingTheStoredKeyKeepsAKeyAnotherReplicaWroteMeanwhile(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := context.Background()
	enc := testEncryptor(t)
	base := NewPostgresRepository(pool)
	if err := base.StoreSigningKey(ctx, JWTSigningKeyID, "cGxhaW50ZXh0LXNpZ25pbmcta2V5LWZyb20tYmVmb3Jl"); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	other, err := sealSigningKey("YW5vdGhlci1yZXBsaWNhLXdyb3RlLXRoaXMta2V5LW1lYW53aGlsZQ==", enc)
	if err != nil {
		t.Fatalf("sealing: %v", err)
	}

	if err := PrepareSigningKey(ctx, &interleavedRepo{Repository: base, meanwhile: other}, enc); err != nil {
		t.Fatalf("PrepareSigningKey: %v", err)
	}
	stored, err := base.GetSigningKey(ctx, JWTSigningKeyID)
	if err != nil {
		t.Fatalf("reading the stored key: %v", err)
	}
	if stored != other {
		t.Fatal("the key another replica wrote was overwritten with the key this replica read earlier")
	}
}
