// Package azureblob discovers containers from Azure Blob Storage
// accounts.
package azureblob

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/service"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "azureblob",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Azure Blob Storage",
		Description:   "Discover containers from Azure Blob Storage accounts",
		Icon:          "azureblob",
		Category:      "storage",
		Status:        "experimental",
		Features:      []string{"Assets"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.AzureIdentitySignInAt("")},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(AzureBlobContainerFields{}, "Container",
				"AzureBlobContainerFields defines metadata fields for Azure Blob containers"),
		},
	}
}

// accountPattern is what a storage account may be called. A geo-redundant account's second copy is reached under its name with -secondary.
var accountPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,63}$`)

// Config for Azure Blob Storage plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	// Connection options (choose one)
	ConnectionString string `json:"connection_string,omitempty" description:"Azure Storage connection string" sensitive:"true"`
	AccountName      string `json:"account_name,omitempty" description:"Azure Storage account name"`
	AccountKey       string `json:"account_key,omitempty" description:"Azure Storage account key" sensitive:"true"`
	TenantID         string `json:"tenant_id,omitempty" group:"Authentication" label:"Tenant ID" description:"Entra tenant of the identity the Marmot identity token is exchanged for. Set with client_id and account_name to federate: no key is needed; grant the identity Storage Blob Data Reader on the account"`
	ClientID         string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"Application (client) ID of the app registration or user-assigned managed identity whose federated credential trusts the Marmot issuer"`
	Endpoint         string `json:"endpoint,omitempty" group:"Advanced" description:"Custom endpoint URL (for Azurite or other emulators)"`

	// Discovery options
	IncludeMetadata  bool `json:"include_metadata" group:"Discovery" description:"Include container metadata" default:"true"`
	IncludeBlobCount bool `json:"include_blob_count" group:"Discovery" description:"Count blobs in each container (can be slow for large containers)" default:"false"`
}

// Example configuration for the plugin
var _ = `
connection_string: "${AZURE_STORAGE_CONNECTION_STRING}"
include_metadata: true
include_blob_count: false
filter:
  include:
    - "^data-.*"
  exclude:
    - ".*-temp$"
tags:
  - "azure"
  - "storage"
`

type Source struct {
	config *Config
	client *azblob.Client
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

	creds := config.azureCredentials()
	if err := creds.Federate(rawConfig); err != nil {
		return nil, err
	}
	switch {
	case config.ConnectionString != "" && creds.Federated():
		return nil, fmt.Errorf("connection_string excludes tenant_id and client_id")
	case config.ConnectionString == "" && config.AccountName == "":
		return nil, fmt.Errorf("either connection_string or account_name must be provided")
	case creds.Federated() && config.AccountKey != "":
		return nil, fmt.Errorf("tenant_id and client_id exclude account_key; a federated pipeline needs no key")
	case config.ConnectionString == "" && config.AccountKey == "" && !creds.Federated():
		return nil, fmt.Errorf("account_key is required when using account_name, unless tenant_id and client_id federate")
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.ConnectionString == "" {
		if _, err := config.endpoint(); err != nil {
			return nil, err
		}
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(pluginConfig)
	if err != nil {
		return nil, err
	}
	s.config = config

	client, err := s.createClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating Azure Blob client: %w", err)
	}
	s.client = client

	containers, err := s.discoverContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering containers: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	for _, containerItem := range containers {
		containerName := *containerItem.Name

		asset, err := s.createContainerAsset(ctx, containerItem)
		if err != nil {
			log.Warn().Err(err).Str("container", containerName).Msg("Failed to create asset for container")
			continue
		}
		assets = append(assets, asset)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
	}, nil
}

// endpoint is the address of the storage account, which only an endpoint setting can place elsewhere than at Azure.
func (c *Config) endpoint() (string, error) {
	if c.Endpoint != "" {
		return c.Endpoint, nil
	}
	if !accountPattern.MatchString(c.AccountName) {
		return "", errors.New("account_name must be the storage account's name, the first part of https://<account>.blob.core.windows.net")
	}
	return "https://" + c.AccountName + ".blob.core.windows.net/", nil
}

func (s *Source) createClient(ctx context.Context) (*azblob.Client, error) {
	if s.config.ConnectionString != "" {
		return azblob.NewClientFromConnectionString(s.config.ConnectionString, nil)
	}

	endpoint, err := s.config.endpoint()
	if err != nil {
		return nil, err
	}

	if creds := s.config.azureCredentials(); creds.Federated() {
		cred, err := creds.Credential(ctx)
		if err != nil {
			return nil, err
		}
		return azblob.NewClient(endpoint, cred, nil)
	}

	cred, err := azblob.NewSharedKeyCredential(s.config.AccountName, s.config.AccountKey)
	if err != nil {
		return nil, fmt.Errorf("creating shared key credential: %w", err)
	}

	return azblob.NewClientWithSharedKeyCredential(endpoint, cred, nil)
}

func (s *Source) discoverContainers(ctx context.Context) ([]*service.ContainerItem, error) {
	var containers []*service.ContainerItem

	pager := s.client.NewListContainersPager(&azblob.ListContainersOptions{
		Include: azblob.ListContainersInclude{
			Metadata: s.config.IncludeMetadata,
		},
	})

	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing containers: %w", withoutQuery(err))
		}
		containers = append(containers, page.ContainerItems...)
	}

	return containers, nil
}

