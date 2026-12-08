// Package gcs discovers buckets from Google Cloud Storage.
package gcs

import (
	"context"
	"fmt"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/marmotdata/plugin-sdk"
)

// Config for the Google Cloud Storage plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	// Connection options
	ProjectID                string `json:"project_id" label:"Project ID" description:"Google Cloud project ID" validate:"required"`
	CredentialsFile          string `json:"credentials_file,omitempty" description:"Path to service account JSON file"`
	CredentialsJSON          string `json:"credentials_json,omitempty" description:"Service account JSON content" sensitive:"true"`
	WorkloadIdentityProvider string `json:"workload_identity_provider,omitempty" group:"Authentication" label:"Workload Identity Provider" description:"Workload Identity Federation provider to exchange the Marmot identity token at, projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>. Setting it federates: no key is needed; bind the pipeline's subject on the Google Cloud side"`
	ServiceAccount           string `json:"service_account,omitempty" group:"Authentication" label:"Then impersonate service account" description:"Optional. A service account to act as after signing in; empty acts as the federated principal directly"`
	Endpoint                 string `json:"endpoint,omitempty" group:"Advanced" description:"Custom endpoint URL (for fake-gcs-server or other emulators)"`
	DisableAuth              bool   `json:"disable_auth,omitempty" group:"Advanced" description:"Disable authentication (for local emulators)"`

	// Discovery options
	IncludeMetadata    bool `json:"include_metadata" group:"Discovery" description:"Include bucket metadata like labels" default:"true"`
	IncludeObjectCount bool `json:"include_object_count" group:"Discovery" description:"Count objects in each bucket (can be slow for large buckets)" default:"false"`
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "gcs",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Google Cloud Storage",
		Description:   "Discover buckets from Google Cloud Storage",
		Icon:          "gcs",
		Category:      "storage",
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignInAt("")},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GCSBucketFields{}, "Bucket",
				"GCSBucketFields defines metadata fields for GCS buckets"),
		},
	}
}

type Source struct {
	config *Config
	client *storage.Client

	// connectTimeout bounds the connection check before discovery. Zero means defaultConnectTimeout; tests shorten it.
	connectTimeout time.Duration
}

// parseConfig unmarshals the config and applies the defaults its tags document, since nothing reads those tags at runtime.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if _, ok := rawConfig["include_metadata"]; !ok {
		config.IncludeMetadata = true
	}
	return config, nil
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	if config.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required")
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	creds := config.gcpCredentials()
	if err := creds.Federate(rawConfig); err != nil {
		return nil, err
	}
	config.WorkloadIdentityProvider = creds.WorkloadIdentityProvider
	if config.WorkloadIdentityProvider != "" && config.DisableAuth {
		return nil, fmt.Errorf("workload_identity_provider excludes disable_auth")
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config

	// The storage client retries a refused connection for as long as the context allows, so discovery gets a deadline, long enough for object counts on large buckets.
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()

	client, err := s.createClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating GCS client: %w", err)
	}
	defer client.Close()
	s.client = client

	if err := s.checkConnection(ctx); err != nil {
		return nil, fmt.Errorf("connecting to Cloud Storage: %w", err)
	}

	buckets, err := s.discoverBuckets(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering buckets: %w", err)
	}

	var assets []pluginsdk.Asset

	for _, bucket := range buckets {
		asset, err := s.createBucketAsset(ctx, bucket)
		if err != nil {
			return nil, err
		}
		assets = append(assets, asset)
	}

	return &pluginsdk.DiscoveryResult{
		Assets: assets,
	}, nil
}

// defaultConnectTimeout bounds the connection check, so an unreachable endpoint fails the run in seconds rather than after the discovery deadline.
const defaultConnectTimeout = 30 * time.Second

// discoveryTimeout bounds a whole discovery.
const discoveryTimeout = time.Hour

