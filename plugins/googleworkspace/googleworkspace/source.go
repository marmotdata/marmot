// Package googleworkspace catalogues the directory of a Google Workspace account, the org structure behind ownership: groups, named by the email address an identity provider sends for them at sign-in, with nested groups as lineage; organisational units as a tree; and shared drives with the groups that have access to each. Users are never catalogued as assets, and members are recorded only when asked for, by display name and work email. Its tools list and change the members of groups a runner allows, and its trigger reports people added to watched groups.
package googleworkspace

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
)

const (
	provider     = "GoogleWorkspace"
	groupType    = "Group"
	orgUnitType  = "OrgUnit"
	driveType    = "SharedDrive"
	folderType   = "Folder"
	methodKey    = "key"
	defaultCust  = "my_customer"
	adminConsole = "https://admin.google.com/ac"

	defaultMaxMembers = 200
	maxMaxMembers     = 2000
)

var (
	// emailPattern is a plain email address: what Google uses as a group's and a user's key.
	emailPattern = regexp.MustCompile(`^[A-Za-z0-9._%+'-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)
	// customerPattern is my_customer or a Google Workspace customer ID such as C01abc23d.
	customerPattern = regexp.MustCompile(`^(my_customer|C[A-Za-z0-9]{4,20})$`)
	// idPattern is the shape of a Google group, org unit, drive or folder ID: one path segment of letters, digits, - and _.
	idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// Config for the Google Workspace plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`
	pluginsdk.GCPConfig  `json:",inline" group:"Authentication"`
	pluginsdk.Federation `json:",inline"`

	AdminEmail string `json:"admin_email" label:"Admin to act as" description:"Email of a Google Workspace admin the service account acts as through domain-wide delegation, such as it-admin@example.com. The admin's role bounds what the plugin can read and change." validate:"required"`
	Customer   string `json:"customer,omitempty" group:"Advanced" label:"Customer ID" description:"Google Workspace customer ID to read, such as C01abc23d. Defaults to my_customer, the account the admin belongs to." default:"my_customer"`

	IncludeOrgUnits     bool `json:"include_org_units" group:"Discovery" label:"Organisational units" description:"Catalog organisational units as a tree, each containing the units under it." default:"true"`
	IncludeSharedDrives bool `json:"include_shared_drives" group:"Discovery" label:"Shared drives" description:"Catalog shared drives, with lineage from each catalogued group that has access to one. File contents are never read." default:"true"`
	IncludeDriveFolders bool `json:"include_drive_folders" group:"Discovery" label:"Top-level folders" description:"Also catalog the folders at the top of each shared drive the admin is a member of. Off by default." default:"false"`
	IncludeMembers      bool `json:"include_members" group:"Discovery" label:"Members" description:"Record each group's member users by display name and work email. Off by default." default:"false"`
	MaxMembers          int  `json:"max_members,omitempty" group:"Discovery" label:"Most members per group" description:"Most members recorded for one group; a larger group is marked as cut short." default:"200" validate:"omitempty,min=1,max=2000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Groups tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
admin_email: "it-admin@example.com"
credentials:
  credentials_file: "/etc/marmot/workspace-service-account.json"
include_members: false
tags:
  - "google-workspace"
`

// signIn is Marmot's identity for Google Cloud, plus what keyless domain-wide delegation needs: a service account the federated principal may sign as, authorised in the Admin console.
func signIn() pluginsdk.SignInMethod {
	m := pluginsdk.GCPIdentitySignIn()
	m.Required = append(m.Required, "credentials.service_account")
	m.Federation.Trust = append(m.Federation.Trust,
		pluginsdk.TrustStep{
			Title: "Let this pipeline sign as the service account", Language: "sh",
			Code: "gcloud iam service-accounts add-iam-policy-binding <service-account-email> \\\n" +
				"  --role=roles/iam.serviceAccountTokenCreator \\\n" +
				"  --member=principal://iam.googleapis.com/projects/<project-number>/locations/global/workloadIdentityPools/<pool>/subject/{{subject}}",
		},
		pluginsdk.TrustStep{
			Title: "Authorise the service account in the Admin console",
			Text:  "Under Security > Access and data control > API controls > Domain-wide delegation, add the service account's client ID with the scopes the pipeline uses.",
		},
	)
	return m
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "googleworkspace",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Google Workspace",
		Description:   "Discover groups, organisational units and shared drives from Google Workspace, with nested groups and the groups that can open each shared drive as lineage",
		Icon:          "googleworkspace",
		Category:      "identity",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn: []pluginsdk.SignInMethod{
			{
				ID: methodKey, Label: "Service account key", Description: "Paste a service account key with domain-wide delegation.",
				Fields: []string{"credentials.credentials_json", "credentials.credentials_file"},
			},
			signIn(),
		},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "Google group metadata fields. Members are recorded only when include_members is on, by display name and work email"),
			pluginsdk.AssetSchemaOf(OrgUnitFields{}, orgUnitType, "Organisational unit metadata fields"),
			pluginsdk.AssetSchemaOf(DriveFields{}, driveType, "Shared drive metadata fields. Only group access is recorded; file contents and individual people's access are never read"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Metadata of a folder at the top of a shared drive"),
		},
	}
}

// Source implements the Google Workspace plugin.
type Source struct {
	// endpoint replaces the Google API root for every service. Only tests set it, to reach a fake.
	endpoint string
	// tokens replaces the configured credentials. Only tests set it.
	tokens oauth2.TokenSource
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Google. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for key, field := range map[string]*bool{
		"include_org_units":     &config.IncludeOrgUnits,
		"include_shared_drives": &config.IncludeSharedDrives,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.Customer == "" {
		config.Customer = defaultCust
	}
	if config.MaxMembers == 0 {
		config.MaxMembers = defaultMaxMembers
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	config.AdminEmail = strings.TrimSpace(config.AdminEmail)
	if !emailPattern.MatchString(config.AdminEmail) {
		return nil, fmt.Errorf("admin_email %q is not an email address", config.AdminEmail)
	}
	if !customerPattern.MatchString(config.Customer) {
		return nil, fmt.Errorf("customer %q is not my_customer or a Google Workspace customer ID", config.Customer)
	}
	if config.MaxMembers > maxMaxMembers {
		return nil, fmt.Errorf("max_members must be at most %d", maxMaxMembers)
	}
	if err := config.GCPConfig.Federate(rawConfig); err != nil {
		return nil, err
	}
	creds := &config.Credentials
	switch {
	case creds.Federated():
		if creds.ServiceAccount == "" {
			return nil, errors.New("credentials.service_account is needed with workload_identity_provider: the plugin signs as that service account to act as the admin")
		}
		if !emailPattern.MatchString(creds.ServiceAccount) {
			return nil, fmt.Errorf("credentials.service_account %q is not a service account email", creds.ServiceAccount)
		}
	case creds.CredentialsJSON == "" && creds.CredentialsFile == "":
		return nil, errors.New("no Google credentials: set credentials.credentials_json or credentials.credentials_file, or credentials.workload_identity_provider with credentials.service_account")
	case creds.CredentialsJSON != "" && creds.CredentialsFile != "":
		return nil, errors.New("set either credentials.credentials_json or credentials.credentials_file, not both")
	}
	if err := config.Tools.normalise(); err != nil {
		return nil, err
	}
	return config, nil
}

// Validate validates the plugin configuration without calling Google.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
