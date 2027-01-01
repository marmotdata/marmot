package config

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/viper"

	"github.com/marmotdata/marmot/internal/crypto"
)

type AnonymousAuthConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	Role    string `mapstructure:"role"`
}

type RateLimitConfig struct {
	Enabled bool `mapstructure:"enabled"`
}

// dockerName is the host name Docker gives a container that has none of its own: the start of its id, by which it can be called.
var dockerName = regexp.MustCompile(`^[0-9a-f]{12}$`)

// setupLinkCommand is what to run for a setup link on a host of this name. Docker puts dockerFile into every container.
func setupLinkCommand(dockerFile, host string) string {
	if _, err := os.Stat(dockerFile); err != nil {
		return "marmot setup-link"
	}
	if !dockerName.MatchString(host) {
		host = "<container>"
	}
	return "docker exec " + host + " marmot setup-link"
}

// SetupLinks reports whether a first administrator without a password gets one through a setup link, as is so unless auth.setup_link is false.
func (c *Config) SetupLinks() bool {
	return c.Auth.SetupLink == nil || *c.Auth.SetupLink
}

// FirstVisitorSetup reports whether whoever opens a new Marmot first may choose the first administrator's password without a setup link. A password given beforehand rules that out, also where the database was made without it.
func (c *Config) FirstVisitorSetup() bool {
	return c.SetupLinks() && c.Auth.FirstVisitorSetup && c.Auth.AdminPassword == "" && c.Auth.AdminPasswordFile == ""
}

type OAuthProviderConfig struct {
	Enabled          bool             `mapstructure:"enabled"`
	Type             string           `mapstructure:"type"`
	Name             string           `mapstructure:"name"`
	ClientID         string           `mapstructure:"client_id"`
	ClientSecret     string           `mapstructure:"client_secret"`
	URL              string           `mapstructure:"url"`
	Realm            string           `mapstructure:"realm"`
	RedirectURL      string           `mapstructure:"redirect_url"`
	Scopes           []string         `mapstructure:"scopes"`
	AllowSignup      bool             `mapstructure:"allow_signup"`
	AllowedAudiences []string         `mapstructure:"allowed_audiences"`
	GroupMapping     []GroupMapConfig `mapstructure:"group_mapping"`
	TeamSync         TeamSyncConfig   `mapstructure:"team_sync"`
	TLS              *TLSConfig       `mapstructure:"tls"`

	// AcceptOpaqueAccessTokens lets an access token that is not a JWT sign in through the provider's userinfo endpoint; such a token cannot be tied to Marmot, so this trusts every application the provider issues tokens to.
	AcceptOpaqueAccessTokens bool `mapstructure:"accept_opaque_access_tokens"`
}

type GroupMapConfig struct {
	GroupName string   `mapstructure:"group_name"`
	Roles     []string `mapstructure:"roles"`
}

type TeamSyncConfig struct {
	Enabled     bool            `mapstructure:"enabled"`
	StripPrefix string          `mapstructure:"strip_prefix"`
	Group       TeamGroupConfig `mapstructure:"group"`
}

type TeamGroupConfig struct {
	Claim  string          `mapstructure:"claim"`
	Filter TeamGroupFilter `mapstructure:"filter"`
}

type TeamGroupFilter struct {
	Mode    string `mapstructure:"mode"`
	Pattern string `mapstructure:"pattern"`
}

// DefaultMaxRequestBodyBytes matches the largest body any route takes on its own, the 10 MiB OpenLineage and product image limits.
const DefaultMaxRequestBodyBytes int64 = 10 << 20

// DefaultMaxIngestBodyBytes leaves room for an ingestion run of tens of thousands of assets with their schemas in its one batch.
const DefaultMaxIngestBodyBytes int64 = 256 << 20

// DefaultRequestBodyTimeout is how many seconds a request body may take to arrive, enough for the 10 MiB default body over a link of under 2 Mbit/s.
const DefaultRequestBodyTimeout = 60

// DefaultIngestBodyTimeout is how many seconds an ingestion run's batch may take to arrive, enough for the 256 MiB default batch at about 4 Mbit/s.
const DefaultIngestBodyTimeout = 600