// checkConnection reads one bucket under a short deadline before discovery starts.
func (s *Source) checkConnection(ctx context.Context) error {
	timeout := s.connectTimeout
	if timeout <= 0 {
		timeout = defaultConnectTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	it := s.client.Buckets(checkCtx, s.config.ProjectID)
	it.PageInfo().MaxSize = 1
	if _, err := it.Next(); err != nil && err != iterator.Done {
		return err
	}
	return nil
}

func (s *Source) createClient(ctx context.Context) (*storage.Client, error) {
	var opts []option.ClientOption

	if s.config.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.config.Endpoint))
	}

	switch {
	case s.config.DisableAuth:
		opts = append(opts, option.WithoutAuthentication())
	case s.config.WorkloadIdentityProvider != "":
		ts, err := s.config.gcpCredentials().TokenSource(ctx)
		if err != nil {
			return nil, fmt.Errorf("configuring workload identity federation: %w", err)
		}
		opts = append(opts, option.WithTokenSource(ts))
	case s.config.CredentialsJSON != "":
		opts = append(opts, option.WithCredentialsJSON([]byte(s.config.CredentialsJSON)))
	case s.config.CredentialsFile != "":
		opts = append(opts, option.WithCredentialsFile(s.config.CredentialsFile))
	}

	return storage.NewClient(ctx, opts...)
}

func (s *Source) discoverBuckets(ctx context.Context) ([]*storage.BucketAttrs, error) {
	var buckets []*storage.BucketAttrs

	it := s.client.Buckets(ctx, s.config.ProjectID)
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("iterating buckets: %w", err)
		}
		buckets = append(buckets, attrs)
	}

	return buckets, nil
}

func (s *Source) createBucketAsset(ctx context.Context, bucket *storage.BucketAttrs) (pluginsdk.Asset, error) {
	bucketName := bucket.Name

	metadata := make(map[string]interface{})
	metadata["bucket_name"] = bucketName
	metadata["location"] = bucket.Location
	metadata["location_type"] = bucket.LocationType
	metadata["storage_class"] = bucket.StorageClass
	metadata["created"] = bucket.Created.Format(time.RFC3339)

	if bucket.VersioningEnabled {
		metadata["versioning"] = "enabled"
	} else {
		metadata["versioning"] = "disabled"
	}

	if bucket.RequesterPays {
		metadata["requester_pays"] = true
	}

	if bucket.DefaultEventBasedHold {
		metadata["default_event_based_hold"] = true
	}

	if bucket.RetentionPolicy != nil {
		metadata["retention_period_seconds"] = bucket.RetentionPolicy.RetentionPeriod.Seconds()
	}

	if bucket.Encryption != nil && bucket.Encryption.DefaultKMSKeyName != "" {
		metadata["encryption"] = "customer-managed"
		metadata["kms_key"] = bucket.Encryption.DefaultKMSKeyName
	} else {
		metadata["encryption"] = "google-managed"
	}

	if bucket.Logging != nil && bucket.Logging.LogBucket != "" {
		metadata["logging_enabled"] = true
		metadata["log_bucket"] = bucket.Logging.LogBucket
	}

	if s.config.IncludeMetadata && len(bucket.Labels) > 0 {
		for key, value := range bucket.Labels {
			metadata["label_"+key] = value
		}
	}

	if len(bucket.Lifecycle.Rules) > 0 {
		metadata["lifecycle_rules_count"] = len(bucket.Lifecycle.Rules)
	}

	if s.config.IncludeObjectCount {
		// A failed count fails the run rather than writing the bucket without it.
		count, err := s.countObjects(ctx, bucketName)
		if err != nil {
			return pluginsdk.Asset{}, fmt.Errorf("counting objects in bucket %s: %w", bucketName, err)
		}
		metadata["object_count"] = count
	}

	mrnValue := s.bucketMRN(bucketName)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &bucketName,
		MRN:       &mrnValue,
		Type:      "Bucket",
		Providers: []string{"GCS"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "GCS",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}, nil
}

func (s *Source) countObjects(ctx context.Context, bucketName string) (int64, error) {
	var count int64

	it := s.client.Bucket(bucketName).Objects(ctx, nil)
	for {
		_, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return 0, err
		}
		count++
	}

	return count, nil
}

// gcpCredentials is the plugin's flat credential fields in the SDK's
// shape, which knows how to federate.
func (c *Config) gcpCredentials() *pluginsdk.GCPCredentials {
	return &pluginsdk.GCPCredentials{
		CredentialsJSON:          c.CredentialsJSON,
		CredentialsFile:          c.CredentialsFile,
		WorkloadIdentityProvider: c.WorkloadIdentityProvider,
		ServiceAccount:           c.ServiceAccount,
	}
}

// bucketMRN is the single place a GCS bucket MRN is built. The account is the zone, so the path is the bucket name alone.
func (s *Source) bucketMRN(name string) string {
	return s.config.AssetMRN("Bucket", "GCS", name)
}
