package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Load runs once per process, so this must stay the only test calling it.
func TestLoad_DCRAllowedRedirectHostsFromEnv(t *testing.T) {
	t.Setenv("MARMOT_AUTH_DCR_ALLOWED_REDIRECT_HOSTS", "claude.ai,example.com:8443")
	t.Setenv("MARMOT_AUTH_TOTP_ENABLED", "true")
	t.Setenv("MARMOT_AUTH_TOTP_REQUIRED", "true")
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "configured")
	t.Setenv("MARMOT_AUTH_TOTP_ISSUER", "Example")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if !cfg.Auth.TOTP.Enabled || !cfg.Auth.TOTP.Required || cfg.Auth.TOTP.Issuer != "Example" {
		t.Fatal("TOTP configuration not read from environment")
	}
	got := cfg.Auth.DCR.AllowedRedirectHosts
	if len(got) != 2 || got[0] != "claude.ai" || got[1] != "example.com:8443" {
		t.Fatalf("unexpected allowlist from env: %v", got)
	}
}

func TestValidate_TOTPRequiredNeedsEnabled(t *testing.T) {
	cfg := validBaseConfig()
	cfg.Auth.TOTP.Required = true
	if err := validate(cfg); err == nil {
		t.Fatal("required TOTP must not silently disable enforcement")
	}
	cfg.Auth.TOTP.Enabled = true
	if err := validate(cfg); err == nil {
		t.Fatal("required TOTP must have an encryption key")
	}
	cfg.Server.EncryptionKey = "configured"
	if err := validate(cfg); err != nil {
		t.Fatalf("enabled required TOTP: %v", err)
	}
}

func validBaseConfig() *Config {
	cfg := &Config{}
	cfg.Server.Port = 8080
	cfg.Database.Port = 5432
	cfg.Logging.Level = "info"
	cfg.Logging.Format = "json"
	cfg.Pipelines.MaxWorkers = 1
	cfg.Pipelines.SchedulerInterval = 1
	cfg.Pipelines.LeaseExpiry = 1
	cfg.Pipelines.ClaimExpiry = 1
	return cfg
}

func TestValidate_DCRAllowedRedirectHosts(t *testing.T) {
	valid := [][]string{
		nil,
		{"claude.ai"},
		{"claude.ai:8443"},
		{"claude.ai", "example.com"},
	}
	for _, hosts := range valid {
		cfg := validBaseConfig()
		cfg.Auth.DCR.AllowedRedirectHosts = hosts
		if err := validate(cfg); err != nil {
			t.Fatalf("expected %v to be valid, got %v", hosts, err)
		}
	}

	invalid := [][]string{
		{""},
		{"   "},
		{"https://claude.ai"},
		{"claude.ai/path"},
		{"*.claude.ai"},
		{"claude.ai:"},
		{"claude.ai:x"},
		{"claude ai"},
		{"@claude.ai"},
		{"claude.ai", "https://example.com"},
	}
	for _, hosts := range invalid {
		cfg := validBaseConfig()
		cfg.Auth.DCR.AllowedRedirectHosts = hosts
		if err := validate(cfg); err == nil {
			t.Fatalf("expected %v to be rejected", hosts)
		}
	}
}

func TestValidate_DCRAllowedRedirectHostsNormalised(t *testing.T) {
	cfg := validBaseConfig()
	cfg.Auth.DCR.AllowedRedirectHosts = []string{" Claude.AI ", "EXAMPLE.com:8443"}
	if err := validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	got := cfg.Auth.DCR.AllowedRedirectHosts
	if got[0] != "claude.ai" || got[1] != "example.com:8443" {
		t.Fatalf("expected trimmed lowercase entries, got %v", got)
	}
}

// Config loading is not strict, so files written before server.tls.insecure_skip_verify was removed still load.
func TestLoadConfig_IgnoresRemovedServerTLSSkipVerify(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })

	path := t.TempDir() + "/config.yaml"
	body := "server:\n  tls:\n    cert_path: /certs/tls.crt\n    key_path: /certs/tls.key\n    insecure_skip_verify: true\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if config.Server.TLS == nil || config.Server.TLS.CertPath != "/certs/tls.crt" || config.Server.TLS.KeyPath != "/certs/tls.key" {
		t.Fatalf("unexpected server tls: %+v", config.Server.TLS)
	}
}