// Config holds all configuration for the application
type Config struct {
	Server struct {
		Port                  int               `mapstructure:"port"`
		Host                  string            `mapstructure:"host"`
		RootURL               string            `mapstructure:"root_url"`
		CustomResponseHeaders map[string]string `mapstructure:"custom_response_headers"`
		EncryptionKey         string            `mapstructure:"encryption_key"`
		// EncryptionKeyFile is a file holding the encryption key, which Marmot makes on first start. The server reads it into EncryptionKey once the database is up.
		EncryptionKeyFile string           `mapstructure:"encryption_key_file"`
		AllowUnencrypted  bool             `mapstructure:"allow_unencrypted"`
		TLS               *ServerTLSConfig `mapstructure:"tls"`
		// MaxRequestBodyBytes is the most a request body may carry on any route without a limit of its own; zero means DefaultMaxRequestBodyBytes.
		MaxRequestBodyBytes int64 `mapstructure:"max_request_body_bytes"`
		// MaxIngestBodyBytes is the most an ingestion run's batch may carry, which is larger because a run sends every asset it found in one request; zero means DefaultMaxIngestBodyBytes.
		MaxIngestBodyBytes int64 `mapstructure:"max_ingest_body_bytes"`
		// RequestBodyTimeout is how many seconds a request body may take to arrive on any route without a timeout of its own; zero means DefaultRequestBodyTimeout.
		RequestBodyTimeout int `mapstructure:"request_body_timeout"`
		// IngestBodyTimeout is how many seconds an ingestion run's batch may take to arrive, which is longer because the batch is larger; zero means DefaultIngestBodyTimeout.
		IngestBodyTimeout int `mapstructure:"ingest_body_timeout"`
	} `mapstructure:"server"`

	Metrics struct {
		Enabled bool `mapstructure:"enabled"`
		Port    int  `mapstructure:"port"`
		// Deprecated: OwnerMetadataFields has no effect; Insights counts the users and teams added as asset owners. It is kept so configs that still set it load, and startup warns when it is set.
		OwnerMetadataFields []string `mapstructure:"owner_metadata_fields"`
		Schemas             struct {
			ExcludedAssetTypes []string `mapstructure:"excluded_asset_types"`
			ExcludedProviders  []string `mapstructure:"excluded_providers"`
		} `mapstructure:"schemas"`
		// Pprof serves Go's net/http/pprof profiles on the metrics port for profiling a running server; it is off by default and never served on the main port.
		Pprof struct {
			Enabled bool `mapstructure:"enabled"`
			// MutexProfileFraction samples one in this many mutex contention events while pprof is on; 0 leaves mutex profiling off.
			MutexProfileFraction int `mapstructure:"mutex_profile_fraction"`
			// BlockProfileRate samples blocking events at one per this many nanoseconds blocked while pprof is on; 0 leaves block profiling off.
			BlockProfileRate int `mapstructure:"block_profile_rate"`
		} `mapstructure:"pprof"`
	} `mapstructure:"metrics"`

	Database struct {
		Host     string `mapstructure:"host"`
		Port     int    `mapstructure:"port"`
		User     string `mapstructure:"user"`
		Password string `mapstructure:"password"`
		// PasswordFile is a file holding the password, read into Password when the config is loaded.
		PasswordFile string `mapstructure:"password_file"`
		Name         string `mapstructure:"name"`
		SSLMode      string `mapstructure:"sslmode"`
		MaxConns     int    `mapstructure:"max_conns"`
		IdleConns    int    `mapstructure:"idle_conns"`
		ConnLifetime int    `mapstructure:"conn_lifetime"`
		// DirectHost and DirectPort reach the database itself when host is a connection pooler, for the connections that hold a lock or listen for as long as they are open: a pooler that hands each transaction any connection can do neither. Empty uses host and port (MARMOT_DATABASE_DIRECT_HOST, MARMOT_DATABASE_DIRECT_PORT).
		DirectHost string `mapstructure:"direct_host"`
		DirectPort int    `mapstructure:"direct_port"`
	} `mapstructure:"database"`

	Logging struct {
		Level  string `mapstructure:"level"`
		Format string `mapstructure:"format"`
	} `mapstructure:"logging"`

	Auth struct {
		TOTP struct {
			Enabled  bool   `mapstructure:"enabled"`
			Required bool   `mapstructure:"required"`
			Issuer   string `mapstructure:"issuer"`
		} `mapstructure:"totp"`
		Google      *OAuthProviderConfig `mapstructure:"google"`
		GenericOIDC *OAuthProviderConfig `mapstructure:"generic_oidc"`
		GitHub      *OAuthProviderConfig `mapstructure:"github"`
		GitLab      *OAuthProviderConfig `mapstructure:"gitlab"`
		Keycloak    *OAuthProviderConfig `mapstructure:"keycloak"`
		Okta        *OAuthProviderConfig `mapstructure:"okta"`
		Slack       *OAuthProviderConfig `mapstructure:"slack"`
		Auth0       *OAuthProviderConfig `mapstructure:"auth0"`
		Anonymous   AnonymousAuthConfig  `mapstructure:"anonymous"`
		// SetupLink has the first administrator's password set through a one-time link from `marmot setup-link`. Unset does so for a new database and leaves an older one as it is, true also takes the known password of an older one away, and false gives a new one the known password.
		SetupLink *bool `mapstructure:"setup_link"`
		// SetupLinkCommand is what people are told to run for a link, as only whoever starts Marmot knows how to reach its command.
		SetupLinkCommand string `mapstructure:"setup_link_command"`
		// AdminPasswordFile holds the first administrator's password. It counts only while the first administrator still has the documented one, or has none and nobody else is an administrator.
		AdminPasswordFile string `mapstructure:"admin_password_file"`
		// AdminPassword is that password itself, for an environment variable. Nothing may print, log or return it.
		AdminPassword string `mapstructure:"admin_password"`
		// FirstVisitorSetup lets whoever opens a new Marmot in its first minutes choose the first administrator's password. Use the method of this name, which knows when it does not apply.
		FirstVisitorSetup bool `mapstructure:"first_visitor_setup"`
		DCR               struct {
			// AllowedRedirectHosts permits https redirect URIs on these hosts; empty keeps DCR loopback-only.
			AllowedRedirectHosts []string `mapstructure:"allowed_redirect_hosts"`
		} `mapstructure:"dcr"`
	} `mapstructure:"auth"`

	Docker struct {
		// Endpoint is a Docker that Marmot catalogs by itself, normally `marmot docker-proxy` beside it, which holds the socket so that Marmot does not.
		Endpoint string `mapstructure:"endpoint"`
	} `mapstructure:"docker"`

	OpenLineage struct {
		Auth struct {
			Enabled bool `mapstructure:"enabled"`
		} `mapstructure:"auth"`
	} `mapstructure:"openlineage"`

	RateLimit RateLimitConfig `mapstructure:"rate_limit"`

	UI struct {
		Banner BannerConfig `mapstructure:"banner"`
		// DefaultLanguage is the BCP 47 tag the web UI falls back to when a user has no language preference, empty means detect from the browser
		DefaultLanguage string `mapstructure:"default_language"`
	} `mapstructure:"ui"`

	Search struct {
		Timeout       int                  `mapstructure:"timeout"` // seconds
		Elasticsearch *ElasticsearchConfig `mapstructure:"elasticsearch"`
	} `mapstructure:"search"`

	Pipelines struct {
		MaxWorkers        int `mapstructure:"max_workers"`
		SchedulerInterval int `mapstructure:"scheduler_interval"`
		LeaseExpiry       int `mapstructure:"lease_expiry"`
		ClaimExpiry       int `mapstructure:"claim_expiry"`
	} `mapstructure:"pipelines"`

	Operator struct {
		Enabled        bool   `mapstructure:"enabled"`
		Namespace      string `mapstructure:"namespace"`
		ServiceAccount string `mapstructure:"service_account"`
	} `mapstructure:"operator"`

	Telemetry struct {
		Enabled  bool   `mapstructure:"enabled"`
		Endpoint string `mapstructure:"endpoint"`
		Interval int    `mapstructure:"interval"` // seconds
	} `mapstructure:"telemetry"`

	Plugins struct {
		// Registry overrides the OCI registry namespace core plugins
		// are installed from, e.g. an internal mirror.
		Registry string `mapstructure:"registry"`
		// Autoinstall lets Marmot download core plugins from the registry
		// when they are installed: at startup, and when a pipeline or an
		// admin installs one. Off, a plugin installs only from the plugins
		// directory or the cache. Defaults to true.
		Autoinstall bool `mapstructure:"autoinstall"`
		// Preinstall lists core plugins to install at startup on top of
		// those pipelines use; "all" installs every plugin this release
		// pins (MARMOT_PLUGINS_PREINSTALL, comma separated). Empty by
		// default.
		Preinstall []string `mapstructure:"preinstall"`
		// Updates lets core plugins move to newer versions without a Marmot upgrade.
		Updates struct {
			// Enabled turns on checking the signed plugin index for new versions and advisories. Defaults to true.
			Enabled bool `mapstructure:"enabled"`
			// Index overrides where the plugin index is read from: an OCI reference, by default <registry>/index:latest, or an https:// URL such as https://plugins.marmotdata.io/index.json.
			Index string `mapstructure:"index"`
			// AutoUpdate is off, security (move off versions with an advisory, the default) or patch (also apply patch releases).
			AutoUpdate string `mapstructure:"auto_update"`
			// CheckInterval is how often the index is checked, in seconds. Defaults to 12 hours.
			CheckInterval int `mapstructure:"check_interval"`
		} `mapstructure:"updates"`
		// AllowedFilePaths are the files and directories on the server that
		// a source's file settings, such as a token or certificate file, may
		// name, for admins who mount files for plugins deliberately. Any
		// other path is refused when a source is saved and when it runs,
		// because a plugin reads it as the server. Paths under
		// /var/run/secrets, /run/secrets, /proc and /etc are refused unless
		// an entry lies inside them. Empty by default
		// (MARMOT_PLUGINS_ALLOWED_FILE_PATHS, comma separated).
		AllowedFilePaths []string `mapstructure:"allowed_file_paths"`
		// Community configures plugins published by anyone, which Marmot runs sandboxed and only once an administrator approves them.
		Community CommunityPluginsConfig `mapstructure:"community"`
		// LocalRunner is the child process Marmot starts to run plugin tools once a pipeline has any switched on. The server never runs a tool itself.
		LocalRunner struct {
			// Enabled allows Marmot to start it. Turn it off to run tools only on runners of your own (`marmot ingest --serve --allow-tools`). Defaults to true (MARMOT_PLUGINS_LOCAL_RUNNER_ENABLED).
			Enabled bool `mapstructure:"enabled"`
		} `mapstructure:"local_runner"`
	} `mapstructure:"plugins"`

	// WorkloadIdentity makes Marmot an OIDC issuer for its own workloads, so
	// a pipeline signs in to a cloud or another system with a short-lived
	// token instead of a stored secret.
	WorkloadIdentity struct {
		// Issuer is the iss claim of the tokens Marmot mints and the base URL
		// of their discovery documents (MARMOT_WORKLOAD_IDENTITY_ISSUER).
		// Empty uses server.root_url. Systems trust this URL, so it must not
		// change casually, and it must be https and reachable by every
		// system that fetches its keys.
		Issuer string `mapstructure:"issuer"`
		// PipelineSubject is how a pipeline's tokens name it: "name"
		// (pipeline:<name>, the default) or "id" (pipeline-id:<uuid>, which
		// a rename or a reused name cannot change). Changing it changes
		// every pipeline's subject (MARMOT_WORKLOAD_IDENTITY_PIPELINE_SUBJECT).
		PipelineSubject string `mapstructure:"pipeline_subject"`
		// AllowUnencryptedKey keeps the signing keys in the database in
		// plain text when server.encryption_key is not set. For local
		// development only: the keys forge every identity Marmot mints
		// (MARMOT_WORKLOAD_IDENTITY_ALLOW_UNENCRYPTED_KEY).
		AllowUnencryptedKey bool `mapstructure:"allow_unencrypted_key"`
	} `mapstructure:"workload_identity"`

	// Query lets agents and users query queryable sources through Marmot.
	Query struct {
		Enabled        bool  `mapstructure:"enabled"`
		QueryTimeout   int   `mapstructure:"query_timeout"` // seconds
		MaxRowsDefault int64 `mapstructure:"max_rows_default"`
		MaxRowsCap     int64 `mapstructure:"max_rows_cap"`
		// InstanceIdleTTL is how long an unused plugin process is kept
		// alive between queries, in seconds.
		InstanceIdleTTL int `mapstructure:"instance_idle_ttl"`
		// Ingest-on-query rate limits, in seconds: the minimum gap between
		// query-triggered refreshes of one source, and between any two.
		IngestOnQuerySourceInterval int `mapstructure:"ingest_on_query_source_interval"`
		IngestOnQueryGlobalInterval int `mapstructure:"ingest_on_query_global_interval"`
		// Serve accepts mutual TLS connections from plugins that run outside Marmot (`marmot ingest --serve`) so they can answer queries. Plugins always dial in; Marmot never connects out to them.
		Serve struct {
			Enabled bool `mapstructure:"enabled"`
			// ListenAddress is where the serve listener binds.
			ListenAddress string `mapstructure:"listen_address"`
			// PublicAddress is the host:port serving plugins dial, when it differs from the API host on the listen port.
			PublicAddress string `mapstructure:"public_address"`
			// ReplicaAddress is the host, or host:port, other Marmot replicas reach this one on to forward queries for plugins connected here; without a port the listen port is used. Needed only with more than one replica.
			ReplicaAddress string `mapstructure:"replica_address"`
			// CAKeyURI, SigningKeyURI and ApprovalKeyURI keep the serving CA key, the query signing key and the approval key in a KMS instead of the database, as sigstore KMS URIs (awskms://, gcpkms://, azurekms://, hashivault://) naming ECDSA P-256 keys; all three or none. The approval key signs only approvals of tools, so it must be a key of its own. They are used when serving first starts; later keys come from rotations. ApprovalKeyURI also gives KMS-held keys made before approval keys existed their approval key.
			CAKeyURI       string `mapstructure:"ca_key_uri"`
			SigningKeyURI  string `mapstructure:"signing_key_uri"`
			ApprovalKeyURI string `mapstructure:"approval_key_uri"`
		} `mapstructure:"serve"`
	} `mapstructure:"query"`

	// Models are the language models set here rather than in the console, where they are read-only.
	Models ModelsConfig `mapstructure:"models"`

	// Agents are the agents Marmot runs.
	Agents AgentsConfig `mapstructure:"agents"`

	// Knowledge is how Marmot keeps what a company knows.
	Knowledge KnowledgeConfig `mapstructure:"knowledge"`

	// Chat is asking Marmot from chat, and the bots set here rather than in the console, where they are read-only.
	Chat ChatConfig `mapstructure:"chat"`
}

