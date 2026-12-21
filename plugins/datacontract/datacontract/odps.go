package datacontract

import (
	"encoding/json"
	"strings"
)

// product is the part of an Open Data Product Standard v1 document the plugin reads. Field names follow the published schema.
type product struct {
	APIVersion  string          `json:"apiVersion"`
	Kind        string          `json:"kind"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Status      string          `json:"status"`
	Domain      string          `json:"domain"`
	Type        string          `json:"type"`
	Tenant      string          `json:"tenant"`
	Description *description    `json:"description"`
	Tags        []string        `json:"tags"`
	InputPorts  []port          `json:"inputPorts"`
	OutputPorts []port          `json:"outputPorts"`
	Support     []supportItem   `json:"support"`
	Team        json.RawMessage `json:"team"`
}

type port struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	ContractID string `json:"contractId"`
}

// label is a port by name and version, with the contract it goes through.
func (p port) label() string {
	out := strings.TrimSpace(p.Name)
	if p.Version != "" {
		out += " " + p.Version
	}
	if p.ContractID != "" {
		out += " (contract " + p.ContractID + ")"
	}
	return out
}