func TestLoadConfig_TLSMinVersionEnvAndValidation(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })

	path := t.TempDir() + "/config.yaml"
	body := "server:\n  tls:\n    cert_path: /certs/tls.crt\n    key_path: /certs/tls.key\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	t.Setenv("MARMOT_SERVER_TLS_MIN_VERSION", "1.3")
	if err := loadConfig(path); err != nil {
		t.Fatalf("load with 1.3: %v", err)
	}
	if config.Server.TLS == nil || config.Server.TLS.MinVersion != "1.3" {
		t.Fatalf("expected server.tls.min_version 1.3, got %+v", config.Server.TLS)
	}

	t.Setenv("MARMOT_SERVER_TLS_MIN_VERSION", "1.1")
	if err := loadConfig(path); err == nil {
		t.Fatal("expected invalid server.tls.min_version to fail")
	}

	t.Setenv("MARMOT_SERVER_TLS_MIN_VERSION", "1.3")
	t.Setenv("MARMOT_AUTH_GENERIC_OIDC_TLS_MIN_VERSION", "1.0")
	if err := loadConfig(path); err == nil {
		t.Fatal("expected invalid auth.generic_oidc.tls.min_version to fail")
	}
}

func TestLoadConfig_RequestBodyLimits(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })

	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if config.Server.MaxRequestBodyBytes != DefaultMaxRequestBodyBytes || config.Server.MaxIngestBodyBytes != DefaultMaxIngestBodyBytes {
		t.Fatalf("defaults: got %d and %d", config.Server.MaxRequestBodyBytes, config.Server.MaxIngestBodyBytes)
	}

	t.Setenv("MARMOT_SERVER_MAX_REQUEST_BODY_BYTES", "1048576")
	t.Setenv("MARMOT_SERVER_MAX_INGEST_BODY_BYTES", "1073741824")
	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if config.Server.MaxRequestBodyBytes != 1<<20 || config.Server.MaxIngestBodyBytes != 1<<30 {
		t.Fatalf("from env: got %d and %d", config.Server.MaxRequestBodyBytes, config.Server.MaxIngestBodyBytes)
	}
}

func TestValidate_RequestBodyLimitsNotNegative(t *testing.T) {
	cfg := validBaseConfig()
	cfg.Server.MaxRequestBodyBytes = -1
	if err := validate(cfg); err == nil {
		t.Fatal("a negative server.max_request_body_bytes was accepted")
	}

	cfg = validBaseConfig()
	cfg.Server.MaxIngestBodyBytes = -1
	if err := validate(cfg); err == nil {
		t.Fatal("a negative server.max_ingest_body_bytes was accepted")
	}

	if err := validate(validBaseConfig()); err != nil {
		t.Fatalf("zero limits, meaning the defaults, were refused: %v", err)
	}
}

func TestLoadConfig_AccessTokenSettingsFromEnv(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })

	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte("auth:\n  google:\n    enabled: true\n    client_id: marmot\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if g := config.Auth.Google; g == nil || g.AcceptOpaqueAccessTokens || len(g.AllowedAudiences) != 0 {
		t.Fatalf("defaults: got %+v", g)
	}

	t.Setenv("MARMOT_AUTH_GOOGLE_ACCEPT_OPAQUE_ACCESS_TOKENS", "true")
	t.Setenv("MARMOT_AUTH_OKTA_ALLOWED_AUDIENCES", "api://default,https://api.example.com")
	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if g := config.Auth.Google; g == nil || !g.AcceptOpaqueAccessTokens {
		t.Fatalf("opaque opt-in from env: got %+v", g)
	}
	if o := config.Auth.Okta; o == nil || len(o.AllowedAudiences) != 2 || o.AllowedAudiences[0] != "api://default" || o.AllowedAudiences[1] != "https://api.example.com" {
		t.Fatalf("allowed audiences from env: got %+v", o)
	}
}