type BannerConfig struct {
	Enabled     bool   `mapstructure:"enabled"`
	Dismissible bool   `mapstructure:"dismissible"`
	Variant     string `mapstructure:"variant"`
	Message     string `mapstructure:"message"`
	ID          string `mapstructure:"id"`
}

// ElasticsearchConfig holds configuration for the optional Elasticsearch search backend.
type ElasticsearchConfig struct {
	Enabled        bool       `mapstructure:"enabled"`
	Addresses      []string   `mapstructure:"addresses"`
	Username       string     `mapstructure:"username"`
	Password       string     `mapstructure:"password"`
	Index          string     `mapstructure:"index"`
	TLS            *TLSConfig `mapstructure:"tls"`
	BulkSize       int        `mapstructure:"bulk_size"`
	FlushInterval  int        `mapstructure:"flush_interval"` // milliseconds
	ReindexOnStart bool       `mapstructure:"reindex_on_start"`
	Shards         *int       `mapstructure:"shards"`
	Replicas       *int       `mapstructure:"replicas"`
}

var (
	config *Config
	once   sync.Once
)

// Quiet keeps Load from saying that there is no config file, for a command whose output is read by someone.
var Quiet bool

// Load initializes and loads the config
func Load(configPath string) (*Config, error) {
	var err error
	once.Do(func() {
		err = loadConfig(configPath)
	})
	return config, err
}

// Get returns the current config, panics if config is not loaded
func Get() *Config {
	if config == nil {
		panic("config is not loaded")
	}
	return config
}

