package ga4

import (
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// exportDataset is the dataset Google Analytics creates for a property's BigQuery export.
func exportDataset(propertyID string) string {
	return "analytics_" + propertyID
}

// bigQueryDatasetMRN names a BigQuery dataset exactly as plugins/bigquery names it, by project ID and dataset ID in the zone of the BigQuery pipeline, so lineage from a property lands on the dataset that pipeline catalogues.
func bigQueryDatasetMRN(projectID, dataset, zone string) string {
	p, _ := projection.Lookup("bigquery")
	return mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath(projectID, dataset)...).WithZone(zone).String()
}