func TestLoadConfig_RequestBodyTimeouts(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })

	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if config.Server.RequestBodyTimeout != DefaultRequestBodyTimeout || config.Server.IngestBodyTimeout != DefaultIngestBodyTimeout {
		t.Fatalf("defaults: got %d and %d", config.Server.RequestBodyTimeout, config.Server.IngestBodyTimeout)
	}

	t.Setenv("MARMOT_SERVER_REQUEST_BODY_TIMEOUT", "15")
	t.Setenv("MARMOT_SERVER_INGEST_BODY_TIMEOUT", "1800")
	if err := loadConfig(path); err != nil {
		t.Fatalf("load: %v", err)
	}
	if config.Server.RequestBodyTimeout != 15 || config.Server.IngestBodyTimeout != 1800 {
		t.Fatalf("from env: got %d and %d", config.Server.RequestBodyTimeout, config.Server.IngestBodyTimeout)
	}
}

func TestValidate_RequestBodyTimeoutsNotNegative(t *testing.T) {
	cfg := validBaseConfig()
	cfg.Server.RequestBodyTimeout = -1
	if err := validate(cfg); err == nil {
		t.Fatal("a negative server.request_body_timeout was accepted")
	}

	cfg = validBaseConfig()
	cfg.Server.IngestBodyTimeout = -1
	if err := validate(cfg); err == nil {
		t.Fatal("a negative server.ingest_body_timeout was accepted")
	}
}

func TestBuildDSN_EscapesCredentials(t *testing.T) {
	cfg := &Config{}
	cfg.Database.Host = "db.example.com"
	cfg.Database.Port = 5432
	cfg.Database.User = "app@corp"
	cfg.Database.Password = "p@ss/w:rd?#%"
	cfg.Database.Name = "marmot"
	cfg.Database.SSLMode = "require"

	parsed, err := pgx.ParseConfig(cfg.BuildDSN())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	if parsed.User != "app@corp" || parsed.Password != "p@ss/w:rd?#%" {
		t.Fatalf("credentials not preserved: user %q password %q", parsed.User, parsed.Password)
	}
	if parsed.Host != "db.example.com" || parsed.Port != 5432 || parsed.Database != "marmot" {
		t.Fatalf("unexpected target: host %q port %d database %q", parsed.Host, parsed.Port, parsed.Database)
	}
}

func TestBuildDSN_PlainValuesKeepTheirShape(t *testing.T) {
	cfg := &Config{}
	cfg.Database.Host = "localhost"
	cfg.Database.Port = 5432
	cfg.Database.User = "marmot"
	cfg.Database.Password = "secret"
	cfg.Database.Name = "marmot"
	cfg.Database.SSLMode = "disable"

	want := "postgres://marmot:secret@localhost:5432/marmot?sslmode=disable"
	if got := cfg.BuildDSN(); got != want {
		t.Fatalf("BuildDSN() = %q, want %q", got, want)
	}
}

