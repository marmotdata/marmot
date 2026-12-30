// Package openapi discovers services and endpoints from OpenAPI v3
// specifications.
package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/pb33f/libopenapi"
	"github.com/pb33f/libopenapi/datamodel"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "openapi",
		MarmotVersion: ">=0.17.0",
		Name:          "OpenAPI",
		Description:   "Discover OpenAPI v3 specifications",
		Icon:          "openapi",
		Category:      "api",
		Status:        "experimental",
		Features:      []string{"Assets"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OpenAPIFields{}, "OpenAPI",
				"OpenAPI-specific metadata fields"),
		},
	}
}

type Source struct {
	config *Config
}

// Config for OpenAPI plugin
type Config struct {
	pluginsdk.BaseConfig         `json:",inline"`
	*filesource.FileSourceConfig `json:",inline"`
	SpecPath                     string `json:"spec_path" description:"Path to the directory containing the OpenAPI specifications (local path, s3://bucket/prefix or git::url)" validate:"required"`
}

const (
	typeEndpoint    = "Endpoint"
	typeService     = "Service"
	openapiProvider = "OpenAPI"
)

// Example configuration for the plugin
var _ = `
spec_path: "/app/openapi-specs"
tags:
  - "openapi"
  - "specifications"
`

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if filesource.DetectSourceType(config.SpecPath) == "local" && (config.FileSourceConfig == nil || config.FileSourceConfig.SourceType == "" || config.FileSourceConfig.SourceType == "local") {
		if _, err := os.Stat(config.SpecPath); os.IsNotExist(err) {
			return nil, fmt.Errorf("spec path does not exist: %s", config.SpecPath)
		}
	}

	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](pluginConfig)
	if err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	s.config = config

	localPath, cleanup, err := filesource.ResolveFilePath(ctx, config.FileSourceConfig, config.SpecPath)
	if err != nil {
		return nil, fmt.Errorf("resolving file path: %w", err)
	}
	defer cleanup()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	seenAssets := make(map[string]bool)

	err = filepath.Walk(localPath, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}

		if !isJSON(path) && !isYAML(path) {
			return nil
		}

		data, err := os.ReadFile(path) //nolint:gosec // G122: path is from filepath.Walk on operator-provided spec_path
		if err != nil {
			log.Warn().Err(err).Str("path", path).Msg("Failed to read OpenAPI file")
			return nil
		}

		docConfig := datamodel.NewDocumentConfiguration()
		docConfig.IgnoreArrayCircularReferences = true
		docConfig.IgnorePolymorphicCircularReferences = true
		doc, err := libopenapi.NewDocumentWithConfiguration(data, docConfig)
		if err != nil {
			log.Warn().Err(err).Str("path", path).Msg("Failed to parse OpenAPI file")
			return nil
		}

		openapiVersion := doc.GetSpecInfo().VersionNumeric
		if openapiVersion < 3 {
			log.Warn().Str("path", path).Msg(fmt.Sprintf("Unsupported OpenAPI version %f found", openapiVersion))
			return nil
		}

		spec, parseErrors := doc.BuildV3Model()
		if parseErrors != nil {
			log.Warn().Err(err).Str("path", path).Msg("Failed to build OpenAPI v3 model")
			return nil
		}

		serviceAsset := s.createServiceAsset(spec, config)
		addUniqueAsset(&assets, serviceAsset, seenAssets)

		endpointAssets := s.createEndpointAssets(spec, config)
		for _, asset := range endpointAssets {
			addUniqueAsset(&assets, asset, seenAssets)
		}

		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("walking spec path: %w", err)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
	}, nil
}

func (s *Source) createServiceAsset(spec *libopenapi.DocumentModel[v3.Document], config *Config) pluginsdk.Asset {
	serviceName := spec.Model.Info.Title
	description := spec.Model.Info.Description

	mrnValue := s.serviceMRN(spec)
	openapiVersion := spec.Model.Version

	var servers []string
	if spec.Model.Servers != nil {
		for _, server := range spec.Model.Servers {
			if address := cleanAddress(server.URL, true); address != "" {
				servers = append(servers, address)
			}
		}
	}

	numEndpoints := 0
	numDeprecatedEndpoints := 0
	for _, item := range spec.Model.Paths.PathItems.FromOldest() {
		for _, op := range item.GetOperations().FromOldest() {
			if op.Deprecated != nil && *op.Deprecated {
				numDeprecatedEndpoints++
			}
		}
		numEndpoints += item.GetOperations().Len()
	}

	serviceFields := OpenAPIFields{
		Description:            description,
		NumDeprecatedEndpoints: numDeprecatedEndpoints,
		NumEndpoints:           numEndpoints,
		OpenAPIVersion:         openapiVersion,
		Servers:                servers,
		ServiceName:            serviceName,
		ServiceVersion:         spec.Model.Info.Version,
		TermsOfService:         spec.Model.Info.TermsOfService,
	}
	if spec.Model.Info.Contact != nil {
		serviceFields.ContactEmail = spec.Model.Info.Contact.Email
		serviceFields.ContactName = spec.Model.Info.Contact.Name
		serviceFields.ContactURL = spec.Model.Info.Contact.URL
	}
	if spec.Model.Info.License != nil {
		serviceFields.LicenseIdentifier = spec.Model.Info.License.Identifier
		serviceFields.LicenseName = spec.Model.Info.License.Name
		serviceFields.LicenseURL = spec.Model.Info.License.URL
	}
	if spec.Model.ExternalDocs != nil {
		serviceFields.ExternalDocs = spec.Model.ExternalDocs.URL
	}
	metadata := pluginsdk.MapToMetadata(serviceFields)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	externalLinks := []pluginsdk.AssetExternalLink{}
	if spec.Model.ExternalDocs != nil {
		name := spec.Model.ExternalDocs.Description
		if len(name) == 0 {
			name = spec.Model.ExternalDocs.URL
		}
		externalLinks = append(externalLinks, pluginsdk.AssetExternalLink{
			Name: name,
			URL:  spec.Model.ExternalDocs.URL,
		})
	}

	return pluginsdk.Asset{
		Name:          &serviceName,
		MRN:           &mrnValue,
		Type:          typeService,
		Providers:     []string{openapiProvider},
		Description:   written(description),
		Metadata:      metadata,
		Tags:          processedTags,
		Sources:       []pluginsdk.AssetSource{},
		ExternalLinks: externalLinks,
	}
}