func loadConfig(configPath string) error {
	v := viper.New()

	if configPath != "" {
		v.SetConfigFile(configPath)
	} else {
		v.AddConfigPath(".")
		v.SetConfigName("config")
		v.SetConfigType("yaml")
	}

	// Read config file first
	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return fmt.Errorf("failed to read config file: %w", err)
		}
		if !Quiet {
			fmt.Printf("No config file found, using defaults and environment variables\n")
		}
	}

	// Set up environment variables
	v.SetEnvPrefix("MARMOT")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// Explicitly bind auth provider config env vars
	v.BindEnv("auth.okta.client_id")
	v.BindEnv("auth.okta.client_secret")
	v.BindEnv("auth.okta.url")
	v.BindEnv("auth.okta.redirect_url")
	v.BindEnv("auth.totp.enabled")
	v.BindEnv("auth.totp.required")
	v.BindEnv("auth.totp.issuer")
	v.BindEnv("auth.okta.enabled")
	v.BindEnv("auth.okta.type")
	v.BindEnv("auth.okta.name")
	v.BindEnv("auth.okta.allow_signup")
	v.BindEnv("auth.okta.allowed_audiences")
	v.BindEnv("auth.okta.accept_opaque_access_tokens")
	v.BindEnv("auth.okta.team_sync.enabled")
	v.BindEnv("auth.okta.team_sync.group_claim")
	v.BindEnv("auth.okta.tls.insecure_skip_verify")
	v.BindEnv("auth.okta.tls.min_version")
	v.BindEnv("auth.okta.tls.ca_cert_path")
	v.BindEnv("auth.okta.tls.cert_path")
	v.BindEnv("auth.okta.tls.key_path")

	v.BindEnv("auth.google.client_id")
	v.BindEnv("auth.google.client_secret")
	v.BindEnv("auth.google.redirect_url")
	v.BindEnv("auth.google.enabled")
	v.BindEnv("auth.google.type")
	v.BindEnv("auth.google.name")
	v.BindEnv("auth.google.allow_signup")
	v.BindEnv("auth.google.allowed_audiences")
	v.BindEnv("auth.google.accept_opaque_access_tokens")

	v.BindEnv("auth.generic_oidc.client_id")
	v.BindEnv("auth.generic_oidc.client_secret")
	v.BindEnv("auth.generic_oidc.url")
	v.BindEnv("auth.generic_oidc.redirect_url")
	v.BindEnv("auth.generic_oidc.enabled")
	v.BindEnv("auth.generic_oidc.type")
	v.BindEnv("auth.generic_oidc.name")
	v.BindEnv("auth.generic_oidc.allow_signup")
	v.BindEnv("auth.generic_oidc.allowed_audiences")
	v.BindEnv("auth.generic_oidc.accept_opaque_access_tokens")
	v.BindEnv("auth.generic_oidc.team_sync.enabled")
	v.BindEnv("auth.generic_oidc.team_sync.group_claim")
	v.BindEnv("auth.generic_oidc.tls.insecure_skip_verify")
	v.BindEnv("auth.generic_oidc.tls.min_version")
	v.BindEnv("auth.generic_oidc.tls.ca_cert_path")
	v.BindEnv("auth.generic_oidc.tls.cert_path")
	v.BindEnv("auth.generic_oidc.tls.key_path")

	v.BindEnv("auth.github.client_id")
	v.BindEnv("auth.github.client_secret")
	v.BindEnv("auth.github.redirect_url")
	v.BindEnv("auth.github.enabled")
	v.BindEnv("auth.github.type")
	v.BindEnv("auth.github.name")
	v.BindEnv("auth.github.allow_signup")

	v.BindEnv("auth.gitlab.client_id")
	v.BindEnv("auth.gitlab.client_secret")
	v.BindEnv("auth.gitlab.url")
	v.BindEnv("auth.gitlab.redirect_url")
	v.BindEnv("auth.gitlab.enabled")
	v.BindEnv("auth.gitlab.type")
	v.BindEnv("auth.gitlab.name")
	v.BindEnv("auth.gitlab.allow_signup")
	v.BindEnv("auth.gitlab.allowed_audiences")
	v.BindEnv("auth.gitlab.accept_opaque_access_tokens")
	v.BindEnv("auth.gitlab.tls.insecure_skip_verify")
	v.BindEnv("auth.gitlab.tls.min_version")
	v.BindEnv("auth.gitlab.tls.ca_cert_path")
	v.BindEnv("auth.gitlab.tls.cert_path")
	v.BindEnv("auth.gitlab.tls.key_path")

	v.BindEnv("auth.keycloak.client_id")
	v.BindEnv("auth.keycloak.client_secret")
	v.BindEnv("auth.keycloak.url")
	v.BindEnv("auth.keycloak.realm")
	v.BindEnv("auth.keycloak.redirect_url")
	v.BindEnv("auth.keycloak.enabled")
	v.BindEnv("auth.keycloak.type")
	v.BindEnv("auth.keycloak.name")
	v.BindEnv("auth.keycloak.allow_signup")
	v.BindEnv("auth.keycloak.allowed_audiences")
	v.BindEnv("auth.keycloak.accept_opaque_access_tokens")
	v.BindEnv("auth.keycloak.team_sync.enabled")
	v.BindEnv("auth.keycloak.team_sync.group_claim")
	v.BindEnv("auth.keycloak.tls.insecure_skip_verify")
	v.BindEnv("auth.keycloak.tls.min_version")
	v.BindEnv("auth.keycloak.tls.ca_cert_path")
	v.BindEnv("auth.keycloak.tls.cert_path")
	v.BindEnv("auth.keycloak.tls.key_path")

	v.BindEnv("auth.slack.client_id")
	v.BindEnv("auth.slack.client_secret")
	v.BindEnv("auth.slack.redirect_url")
	v.BindEnv("auth.slack.enabled")
	v.BindEnv("auth.slack.type")
	v.BindEnv("auth.slack.name")
	v.BindEnv("auth.slack.allow_signup")
	v.BindEnv("auth.slack.allowed_audiences")
	v.BindEnv("auth.slack.accept_opaque_access_tokens")

	v.BindEnv("auth.auth0.client_id")
	v.BindEnv("auth.auth0.client_secret")
	v.BindEnv("auth.auth0.url")
	v.BindEnv("auth.auth0.redirect_url")
	v.BindEnv("auth.auth0.enabled")
	v.BindEnv("auth.auth0.type")
	v.BindEnv("auth.auth0.name")
	v.BindEnv("auth.auth0.allow_signup")
	v.BindEnv("auth.auth0.allowed_audiences")
	v.BindEnv("auth.auth0.accept_opaque_access_tokens")
	v.BindEnv("auth.auth0.team_sync.enabled")
	v.BindEnv("auth.auth0.team_sync.group_claim")
	v.BindEnv("auth.auth0.tls.insecure_skip_verify")
	v.BindEnv("auth.auth0.tls.min_version")
	v.BindEnv("auth.auth0.tls.ca_cert_path")
	v.BindEnv("auth.auth0.tls.cert_path")
	v.BindEnv("auth.auth0.tls.key_path")

	v.BindEnv("auth.anonymous.enabled")
	v.BindEnv("auth.anonymous.role")

	v.BindEnv("auth.setup_link")
	v.BindEnv("auth.setup_link_command")
	v.BindEnv("auth.admin_password_file")
	v.BindEnv("auth.admin_password")
	v.BindEnv("auth.first_visitor_setup")
	v.BindEnv("auth.dcr.allowed_redirect_hosts")

	v.BindEnv("docker.endpoint")

	v.BindEnv("openlineage.auth.enabled")

	v.BindEnv("server.root_url")
	v.BindEnv("server.encryption_key")
	v.BindEnv("server.encryption_key_file")
	v.BindEnv("server.allow_unencrypted")
	v.BindEnv("server.tls.min_version")
	v.BindEnv("server.tls.cert_path")
	v.BindEnv("server.tls.key_path")
	v.BindEnv("server.tls.ca_cert_path")

	// Rate limit env vars
	v.BindEnv("rate_limit.enabled")

	// UI banner env vars
	v.BindEnv("ui.banner.enabled")
	v.BindEnv("ui.banner.dismissible")
	v.BindEnv("ui.banner.variant")
	v.BindEnv("ui.banner.message")
	v.BindEnv("ui.banner.id")

	// Pipelines env vars
	v.BindEnv("pipelines.max_workers")
	v.BindEnv("pipelines.scheduler_interval")
	v.BindEnv("pipelines.lease_expiry")
	v.BindEnv("pipelines.claim_expiry")

	// Operator env vars
	v.BindEnv("operator.enabled")
	v.BindEnv("operator.namespace")
	v.BindEnv("operator.service_account")

	// Data query env vars
	v.BindEnv("workload_identity.issuer")
	v.BindEnv("workload_identity.pipeline_subject")
	v.BindEnv("workload_identity.allow_unencrypted_key")
	v.BindEnv("query.enabled")
	v.BindEnv("query.query_timeout")
	v.BindEnv("query.max_rows_default")
	v.BindEnv("query.max_rows_cap")
	v.BindEnv("query.instance_idle_ttl")
	v.BindEnv("query.ingest_on_query_source_interval")
	v.BindEnv("query.ingest_on_query_global_interval")
	v.BindEnv("query.serve.enabled")
	v.BindEnv("query.serve.listen_address")
	v.BindEnv("query.serve.public_address")
	v.BindEnv("query.serve.replica_address")
	v.BindEnv("query.serve.ca_key_uri")
	v.BindEnv("query.serve.signing_key_uri")
	v.BindEnv("query.serve.approval_key_uri")

	// Telemetry env vars
	v.BindEnv("telemetry.enabled")
	v.BindEnv("telemetry.endpoint")
	v.BindEnv("telemetry.interval")

	// Search env vars
	v.BindEnv("search.timeout")
	v.BindEnv("search.elasticsearch.enabled")
	v.BindEnv("search.elasticsearch.addresses")
	v.BindEnv("search.elasticsearch.username")
	v.BindEnv("search.elasticsearch.password")
	v.BindEnv("search.elasticsearch.index")
	v.BindEnv("search.elasticsearch.bulk_size")
	v.BindEnv("search.elasticsearch.flush_interval")
	v.BindEnv("search.elasticsearch.reindex_on_start")
	v.BindEnv("search.elasticsearch.tls.insecure_skip_verify")
	v.BindEnv("search.elasticsearch.tls.min_version")
	v.BindEnv("search.elasticsearch.tls.ca_cert_path")
	v.BindEnv("search.elasticsearch.tls.cert_path")
	v.BindEnv("search.elasticsearch.tls.key_path")

	v.BindEnv("plugins.allowed_file_paths")
	v.BindEnv("plugins.preinstall")
	v.BindEnv("plugins.local_runner.enabled")
	v.BindEnv("database.password")
	v.BindEnv("database.password_file")
	v.BindEnv("database.direct_host")
	v.BindEnv("database.direct_port")

	bindModelsEnv(v)
	bindChatEnv(v)
	for name := range agentSettings {
		_ = v.BindEnv(name)
	}
	for name := range knowledgeSettings {
		_ = v.BindEnv(name)
	}

	// Set defaults
	setDefaults(v)

	if err := checkModelsShape(v); err != nil {
		return err
	}
	if err := checkChatShape(v); err != nil {
		return err
	}

	// Checked here because the errors of Unmarshal repeat the value. YAML reads 0123 or 1e5 as a number, which is not what the person would type to sign in.
	if password := v.Get("auth.admin_password"); password != nil {
		if _, ok := password.(string); !ok {
			return errors.New("auth.admin_password is not text: put quotes around it")
		}
	}

	// Initialize config struct
	config = &Config{}
	if err := v.Unmarshal(config); err != nil {
		return fmt.Errorf("failed to unmarshal config: %w", err)
	}
	// An empty one would leave people without the way in.
	host, _ := os.Hostname()
	config.Auth.SetupLinkCommand = cmp.Or(config.Auth.SetupLinkCommand, setupLinkCommand("/.dockerenv", host))
	// An empty value reads as false, and nobody should get a known password for having left it empty.
	if v.GetString("auth.setup_link") == "" {
		config.Auth.SetupLink = nil
	}
	// As a password file is read, since a Secret or a script often adds a line break.
	config.Auth.AdminPassword = strings.TrimRight(config.Auth.AdminPassword, "\r\n")

	if err := validate(config); err != nil {
		return err
	}
	if err := config.readPasswordFile(); err != nil {
		return err
	}
	if err := config.Knowledge.check(); err != nil {
		return err
	}
	return config.Agents.check()
}

