package llm

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckNoSecretsRefusesCredentials(t *testing.T) {
	for kind, text := range map[string]string{
		"a private key":        "here it is\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n",
		"an AWS access key":    "use AKIAIOSFODNN7EXAMPL3 for the bucket",
		"a GitHub token":       "token ghp_" + strings.Repeat("a1B2", 9),
		"a GitLab token":       "glpat-" + strings.Repeat("x9", 11),
		"a Slack token":        "xoxb-1234567890-abcdefghij",
		"an Anthropic API key": "sk-ant-api03-" + strings.Repeat("Ab3_", 6),
		"an API key":           "my key is sk-proj-" + strings.Repeat("Q7w", 12),
		"a Google API key":     "AIza" + strings.Repeat("S", 35),
		"a Stripe key":         "sk_live_" + strings.Repeat("4eC39HqLyjWDarjtT1zdp7dc", 1),
		"a signed token (JWT)": "Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
		"a password in a URL":  "connect to postgres://app:Hunter2pass@db.internal:5432/orders",
		"a password or secret": `set password=Tr0ub4dor&3 on the replica`,
	} {
		err := CheckNoSecrets(text)
		var se *SecretError
		if assert.ErrorAs(t, err, &se, kind) {
			assert.Equal(t, kind, se.Kind)
			assert.True(t, errors.Is(err, ErrLooksLikeSecret))
			assert.NotContains(t, err.Error(), "Hunter2pass", "the message never repeats the value")
		}
	}
}

func TestCheckNoSureSecrets(t *testing.T) {
	for kind, text := range map[string]string{
		"an AWS access key":   "use AKIAIOSFODNN7EXAMPL3 for the bucket",
		"a GitHub token":      "token ghp_" + strings.Repeat("a1B2", 9),
		"a private key":       "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n",
		"a password in a URL": "connect to postgres://app:pg12@db.internal/orders",
	} {
		var held *SecretError
		if assert.ErrorAs(t, CheckNoSureSecrets(text), &held, text) {
			assert.Equal(t, kind, held.Kind)
		}
	}
	assert.Error(t, CheckNoSureSecrets("redis://:Kestrel77@cache.internal"))
	for _, text := range []string{
		"orders.customers has password: varchar(255), hashed", "token: char(36)", "secret = vault/orders-db/1",
		"postgres://app:{password}@db/shop", "postgres://app:db_password@db/shop", "postgres://app:***REDACTED***@db/shop", "postgres://app:****@db/shop",
		"ghp_" + strings.Repeat("x", 36), "keys look like sk-ant-" + strings.Repeat("x", 24), "AKIAXXXXXXXXXXXXXXXX",
	} {
		assert.NoError(t, CheckNoSureSecrets(text), text)
	}
}

func TestCheckNoSecretsLeavesOrdinaryTextAlone(t *testing.T) {
	for _, text := range []string{
		"How many orders did we take last week?",
		"Who owns the password reset service?",
		"The token field on the sessions table is a UUID.",
		"Rotate the API key for the warehouse connection every 90 days.",
		"Use postgres://user:<password>@db.example.com/orders as the DSN.",
		"Set password=${PG_PASSWORD} in the environment.",
		"password: changeme",
		"api_key = your_api_key",
		"secret: ********",
		"The skeleton key metaphor in our docs is confusing.",
		"Visit https://marmot.example.com/assets?id=1 to see it.",
		"task-runner sk-learn pipelines",
	} {
		assert.NoError(t, CheckNoSecrets(text), text)
	}
}

func TestRedactSecretsKeepsTheRest(t *testing.T) {
	in := "owner: sales\nAKIAIOSFODNN7EXAMPL3 leaked in the description\nDSN postgres://app:Hunter2pass@db:5432/x\nnotes: password: changeme"
	out := RedactSecrets(in)
	assert.NotContains(t, out, "AKIAIOSFODNN7EXAMPL3")
	assert.NotContains(t, out, "Hunter2pass")
	assert.Contains(t, out, "owner: sales")
	assert.Contains(t, out, "[redacted credential] leaked in the description")
	assert.Contains(t, out, "postgres://app:[redacted]@db:5432/x")
	assert.Contains(t, out, "password: changeme", "placeholders stay")
	assert.Equal(t, "plain text", RedactSecrets("plain text"))
}

func TestWrapDataRedactsCredentials(t *testing.T) {
	out := WrapData("n1", "column comment: AKIAIOSFODNN7EXAMPL3")
	assert.NotContains(t, out, "AKIAIOSFODNN7EXAMPL3")
	assert.Contains(t, out, "[redacted credential]")
}

func TestRedactSecretsRemovesTheWholeCredential(t *testing.T) {
	key := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEpAIBAAKCAQEA\n", 3) + "-----END RSA PRIVATE KEY-----"
	assert.Equal(t, "key: [redacted credential]\nowner: sales", RedactSecrets("key: "+key+"\nowner: sales"))
	assert.NotContains(t, RedactSecrets(strings.ReplaceAll(key, "\n", `\n`)), "MIIEp", "with its line breaks escaped")
	assert.Equal(t, "[redacted credential]", RedactSecrets(key[:60]), "cut before its end")
	assert.Equal(t, "postgres://app:[redacted]@db.internal/x?a=b@c", RedactSecrets("postgres://app:P@ss@w0rd77@db.internal/x?a=b@c"), "a password with an @ in it goes to the last one before the host")
	assert.Equal(t, "postgres://admin77:[redacted]@db/x", RedactSecrets("postgres://admin77:admin77@db/x"), "a password that is also the user name")
}