func (s *Source) createEndpointAssets(spec *libopenapi.DocumentModel[v3.Document], config *Config) []pluginsdk.Asset {
	assets := []pluginsdk.Asset{}
	parentMrn := s.serviceMRN(spec)
	serviceName := spec.Model.Info.Title

	for path, item := range spec.Model.Paths.PathItems.FromOldest() {
		for httpMethod, op := range item.GetOperations().FromOldest() {
			pathWithMethod := fmt.Sprintf("%s %s", strings.ToUpper(httpMethod), path)
			// The provider is the literal "openapi", the same word serviceMRN uses for the Service asset these endpoints hang off. The spec title is operator-supplied prose, so mrn.Asset sanitises it and a slash in the path cannot make the MRN unparseable.
			mrnValue := s.endpointMRN(serviceName, pathWithMethod)
			description := op.Summary
			if len(description) == 0 {
				description = op.Description
			}

			statusCodes := []string{}
			for code := range op.Responses.Codes.FromOldest() {
				statusCodes = append(statusCodes, code)
			}

			endpointField := EndpointField{
				Description: op.Description,
				HTTPMethod:  strings.ToUpper(httpMethod),
				OperationID: op.OperationId,
				Path:        path,
				StatusCodes: statusCodes,
				Summary:     op.Summary,
			}
			if op.Deprecated != nil {
				endpointField.Deprecated = *op.Deprecated
			}
			if len(endpointField.Summary) == 0 {
				endpointField.Summary = item.Summary
			}
			if len(endpointField.Description) == 0 {
				endpointField.Description = item.Description
			}
			metadata := pluginsdk.MapToMetadata(endpointField)
			processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)
			processedTags = append(processedTags, serviceName)
			processedTags = append(processedTags, op.Tags...)
			if op.Deprecated != nil && *op.Deprecated {
				processedTags = append(processedTags, "deprecated")
			}

			externalLinks := []pluginsdk.AssetExternalLink{}
			if op.ExternalDocs != nil {
				name := op.ExternalDocs.Description
				if len(name) == 0 {
					name = op.ExternalDocs.URL
				}
				externalLinks = append(externalLinks, pluginsdk.AssetExternalLink{
					Name: name,
					URL:  op.ExternalDocs.URL,
				})
			}

			schema := make(map[string]string)
			for code, response := range op.Responses.Codes.FromOldest() {
				for content, mediaType := range response.Content.FromOldest() {
					jsonSchema, err := NewJsonSchemaFromOpenAPISchema(mediaType.Schema)
					if err != nil {
						log.Warn().Err(err).Msg("Failed to convert OpenAPI schema to json schema")
						continue
					}
					jsonStr, err := json.Marshal(jsonSchema)
					if err != nil {
						log.Warn().Err(err).Msg("Failed to marshal json schema")
						continue
					}
					schema[code+":"+content] = string(jsonStr)
				}
			}

			asset := pluginsdk.Asset{
				Name:          &pathWithMethod,
				MRN:           &mrnValue,
				ParentMRN:     &parentMrn,
				Type:          typeEndpoint,
				Providers:     []string{openapiProvider},
				Description:   written(description),
				Metadata:      metadata,
				Tags:          processedTags,
				Sources:       []pluginsdk.AssetSource{},
				ExternalLinks: externalLinks,
				Schema:        schema,
			}
			assets = append(assets, asset)
		}
	}

	return assets
}

func addUniqueAsset(assets *[]pluginsdk.Asset, newAsset pluginsdk.Asset, seen map[string]bool) {
	if newAsset.MRN == nil {
		log.Warn().Str("type", newAsset.Type).Msg("Asset has no MRN, skipping")
		return
	}

	if _, exists := seen[*newAsset.MRN]; exists {
		log.Warn().Str("mrn", *newAsset.MRN).Msg("Asset already exists, skipping")
		return
	}

	*assets = append(*assets, newAsset)
	seen[*newAsset.MRN] = true
	log.Info().
		Str("mrn", *newAsset.MRN).
		Str("type", newAsset.Type).
		Str("service", newAsset.Providers[0]).
		Msg("Added new asset")
}

func (s *Source) serviceMRN(spec *libopenapi.DocumentModel[v3.Document]) string {
	return s.config.AssetMRN(typeService, openapiProvider, spec.Model.Info.Title)
}

// endpointMRN qualifies an endpoint by its service, so the same operation in two services gets two MRNs.
func (s *Source) endpointMRN(serviceName, endpoint string) string {
	return s.config.AssetMRN(typeEndpoint, openapiProvider, serviceName, endpoint)
}

func isJSON(path string) bool {
	ext := filepath.Ext(path)
	return ext == ".json"
}

func isYAML(path string) bool {
	ext := filepath.Ext(path)
	return ext == ".yaml" || ext == ".yml"
}

// written returns the description someone wrote in the source, and nil when there is none.
func written(description string) *string {
	if strings.TrimSpace(description) == "" {
		return nil
	}
	return &description
}