// readPasswordFile sets the database password from database.password_file. Without the setting it does nothing.
func (c *Config) readPasswordFile() error {
	path := c.Database.PasswordFile
	if path == "" {
		return nil
	}
	password, err := crypto.ReadSecretFile(path)
	if err != nil {
		return fmt.Errorf("database.password_file: %w", err)
	}
	if password == "" {
		return fmt.Errorf("database.password_file: the file %s is empty: put the database's password in it", path)
	}
	c.Database.Password = password
	return nil
}

// SecretFiles are the files holding the server's own secrets, which no plugin may be pointed at.
func (c *Config) SecretFiles() []string {
	var files []string
	named := []string{c.Server.EncryptionKeyFile, c.Database.PasswordFile, c.Auth.AdminPasswordFile}
	for _, m := range append([]ModelConfig{c.Models.ModelConfig}, c.Models.Connections...) {
		named = append(named, m.APIKeyPath, m.IdentityTokenPath)
	}
	for _, b := range append([]ChatBotConfig{c.Chat.ChatBotConfig}, c.Chat.Connections...) {
		named = append(named, b.BotTokenPath, b.AppTokenPath)
	}
	if c.Server.TLS != nil {
		named = append(named, c.Server.TLS.KeyPath)
	}
	var clients []*TLSConfig
	if c.Search.Elasticsearch != nil {
		clients = append(clients, c.Search.Elasticsearch.TLS)
	}
	for _, p := range []*OAuthProviderConfig{c.Auth.Google, c.Auth.GenericOIDC, c.Auth.GitHub, c.Auth.GitLab, c.Auth.Keycloak, c.Auth.Okta, c.Auth.Slack, c.Auth.Auth0} {
		if p != nil {
			clients = append(clients, p.TLS)
		}
	}
	for _, t := range clients {
		if t != nil {
			named = append(named, t.KeyPath)
		}
	}
	for _, file := range named {
		if file = strings.TrimSpace(file); file != "" {
			files = append(files, file)
		}
	}
	return files
}

// CommunityPluginsConfig configures community plugins.
type CommunityPluginsConfig struct {
	// Enabled lets administrators approve community plugins and pipelines run them. Off by default, and refused at startup when this machine cannot sandbox a plugin at Sandbox.Minimum.
	Enabled bool `mapstructure:"enabled"`
	// RegistryURL is where the listing of community plugins is read from.
	RegistryURL string `mapstructure:"registry_url"`
	Sandbox     struct {
		// Minimum is the weakest sandbox a community plugin may run in: restricted (the default) or namespaces.
		Minimum string `mapstructure:"minimum"`
	} `mapstructure:"sandbox"`
	Sigstore struct {
		// TrustedRoot is a Sigstore trusted root file to check signatures against in place of the public instance's built into Marmot.
		TrustedRoot string `mapstructure:"trusted_root"`
	} `mapstructure:"sigstore"`
	// Allowlist, when set, is a file or https:// URL listing the only plugin versions that may be approved, one namespace/name@sha256:<digest> per line.
	Allowlist string `mapstructure:"allowlist"`
	// AllowPrivateHosts lets a pipeline's owner allow a community plugin to reach a private, local or loopback endpoint or a Unix socket. Defaults to true.
	AllowPrivateHosts bool `mapstructure:"allow_private_hosts"`
	// AllowedPorts, when not empty, are the only ports community plugins may connect to.
	AllowedPorts []int `mapstructure:"allowed_ports"`
	// EgressProxy is an HTTP proxy connections to public addresses are opened through.
	EgressProxy string `mapstructure:"egress_proxy"`
	// Limits bound what one community plugin may use and return.
	Limits CommunityLimitsConfig `mapstructure:"limits"`
}