func (s *Source) createContainerAsset(ctx context.Context, containerItem *service.ContainerItem) (pluginsdk.Asset, error) {
	containerName := *containerItem.Name

	metadata := make(map[string]interface{})
	metadata["container_name"] = containerName

	if containerItem.Properties != nil {
		props := containerItem.Properties

		if props.LastModified != nil {
			metadata["last_modified"] = props.LastModified.Format(time.RFC3339)
		}

		if props.ETag != nil {
			metadata["etag"] = string(*props.ETag)
		}

		if props.LeaseStatus != nil {
			metadata["lease_status"] = string(*props.LeaseStatus)
		}

		if props.LeaseState != nil {
			metadata["lease_state"] = string(*props.LeaseState)
		}

		if props.HasImmutabilityPolicy != nil {
			metadata["has_immutability_policy"] = *props.HasImmutabilityPolicy
		}

		if props.HasLegalHold != nil {
			metadata["has_legal_hold"] = *props.HasLegalHold
		}

		if props.PublicAccess != nil {
			metadata["public_access"] = string(*props.PublicAccess)
		} else {
			metadata["public_access"] = "none"
		}
	}

	if s.config.IncludeMetadata && containerItem.Metadata != nil {
		for key, value := range containerItem.Metadata {
			if value != nil {
				metadata["custom_"+key] = *value
			}
		}
	}

	if s.config.IncludeBlobCount {
		count, err := s.countBlobs(ctx, containerName)
		if err != nil {
			log.Warn().Err(err).Str("container", containerName).Msg("Failed to count blobs")
		} else {
			metadata["blob_count"] = count
		}
	}

	mrnValue := s.containerMRN(containerName)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &containerName,
		MRN:       &mrnValue,
		Type:      "Container",
		Providers: []string{"AzureBlob"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "AzureBlob",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}, nil
}

func (s *Source) countBlobs(ctx context.Context, containerName string) (int64, error) {
	containerClient := s.client.ServiceClient().NewContainerClient(containerName)

	var count int64
	pager := containerClient.NewListBlobsFlatPager(nil)

	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return 0, withoutQuery(err)
		}
		count += int64(len(page.Segment.BlobItems))
	}

	return count, nil
}

// azureCredentials is the plugin's flat identity fields in the SDK's
// shape, which knows how to federate.
func (c *Config) azureCredentials() *pluginsdk.AzureCredentials {
	return &pluginsdk.AzureCredentials{TenantID: c.TenantID, ClientID: c.ClientID}
}

// containerMRN is the single place a AzureBlob container MRN is built. The account is the zone, so the path is the container name alone.
func (s *Source) containerMRN(name string) string {
	return s.config.AssetMRN("Container", "AzureBlob", name)
}

// withoutQuery takes the query from the address in a failed request's error, since a shared access signature is part of it.
func withoutQuery(err error) error {
	if failed, ok := errors.AsType[*url.Error](err); ok {
		failed.URL, _, _ = strings.Cut(failed.URL, "?")
	}
	return err
}