// The place in an address tells a password, whatever the word. Only a person's own message is judged so: text that would be refused or that a tool returned is not.
func TestAnyWordIsAPasswordInTheAddressOfAMessage(t *testing.T) {
	for text, want := range map[string]string{
		"connect postgres://postgres:postgres@localhost:5432/shop please":  "connect postgres://postgres:[redacted]@localhost:5432/shop please",
		"mysql://root:root@127.0.0.1/shop":                                 "mysql://root:[redacted]@127.0.0.1/shop",
		"postgres://postgres:password@localhost/shop":                      "postgres://postgres:[redacted]@localhost/shop",
		"redis://:changeme@cache":                                          "redis://:[redacted]@cache",
		"redis://default:123456@cache":                                     "redis://default:[redacted]@cache",
		"postgres://me:%40dmin123@db/shop":                                 "postgres://me:[redacted]@db/shop",
		"jdbc:postgresql://localhost/shop?user=postgres&password=postgres": "jdbc:postgresql://localhost/shop?user=postgres&password=[redacted]",
		"jdbc:sqlserver://localhost:1433;user=sa;password=password":        "jdbc:sqlserver://localhost:1433;user=sa;password=[redacted]",
		"root:root@tcp(localhost:3306)/shop":                               "root:[redacted]@tcp(localhost:3306)/shop",
	} {
		assert.True(t, MayHoldSecret(text), text)
		assert.Equal(t, want, RedactMessage(text))
	}
	for _, text := range []string{"postgres://postgres:postgres@localhost/shop", "jdbc:mysql://localhost/shop?user=root&password=root77", "root:root77@tcp(localhost:3306)/shop"} {
		assert.NoError(t, CheckNoSecrets(text), text)
		assert.NoError(t, CheckNoSureSecrets(text), text)
		assert.Empty(t, SureSecrets(text), text)
		assert.Equal(t, text, RedactSecrets(text))
	}
	for _, text := range []string{
		"postgres://postgres:…@localhost/shop", "postgres://me:<password>@db/shop", "postgres://me:${PG_PASSWORD}@db/shop", "postgres://me:$PGPASSWORD@db/shop", "postgres://me:YOUR_PASSWORD@db/shop",
		"postgres://me:{password}@db/shop", "postgres://me:****@db/shop", "postgres://me:%s@db/shop", "postgres://me:%PASSWORD%@db/shop", "postgres://me:%3Cpassword%3E@db/shop", "postgres://me@db/shop", "is postgres:postgres the default login of postgres?", "our postgres password is kept in vault",
	} {
		assert.False(t, MayHoldSecret(text), text)
		assert.Equal(t, text, RedactMessage(text))
	}
}

func TestMayHoldSecret(t *testing.T) {
	for _, text := range []string{
		"DB_PASSWORD=Sekret991", "AWS_SECRET_ACCESS_KEY=Sekret991/x", "PGPASSWORD='Sekret991' psql -h db", "MYSQL_PWD: Sekret991", `"client_secret": "Sekret-991"`,
		"redis://:Sekret991@cache.internal", "postgres://app:Hunter2pass@db.internal/orders",
	} {
		assert.True(t, MayHoldSecret(text), text)
	}
	for _, text := range []string{
		"DB_PASSWORD=${DB_PASSWORD}", "POSTGRES_PASSWORD=changeme", "DB_PASSWORD: ********", "DB_PASSWORD=<your password>",
		"SELECT password_changed_at, password_hash FROM users WHERE password_hash = 'x'", "Who owns the password reset service?",
		"http://localhost:8080/@scope/package", "redis://cache.internal:6379",
	} {
		assert.False(t, MayHoldSecret(text), text)
	}
	for text, want := range map[string]string{
		"DB_PASSWORD=Kestrel77 does not work": "DB_PASSWORD=[redacted] does not work",
		"redis://:Kestrel77@cache is down":    "redis://:[redacted]@cache is down",
		"postgres://me:Kestrel77@db/shop":     "postgres://me:[redacted]@db/shop",
	} {
		assert.Equal(t, want, RedactMessage(text))
		assert.True(t, MayHoldSecret(text), text)
	}
	for text, want := range map[string][]string{
		"redis://:Kestrel77@cache and postgres://me:Heron-88x@db/shop": {"Heron-88x", "Kestrel77"},
		"password: varchar(255), hashed":                               nil,
		"DB_PASSWORD=Kestrel77":                                        nil,
		"postgresql://{user}:{password}@{host}/shop":                   nil,
		"postgres://app:$(DB_PASSWORD)@db/shop":                        nil,
		"postgres://shop2:shop2@db/x":                                  nil,
	} {
		assert.Equal(t, want, SureSecrets(text), text)
	}
	assert.Equal(t, "existing_secret: orders-db-1", RedactSecrets("existing_secret: orders-db-1"), "only a message is judged this loosely")
}