// CommunityLimitsConfig bounds community plugins. A zero value takes the built-in default; sizes are written such as 8GiB or 512MiB and durations in seconds.
type CommunityLimitsConfig struct {
	Memory           string  `mapstructure:"memory"`
	MaxMemory        string  `mapstructure:"max_memory"`
	Processes        uint64  `mapstructure:"processes"`
	MaxProcesses     uint64  `mapstructure:"max_processes"`
	CPUs             float64 `mapstructure:"cpus"`
	Scratch          string  `mapstructure:"scratch"`
	RunTimeout       int     `mapstructure:"run_timeout"`
	MinInterval      int     `mapstructure:"min_interval"`
	MaxResultBytes   int     `mapstructure:"max_result_bytes"`
	MaxAssets        int     `mapstructure:"max_assets"`
	MaxLineage       int     `mapstructure:"max_lineage"`
	MaxDocumentation int     `mapstructure:"max_documentation"`
	MaxStatistics    int     `mapstructure:"max_statistics"`
	MaxRunHistory    int     `mapstructure:"max_run_history"`
	MaxGlossaryTerms int     `mapstructure:"max_glossary_terms"`
	MaxZoneBindings  int     `mapstructure:"max_zone_bindings"`
	MaxStringBytes   int     `mapstructure:"max_string_bytes"`
	MaxTextBytes     int     `mapstructure:"max_text_bytes"`
	MaxMetadataKeys  int     `mapstructure:"max_metadata_keys"`
	MaxColumns       int     `mapstructure:"max_columns"`
	MaxQueryRows     int     `mapstructure:"max_query_rows"`
	MaxQueryBytes    int64   `mapstructure:"max_query_bytes"`
	// MaxBinaryBytes caps the plugin binary Marmot downloads for one platform, such as 1GiB.
	MaxBinaryBytes string `mapstructure:"max_binary_bytes"`
}

// LoadCommunity reads only the plugins.community settings, for a command that runs community plugins away from the server such as marmot ingest: the built-in defaults, then configFile when not empty, then MARMOT_PLUGINS_COMMUNITY_* environment variables, named as the server reads them. Nothing else in the file or the environment is read or checked.
func LoadCommunity(configFile string) (CommunityPluginsConfig, error) {
	v := viper.New()
	if configFile != "" {
		v.SetConfigFile(configFile)
		if err := v.ReadInConfig(); err != nil {
			return CommunityPluginsConfig{}, fmt.Errorf("failed to read config file: %w", err)
		}
	}
	v.SetEnvPrefix("MARMOT")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	setDefaults(v)

	var settings struct {
		Plugins struct {
			Community CommunityPluginsConfig `mapstructure:"community"`
		} `mapstructure:"plugins"`
	}
	if err := v.Unmarshal(&settings); err != nil {
		return CommunityPluginsConfig{}, fmt.Errorf("failed to read plugins.community: %w", err)
	}
	return settings.Plugins.Community, nil
}

// DefaultCommunityRegistryURL is where the listing of community plugins is read from by default.
const DefaultCommunityRegistryURL = "https://plugins.marmotdata.io"