func TestLoadConfig_OwnerMetadataFieldsIsDeprecated(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })

	dir := t.TempDir()
	unset := dir + "/unset.yaml"
	if err := os.WriteFile(unset, []byte("metrics:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := loadConfig(unset); err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(config.Metrics.OwnerMetadataFields) != 0 {
		t.Fatalf("deprecated owner_metadata_fields has a default, so every install would be warned: %v", config.Metrics.OwnerMetadataFields)
	}

	set := dir + "/set.yaml"
	if err := os.WriteFile(set, []byte("metrics:\n  owner_metadata_fields: [owner]\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := loadConfig(set); err != nil {
		t.Fatalf("a config that still sets owner_metadata_fields must load: %v", err)
	}
}

func TestLoadCommunity(t *testing.T) {
	clearCommunityEnv(t)

	t.Run("unset takes the server's defaults", func(t *testing.T) {
		got, err := LoadCommunity("")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if !got.AllowPrivateHosts || len(got.AllowedPorts) != 0 || got.EgressProxy != "" || got.Sandbox.Minimum != "restricted" || got.Limits != (CommunityLimitsConfig{}) {
			t.Fatalf("unexpected defaults: %+v", got)
		}
	})

	t.Run("the file is read and the environment overrides it", func(t *testing.T) {
		path := t.TempDir() + "/config.yaml"
		file := "host: http://marmot.example.com\nplugins:\n  community:\n    allow_private_hosts: false\n    egress_proxy: http://file-proxy:3128\n    limits:\n      max_assets: 50\n"
		if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MARMOT_PLUGINS_COMMUNITY_EGRESS_PROXY", "http://proxy.example.com:3128")
		t.Setenv("MARMOT_PLUGINS_COMMUNITY_ALLOWED_PORTS", "443,8443")
		t.Setenv("MARMOT_PLUGINS_COMMUNITY_SANDBOX_MINIMUM", "namespaces")
		t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_MEMORY", "256MiB")
		t.Setenv("MARMOT_PLUGINS_COMMUNITY_LIMITS_MAX_BINARY_BYTES", "64MiB")

		got, err := LoadCommunity(path)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if got.AllowPrivateHosts {
			t.Error("allow_private_hosts from the file was not read")
		}
		if got.EgressProxy != "http://proxy.example.com:3128" {
			t.Errorf("egress_proxy = %q, want the environment's", got.EgressProxy)
		}
		if len(got.AllowedPorts) != 2 || got.AllowedPorts[0] != 443 || got.AllowedPorts[1] != 8443 {
			t.Errorf("allowed_ports = %v", got.AllowedPorts)
		}
		if got.Sandbox.Minimum != "namespaces" {
			t.Errorf("sandbox.minimum = %q", got.Sandbox.Minimum)
		}
		if got.Limits.MaxAssets != 50 || got.Limits.Memory != "256MiB" || got.Limits.MaxBinaryBytes != "64MiB" {
			t.Errorf("limits = %+v", got.Limits)
		}
	})

	t.Run("a boolean from the environment", func(t *testing.T) {
		t.Setenv("MARMOT_PLUGINS_COMMUNITY_ALLOW_PRIVATE_HOSTS", "false")
		got, err := LoadCommunity("")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if got.AllowPrivateHosts {
			t.Error("MARMOT_PLUGINS_COMMUNITY_ALLOW_PRIVATE_HOSTS=false was not read")
		}
	})
}

// clearCommunityEnv unsets every MARMOT_PLUGINS_COMMUNITY_ variable for the test, restoring them afterwards.
func clearCommunityEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "MARMOT_PLUGINS_COMMUNITY_") {
			t.Setenv(name, value)
			_ = os.Unsetenv(name)
		}
	}
}

func TestLoad_PluginsPreinstallFromEnv(t *testing.T) {
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "configured")
	t.Setenv("MARMOT_PLUGINS_PREINSTALL", "postgresql,kafka")
	saved := config
	t.Cleanup(func() { config = saved })

	if err := loadConfig(""); err != nil {
		t.Fatalf("load: %v", err)
	}
	got := config.Plugins.Preinstall
	if len(got) != 2 || got[0] != "postgresql" || got[1] != "kafka" {
		t.Fatalf("unexpected preinstall from env: %v", got)
	}
}

func TestBuildDirectDSN(t *testing.T) {
	cfg := &Config{}
	cfg.Database.Host = "pooler"
	cfg.Database.Port = 6432
	cfg.Database.Name = "marmot"
	if got, want := cfg.BuildDirectDSN(), cfg.BuildDSN(); got != want {
		t.Fatalf("without a direct host BuildDirectDSN() = %q, want %q", got, want)
	}
	cfg.Database.DirectHost = "db"
	cfg.Database.DirectPort = 5432
	parsed, err := pgx.ParseConfig(cfg.BuildDirectDSN())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	if parsed.Host != "db" || parsed.Port != 5432 {
		t.Fatalf("direct dsn reaches %s:%d", parsed.Host, parsed.Port)
	}
	if parsed, err = pgx.ParseConfig(cfg.BuildDSN()); err != nil || parsed.Host != "pooler" {
		t.Fatalf("the ordinary dsn reaches %q (%v)", parsed.Host, err)
	}
}

func TestLoadConfig_EncryptionKeyFile(t *testing.T) {
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY_FILE", "/var/lib/marmot/encryption.key")
	t.Setenv("MARMOT_AUTH_TOTP_ENABLED", "true")
	t.Setenv("MARMOT_AUTH_TOTP_REQUIRED", "true")
	if err := loadConfig(""); err != nil {
		t.Fatalf("load: %v", err)
	}
	if config.Server.EncryptionKeyFile != "/var/lib/marmot/encryption.key" {
		t.Fatalf("got %q", config.Server.EncryptionKeyFile)
	}

	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", "hunter2")
	err := loadConfig("")
	if err == nil || !strings.Contains(err.Error(), "both set") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("both settings: got %v", err)
	}
}

