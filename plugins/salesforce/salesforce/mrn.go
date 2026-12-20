package salesforce

import (
	"strings"
)

// The MRN forms the plugin gives what it catalogues live here, so they can be realigned in one place. An object is a Table named by its API name, which Salesforce keeps unique within an org; the org itself is the pipeline's zone. Knowledge articles, reports and dashboards are named by their 18-character IDs, which stay unique when the MRN lowers their case. No other Marmot plugin names Salesforce objects today: the ingestion plugins (Fivetran, Airbyte, Hightouch) do not map SaaS sources to MRNs, so there is no other form to align with.

func (c *Config) objectMRN(name string) string {
	return c.AssetMRN(objectType, provider, name)
}

func (c *Config) articleMRN(articleID string) string {
	return c.AssetMRN(documentType, provider, articleID)
}

func (c *Config) reportMRN(id string) string {
	return c.AssetMRN(reportType, provider, id)
}

func (c *Config) dashboardMRN(id string) string {
	return c.AssetMRN(dashboardType, provider, id)
}

// standardReportTypes maps the API names of the standard report types whose base object is plain from the name to that object.
var standardReportTypes = map[string]string{
	"AccountList":  "Account",
	"ContactList":  "Contact",
	"LeadList":     "Lead",
	"Opportunity":  "Opportunity",
	"CaseList":     "Case",
	"CampaignList": "Campaign",
}

// reportTypeObjects returns the objects a report type reads, as far as its API name says: a standard type from the table above, CustomEntity$Invoice__c for a custom object and CustomEntityCustomEntity$Parent__c$Child__c for a custom object with its children. A custom report type's name does not say its objects, so it returns none.
func reportTypeObjects(reportType string) []string {
	if o, ok := standardReportTypes[reportType]; ok {
		return []string{o}
	}
	const entity = "CustomEntity"
	prefix, rest, ok := strings.Cut(reportType, "$")
	n := len(prefix) / len(entity)
	if !ok || n == 0 || prefix != strings.Repeat(entity, n) {
		return nil
	}
	parts := strings.Split(rest, "$")
	if len(parts) != n {
		return nil
	}
	for _, p := range parts {
		if !apiNamePattern.MatchString(p) {
			return nil
		}
	}
	return parts
}