func setDefaults(v *viper.Viper) {
	// Server defaults
	v.SetDefault("server.port", 8080)
	v.SetDefault("server.host", "0.0.0.0")
	v.SetDefault("server.allow_unencrypted", false)
	v.SetDefault("server.max_request_body_bytes", DefaultMaxRequestBodyBytes)
	v.SetDefault("server.max_ingest_body_bytes", DefaultMaxIngestBodyBytes)
	v.SetDefault("server.request_body_timeout", DefaultRequestBodyTimeout)
	v.SetDefault("server.ingest_body_timeout", DefaultIngestBodyTimeout)

	// Metrics defaults
	v.SetDefault("metrics.enabled", false)
	v.SetDefault("metrics.port", 9090)
	v.SetDefault("metrics.schemas.excluded_asset_types", []string{"Service"})
	v.SetDefault("metrics.schemas.excluded_providers", []string{})
	v.SetDefault("metrics.pprof.enabled", false)
	v.SetDefault("metrics.pprof.mutex_profile_fraction", 10)
	v.SetDefault("metrics.pprof.block_profile_rate", 10000)

	// Database defaults
	v.SetDefault("database.host", "localhost")
	v.SetDefault("database.port", 5432)
	v.SetDefault("database.user", "postgres")
	// Without the default, a password beside a password file was set by someone.
	if v.GetString("database.password_file") == "" {
		v.SetDefault("database.password", "postgres")
	}
	v.SetDefault("database.name", "marmot")
	v.SetDefault("database.sslmode", "disable")
	v.SetDefault("database.max_conns", 50)
	v.SetDefault("database.idle_conns", 25)
	v.SetDefault("database.conn_lifetime", 5) // minutes

	v.SetDefault("auth.totp.enabled", false)
	v.SetDefault("auth.totp.required", false)
	v.SetDefault("auth.totp.issuer", "Marmot")
	v.SetDefault("auth.anonymous.role", "user")
	v.SetDefault("auth.first_visitor_setup", true)

	// OpenLineage defaults
	v.SetDefault("openlineage.auth.enabled", true)

	// Logging defaults
	v.SetDefault("logging.level", "info")
	v.SetDefault("logging.format", "json")

	v.SetDefault("plugins.autoinstall", true)
	v.SetDefault("plugins.registry", "")
	v.SetDefault("plugins.allowed_file_paths", []string{})
	v.SetDefault("plugins.preinstall", []string{})
	v.SetDefault("plugins.updates.enabled", true)
	v.SetDefault("plugins.updates.index", "")
	v.SetDefault("plugins.updates.auto_update", "security")
	v.SetDefault("plugins.updates.check_interval", 43200)
	v.SetDefault("plugins.community.enabled", false)
	v.SetDefault("plugins.community.registry_url", DefaultCommunityRegistryURL)
	v.SetDefault("plugins.community.sandbox.minimum", "restricted")
	v.SetDefault("plugins.community.sigstore.trusted_root", "")
	v.SetDefault("plugins.community.allowlist", "")
	v.SetDefault("plugins.community.allow_private_hosts", true)
	v.SetDefault("plugins.community.allowed_ports", []int{})
	v.SetDefault("plugins.community.egress_proxy", "")
	v.SetDefault("plugins.community.limits.memory", "")
	v.SetDefault("plugins.community.limits.max_memory", "")
	v.SetDefault("plugins.community.limits.processes", 0)
	v.SetDefault("plugins.community.limits.max_processes", 0)
	v.SetDefault("plugins.community.limits.cpus", 0.0)
	v.SetDefault("plugins.community.limits.scratch", "")
	v.SetDefault("plugins.community.limits.run_timeout", 0)
	v.SetDefault("plugins.community.limits.min_interval", 0)
	v.SetDefault("plugins.community.limits.max_result_bytes", 0)
	v.SetDefault("plugins.community.limits.max_assets", 0)
	v.SetDefault("plugins.community.limits.max_lineage", 0)
	v.SetDefault("plugins.community.limits.max_documentation", 0)
	v.SetDefault("plugins.community.limits.max_statistics", 0)
	v.SetDefault("plugins.community.limits.max_run_history", 0)
	v.SetDefault("plugins.community.limits.max_glossary_terms", 0)
	v.SetDefault("plugins.community.limits.max_zone_bindings", 0)
	v.SetDefault("plugins.community.limits.max_string_bytes", 0)
	v.SetDefault("plugins.community.limits.max_text_bytes", 0)
	v.SetDefault("plugins.community.limits.max_metadata_keys", 0)
	v.SetDefault("plugins.community.limits.max_columns", 0)
	v.SetDefault("plugins.community.limits.max_query_rows", 0)
	v.SetDefault("plugins.community.limits.max_query_bytes", 0)
	v.SetDefault("plugins.community.limits.max_binary_bytes", "")

	// Auth defaults
	v.SetDefault("auth.okta.type", "okta")
	v.SetDefault("auth.okta.name", "Okta")
	v.SetDefault("auth.okta.allow_signup", true)
	v.SetDefault("auth.okta.scopes", []string{"openid", "profile", "email", "groups", "offline_access"})
	v.SetDefault("auth.okta.team_sync.enabled", false)
	v.SetDefault("auth.okta.team_sync.group_claim", "groups")

	v.SetDefault("auth.google.type", "google")
	v.SetDefault("auth.google.name", "Google")
	v.SetDefault("auth.google.allow_signup", true)
	v.SetDefault("auth.google.scopes", []string{"openid", "profile", "email"})

	v.SetDefault("auth.generic_oidc.type", "generic_oidc")
	v.SetDefault("auth.generic_oidc.name", "SSO")
	v.SetDefault("auth.generic_oidc.allow_signup", true)
	v.SetDefault("auth.generic_oidc.scopes", []string{"openid", "profile", "email"})
	v.SetDefault("auth.generic_oidc.team_sync.enabled", false)
	v.SetDefault("auth.generic_oidc.team_sync.group_claim", "groups")

	v.SetDefault("auth.github.type", "github")
	v.SetDefault("auth.github.name", "GitHub")
	v.SetDefault("auth.github.allow_signup", true)
	v.SetDefault("auth.github.scopes", []string{"user:email"})

	v.SetDefault("auth.gitlab.type", "gitlab")
	v.SetDefault("auth.gitlab.name", "GitLab")
	v.SetDefault("auth.gitlab.allow_signup", true)
	v.SetDefault("auth.gitlab.url", "https://gitlab.com")
	v.SetDefault("auth.gitlab.scopes", []string{"openid", "profile", "email"})

	v.SetDefault("auth.keycloak.type", "keycloak")
	v.SetDefault("auth.keycloak.name", "Keycloak")
	v.SetDefault("auth.keycloak.allow_signup", true)
	v.SetDefault("auth.keycloak.scopes", []string{"openid", "profile", "email"})
	v.SetDefault("auth.keycloak.team_sync.enabled", false)
	v.SetDefault("auth.keycloak.team_sync.group_claim", "groups")

	v.SetDefault("auth.slack.type", "slack")
	v.SetDefault("auth.slack.name", "Slack")
	v.SetDefault("auth.slack.allow_signup", true)
	v.SetDefault("auth.slack.scopes", []string{"openid", "profile", "email"})

	v.SetDefault("auth.auth0.type", "auth0")
	v.SetDefault("auth.auth0.name", "Auth0")
	v.SetDefault("auth.auth0.allow_signup", true)
	v.SetDefault("auth.auth0.scopes", []string{"openid", "profile", "email"})
	v.SetDefault("auth.auth0.team_sync.enabled", false)
	v.SetDefault("auth.auth0.team_sync.group_claim", "groups")

	// Rate limit defaults
	v.SetDefault("rate_limit.enabled", false)

	// UI defaults
	v.SetDefault("ui.banner.enabled", false)
	v.SetDefault("ui.banner.dismissible", true)
	v.SetDefault("ui.banner.variant", "info")
	v.SetDefault("ui.banner.message", "")
	v.SetDefault("ui.banner.id", "banner-1")

	// Pipelines defaults
	v.SetDefault("pipelines.max_workers", 10)
	v.SetDefault("pipelines.scheduler_interval", 60)
	v.SetDefault("pipelines.lease_expiry", 300)
	v.SetDefault("pipelines.claim_expiry", 30)

	// Local runner defaults
	v.SetDefault("plugins.local_runner.enabled", true)

	// Data query defaults
	v.SetDefault("workload_identity.issuer", "")
	v.SetDefault("workload_identity.pipeline_subject", "name")
	v.SetDefault("workload_identity.allow_unencrypted_key", false)
	v.SetDefault("chat.enabled", true)
	for name, value := range agentSettings {
		v.SetDefault(name, value)
	}
	for name, value := range knowledgeSettings {
		v.SetDefault(name, value)
	}

	v.SetDefault("query.enabled", true)
	v.SetDefault("query.query_timeout", 60)
	v.SetDefault("query.max_rows_default", 1000)
	v.SetDefault("query.max_rows_cap", 10000)
	v.SetDefault("query.instance_idle_ttl", 300)
	v.SetDefault("query.ingest_on_query_source_interval", 3600)
	v.SetDefault("query.ingest_on_query_global_interval", 60)
	v.SetDefault("query.serve.enabled", false)
	v.SetDefault("query.serve.listen_address", ":8443")

	// Operator defaults
	v.SetDefault("operator.service_account", "marmot-ingest")

	// Telemetry defaults
	v.SetDefault("telemetry.enabled", true)
	v.SetDefault("telemetry.endpoint", "https://telemetry.marmotdata.io/v1/ingest")
	v.SetDefault("telemetry.interval", 86400) // 24h

	// Search defaults
	v.SetDefault("search.timeout", 10) // 10 seconds
	v.SetDefault("search.elasticsearch.enabled", false)
	v.SetDefault("search.elasticsearch.index", "marmot")
	v.SetDefault("search.elasticsearch.bulk_size", 500)
	v.SetDefault("search.elasticsearch.flush_interval", 1000)
	v.SetDefault("search.elasticsearch.reindex_on_start", false)
}

// BuildDSN builds a PostgreSQL connection string from config, escaping the user, password and database name so characters such as @, /, :, ? and # survive
func (c *Config) BuildDSN() string {
	return c.dsn(c.Database.Host, c.Database.Port)
}

// BuildDirectDSN is BuildDSN for a connection that must reach the database itself rather than a pooler: it uses database.direct_host and database.direct_port where they are set.
func (c *Config) BuildDirectDSN() string {
	host, port := c.Database.Host, c.Database.Port
	if c.Database.DirectHost != "" {
		host = c.Database.DirectHost
	}
	if c.Database.DirectPort != 0 {
		port = c.Database.DirectPort
	}
	return c.dsn(host, port)
}