func TestLoadConfig_DatabasePasswordFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database-password")
	t.Setenv("MARMOT_DATABASE_PASSWORD_FILE", path)
	if err := loadConfig(""); err == nil || !strings.Contains(err.Error(), "database.password_file") {
		t.Fatalf("a missing file: got %v", err)
	}
	for content, want := range map[string]string{"": "", "\n": "", "p@ss word\n": "p@ss word"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := loadConfig("")
		if want == "" {
			if err == nil || !strings.Contains(err.Error(), "is empty") {
				t.Fatalf("%q: got %v", content, err)
			}
			continue
		}
		if err != nil || config.Database.Password != want {
			t.Fatalf("%q: got %v and the wrong password", content, err)
		}
	}

	t.Setenv("MARMOT_DATABASE_PASSWORD", "hunter2")
	if err := loadConfig(""); err == nil || !strings.Contains(err.Error(), "both set") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("both settings: got %v", err)
	}
}

func TestLoadConfig_DatabasePasswordWithoutAFile(t *testing.T) {
	if err := loadConfig(""); err != nil || config.Database.Password != "postgres" {
		t.Fatalf("the default: got %v and %q", err, config.Database.Password)
	}
	t.Setenv("MARMOT_DATABASE_PASSWORD", "from-env")
	if err := loadConfig(""); err != nil || config.Database.Password != "from-env" {
		t.Fatalf("the environment: got %v and %q", err, config.Database.Password)
	}
}

func TestTheFilesOfModelsAndChatBotsAreSecret(t *testing.T) {
	c := &Config{}
	c.Server.EncryptionKeyFile, c.Database.PasswordFile, c.Auth.AdminPasswordFile = "/key", "/password", "/admin"
	c.Models.APIKeyPath = "/model"
	c.Models.Connections = []ModelConfig{{IdentityTokenPath: " /identity\n"}, {APIKeyPath: "/listed"}, {}}
	c.Chat.BotTokenPath, c.Chat.AppTokenPath = "/bot", "/app"
	c.Chat.Connections = []ChatBotConfig{{BotTokenPath: "/listed-bot", AppTokenPath: "/listed-app"}, {BotTokenPath: " "}}
	want := []string{"/key", "/password", "/admin", "/model", "/identity", "/listed", "/bot", "/app", "/listed-bot", "/listed-app"}
	got := c.SecretFiles()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("SecretFiles() = %v, want %v", got, want)
	}
}

// publicFiles are the settings that name a file without a secret. Every other setting that names a file has to be in SecretFiles.
var publicFiles = []string{"ca_cert_path", "cert_path"}

func TestEverySettingThatNamesASecretFileIsInSecretFiles(t *testing.T) {
	c := &Config{}
	var want []string
	var fill func(v reflect.Value, at string)
	fill = func(v reflect.Value, at string) {
		switch v.Kind() {
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			fill(v.Elem(), at)
		case reflect.Slice:
			if v.Type().Elem().Kind() == reflect.Struct {
				v.Set(reflect.MakeSlice(v.Type(), 1, 1))
				fill(v.Index(0), at+"[0]")
			}
		case reflect.Struct:
			for i := range v.NumField() {
				name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("mapstructure"), ",")
				field := v.Field(i)
				if field.Kind() == reflect.String && (strings.HasSuffix(name, "_file") || strings.HasSuffix(name, "_path")) && !slices.Contains(publicFiles, name) {
					field.SetString(at + "/" + name)
					want = append(want, at+"/"+name)
				} else if v.Type().Field(i).IsExported() {
					fill(field, at+"/"+name)
				}
			}
		}
	}
	fill(reflect.ValueOf(c).Elem(), "")

	got := c.SecretFiles()
	for _, name := range want {
		if !slices.Contains(got, name) {
			t.Errorf("SecretFiles leaves out %s: add it, or list it in publicFiles if it holds no secret", name)
		}
	}
	if len(got) != len(want) {
		t.Errorf("SecretFiles() = %v, want %v", got, want)
	}
}
