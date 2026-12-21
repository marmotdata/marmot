package datacontract

import (
	"encoding/json"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// ContractFields is the metadata of a DataContract asset.
type ContractFields struct {
	ContractID          string            `json:"contract_id,omitempty" metadata:"contract_id" description:"The contract's id, unique across contracts"`
	Version             string            `json:"version,omitempty" metadata:"version" description:"The contract's own version"`
	Status              string            `json:"status,omitempty" metadata:"status" description:"The contract's status, such as proposed, active, deprecated or retired"`
	APIVersion          string            `json:"api_version,omitempty" metadata:"api_version" description:"The Open Data Contract Standard version the file follows"`
	Domain              string            `json:"domain,omitempty" metadata:"domain" description:"The data domain the contract belongs to"`
	Tenant              string            `json:"tenant,omitempty" metadata:"tenant" description:"The organisation or business unit the data belongs to"`
	DataProduct         string            `json:"data_product,omitempty" metadata:"data_product" description:"The data product the contract names, a field ODCS deprecated in v3.1.0"`
	Team                string            `json:"team,omitempty" metadata:"team" description:"The team that owns the contract"`
	Owners              []string          `json:"owners,omitempty" metadata:"owners" description:"Who owns the data: the team, or when the contract names no team, its members with an owner role, or all of them"`
	TeamMembers         []string          `json:"team_members,omitempty" metadata:"team_members" description:"Each team member by name or username, with their role"`
	SLA                 map[string]string `json:"sla,omitempty" metadata:"sla" description:"The contract's service level properties, such as latency, frequency or retention, each with its value and unit"`
	QualityRules        []string          `json:"quality_rules,omitempty" metadata:"quality_rules" description:"Each data quality rule, with the object or property it checks"`
	Servers             []string          `json:"servers,omitempty" metadata:"servers" description:"Each server the contract's data lives on, with its environment and type"`
	Datasets            []string          `json:"datasets,omitempty" metadata:"datasets" description:"Each dataset the contract governs, by its qualified name and the server it is on"`
	UncatalogedDatasets []string          `json:"uncataloged_datasets,omitempty" metadata:"uncataloged_datasets" description:"Datasets of the contract that cannot be named in Marmot, each with the reason, such as a server type Marmot has no plugin for"`
	Support             []string          `json:"support,omitempty" metadata:"support" description:"The contract's support channels, each with its URL"`
	Usage               string            `json:"usage,omitempty" metadata:"usage" description:"How the data is meant to be used"`
	Limitations         string            `json:"limitations,omitempty" metadata:"limitations" description:"Technical, compliance or legal limits on using the data"`
	File                string            `json:"file,omitempty" metadata:"file" description:"The contract file, relative to the configured path"`
}

// DatasetFields is the metadata a contract adds to each dataset it governs, alongside what the dataset's own plugin records.
type DatasetFields struct {
	Owners       []string          `json:"owners,omitempty" metadata:"owners" description:"Who owns the data, from the contract's team"`
	Domain       string            `json:"domain,omitempty" metadata:"domain" description:"The data domain of the contract"`
	Contract     string            `json:"data_contract,omitempty" metadata:"data_contract" description:"The id of the contract that governs the dataset"`
	Version      string            `json:"data_contract_version,omitempty" metadata:"data_contract_version" description:"The version of that contract"`
	Status       string            `json:"data_contract_status,omitempty" metadata:"data_contract_status" description:"The status of that contract, such as active or deprecated"`
	SLA          map[string]string `json:"data_contract_sla,omitempty" metadata:"data_contract_sla" description:"The contract's service level properties, each with its value and unit"`
	QualityRules []string          `json:"data_contract_quality,omitempty" metadata:"data_contract_quality" description:"The contract's data quality rules for this dataset and its columns"`
	BusinessName string            `json:"business_name,omitempty" metadata:"business_name" description:"The dataset's business name in the contract"`
	Granularity  string            `json:"data_granularity,omitempty" metadata:"data_granularity" description:"What one row or record of the dataset stands for, from the contract"`
	ContractFile string            `json:"data_contract_file,omitempty" metadata:"data_contract_file" description:"The contract file, relative to the configured path"`
}

// ProductFields is the metadata of a DataProduct asset.
type ProductFields struct {
	ProductID   string   `json:"product_id,omitempty" metadata:"product_id" description:"The data product's id, unique across products"`
	Version     string   `json:"version,omitempty" metadata:"version" description:"The data product's version"`
	Status      string   `json:"status,omitempty" metadata:"status" description:"The data product's status, such as draft, active or retired"`
	APIVersion  string   `json:"api_version,omitempty" metadata:"api_version" description:"The Open Data Product Standard version the file follows"`
	Domain      string   `json:"domain,omitempty" metadata:"domain" description:"The business domain of the data product"`
	ProductType string   `json:"product_type,omitempty" metadata:"product_type" description:"The data product's architectural type, such as sourceAligned, aggregate or consumerAligned"`
	Tenant      string   `json:"tenant,omitempty" metadata:"tenant" description:"The organisation the data product belongs to"`
	Team        string   `json:"team,omitempty" metadata:"team" description:"The team that owns the data product"`
	Owners      []string `json:"owners,omitempty" metadata:"owners" description:"Who owns the data product: the team, or when the file names no team, its members with an owner role, or all of them"`
	TeamMembers []string `json:"team_members,omitempty" metadata:"team_members" description:"Each team member by name or username, with their role"`
	InputPorts  []string `json:"input_ports,omitempty" metadata:"input_ports" description:"Each input port, with its version and the id of the contract it reads through"`
	OutputPorts []string `json:"output_ports,omitempty" metadata:"output_ports" description:"Each output port, with its version and the id of the contract it serves"`
	Support     []string `json:"support,omitempty" metadata:"support" description:"The data product's support channels, each with its URL"`
	Usage       string   `json:"usage,omitempty" metadata:"usage" description:"How the data is meant to be used"`
	Limitations string   `json:"limitations,omitempty" metadata:"limitations" description:"Technical, compliance or legal limits on using the data"`
	File        string   `json:"file,omitempty" metadata:"file" description:"The data product file, relative to the configured path"`
}

// column is a schema column with the contract's own annotations.
type column struct {
	pluginsdk.Column
	BusinessName   string `json:"business_name,omitempty"`
	LogicalType    string `json:"logical_type,omitempty"`
	Classification string `json:"classification,omitempty"`
	Critical       bool   `json:"critical_data_element,omitempty"`
	Unique         bool   `json:"is_unique,omitempty"`
}

// toMetadata turns a fields struct into asset metadata, leaving out empty fields.
func toMetadata(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}