func (c *Config) dsn(host string, port int) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.Database.User, c.Database.Password),
		Host:     net.JoinHostPort(host, strconv.Itoa(port)),
		Path:     "/" + c.Database.Name,
		RawQuery: url.Values{"sslmode": {c.Database.SSLMode}}.Encode(),
	}
	return u.String()
}

func validate(cfg *Config) error {
	if cfg.Auth.TOTP.Required && !cfg.Auth.TOTP.Enabled {
		return fmt.Errorf("auth.totp.required requires auth.totp.enabled")
	}
	if cfg.Server.EncryptionKey != "" && cfg.Server.EncryptionKeyFile != "" {
		return fmt.Errorf("server.encryption_key and server.encryption_key_file are both set: keep the one that holds the key this Marmot already uses and remove the other")
	}
	if cfg.Auth.AdminPassword != "" && cfg.Auth.AdminPasswordFile != "" {
		return errors.New("auth.admin_password (MARMOT_AUTH_ADMIN_PASSWORD) and auth.admin_password_file are both set: keep one of them")
	}
	if cfg.Auth.TOTP.Required && cfg.Server.EncryptionKey == "" && cfg.Server.EncryptionKeyFile == "" {
		return fmt.Errorf("auth.totp.required requires server.encryption_key")
	}
	if cfg.Server.Port < 1 || cfg.Server.Port > 65535 {
		return fmt.Errorf("invalid server port: %d", cfg.Server.Port)
	}

	if cfg.Server.MaxRequestBodyBytes < 0 {
		return fmt.Errorf("invalid server.max_request_body_bytes: %d", cfg.Server.MaxRequestBodyBytes)
	}
	if cfg.Server.MaxIngestBodyBytes < 0 {
		return fmt.Errorf("invalid server.max_ingest_body_bytes: %d", cfg.Server.MaxIngestBodyBytes)
	}
	if cfg.Server.RequestBodyTimeout < 0 {
		return fmt.Errorf("invalid server.request_body_timeout: %d", cfg.Server.RequestBodyTimeout)
	}
	if cfg.Server.IngestBodyTimeout < 0 {
		return fmt.Errorf("invalid server.ingest_body_timeout: %d", cfg.Server.IngestBodyTimeout)
	}

	if cfg.Database.Password != "" && cfg.Database.PasswordFile != "" {
		return fmt.Errorf("database.password and database.password_file are both set: keep one and remove the other")
	}
	if cfg.Database.Port < 1 || cfg.Database.Port > 65535 {
		return fmt.Errorf("invalid database port: %d", cfg.Database.Port)
	}

	if cfg.Database.DirectPort < 0 || cfg.Database.DirectPort > 65535 {
		return fmt.Errorf("invalid database.direct_port: %d", cfg.Database.DirectPort)
	}

	validLevels := map[string]bool{
		"trace": true,
		"debug": true,
		"info":  true,
		"warn":  true,
		"error": true,
		"fatal": true,
		"panic": true,
	}
	if !validLevels[strings.ToLower(cfg.Logging.Level)] {
		return fmt.Errorf("invalid logging level: %s", cfg.Logging.Level)
	}

	validFormats := map[string]bool{
		"json":    true,
		"console": true,
	}
	if !validFormats[strings.ToLower(cfg.Logging.Format)] {
		return fmt.Errorf("invalid logging format: %s", cfg.Logging.Format)
	}

	validVariants := map[string]bool{
		"info":    true,
		"warning": true,
		"error":   true,
		"success": true,
	}
	if cfg.UI.Banner.Enabled && !validVariants[strings.ToLower(cfg.UI.Banner.Variant)] {
		return fmt.Errorf("invalid banner variant: %s", cfg.UI.Banner.Variant)
	}

	switch cfg.WorkloadIdentity.PipelineSubject {
	case "", "name", "id":
	default:
		return fmt.Errorf("invalid workload_identity.pipeline_subject %q: use name or id", cfg.WorkloadIdentity.PipelineSubject)
	}

	if cfg.Server.TLS != nil {
		if cfg.Server.TLS.CertPath == "" || cfg.Server.TLS.KeyPath == "" {
			return fmt.Errorf("server.tls requires both cert_path and key_path")
		}
		if _, err := parseTLSMinVersion(cfg.Server.TLS.MinVersion); err != nil {
			return fmt.Errorf("server.tls: %w", err)
		}
	}
	clientTLS := []struct {
		name string
		cfg  *TLSConfig
	}{
		{"auth.okta.tls", providerTLS(cfg.Auth.Okta)},
		{"auth.generic_oidc.tls", providerTLS(cfg.Auth.GenericOIDC)},
		{"auth.gitlab.tls", providerTLS(cfg.Auth.GitLab)},
		{"auth.keycloak.tls", providerTLS(cfg.Auth.Keycloak)},
		{"auth.auth0.tls", providerTLS(cfg.Auth.Auth0)},
	}
	if cfg.Search.Elasticsearch != nil {
		clientTLS = append(clientTLS, struct {
			name string
			cfg  *TLSConfig
		}{"search.elasticsearch.tls", cfg.Search.Elasticsearch.TLS})
	}
	for _, entry := range clientTLS {
		if entry.cfg != nil {
			if _, err := parseTLSMinVersion(entry.cfg.MinVersion); err != nil {
				return fmt.Errorf("%s: %w", entry.name, err)
			}
		}
	}

	if cfg.Pipelines.MaxWorkers < 1 {
		return fmt.Errorf("invalid pipelines.max_workers: must be at least 1")
	}
	if cfg.Pipelines.SchedulerInterval < 1 {
		return fmt.Errorf("invalid pipelines.scheduler_interval: must be at least 1 second")
	}
	if cfg.Pipelines.LeaseExpiry < 1 {
		return fmt.Errorf("invalid pipelines.lease_expiry: must be at least 1 second")
	}
	if cfg.Pipelines.ClaimExpiry < 1 {
		return fmt.Errorf("invalid pipelines.claim_expiry: must be at least 1 second")
	}

	for i, entry := range cfg.Auth.DCR.AllowedRedirectHosts {
		normalised := strings.ToLower(strings.TrimSpace(entry))
		host := normalised
		if strings.Contains(normalised, ":") {
			h, port, err := net.SplitHostPort(normalised)
			if err != nil {
				return fmt.Errorf("invalid auth.dcr.allowed_redirect_hosts entry %q: entries must be a hostname or hostname:port", entry)
			}
			if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
				return fmt.Errorf("invalid auth.dcr.allowed_redirect_hosts entry %q: port must be between 1 and 65535", entry)
			}
			host = h
		}
		if !validRedirectHost(host) {
			return fmt.Errorf("invalid auth.dcr.allowed_redirect_hosts entry %q: entries must be a hostname or hostname:port", entry)
		}
		cfg.Auth.DCR.AllowedRedirectHosts[i] = normalised
	}

	return nil
}

// validRedirectHost rejects anything that cannot appear in a lowercased DNS hostname, so wildcards and typos fail at load rather than silently never matching.
func validRedirectHost(host string) bool {
	if host == "" {
		return false
	}
	for _, r := range host {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' {
			return false
		}
	}
	return true
}

func providerTLS(p *OAuthProviderConfig) *TLSConfig {
	if p == nil {
		return nil
	}
	return p.TLS
}
