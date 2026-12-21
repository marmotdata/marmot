package stripe

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDestinationTable(t *testing.T) {
	tests := []struct {
		name string
		dp   DataPipelineConfig
		zone string
		want string
	}{
		{"snowflake upper-cases and lands in the warehouse plugin's form", DataPipelineConfig{Warehouse: "snowflake", Database: "Stripe_DB", Schema: "stripe"}, "", "mrn://asset/table/snowflake/stripe_db.stripe.charges"},
		{"snowflake in a zone", DataPipelineConfig{Warehouse: "snowflake", Database: "STRIPE", Schema: "STRIPE"}, "prod", "mrn://asset/table/snowflake@prod/stripe.stripe.charges"},
		{"redshift with the host as a hint and the default port", DataPipelineConfig{Warehouse: "redshift", Database: "dev", Schema: "stripe", Host: "Cluster.abc.eu-west-1.redshift.amazonaws.com"}, "", "mrn://asset/table/redshift@host=cluster.abc.eu-west-1.redshift.amazonaws.com:5439/dev.stripe.charges"},
		{"redshift zone wins over the host", DataPipelineConfig{Warehouse: "redshift", Database: "dev", Schema: "stripe", Host: "h:5440"}, "rs", "mrn://asset/table/redshift@rs/dev.stripe.charges"},
		{"databricks as unity catalog", DataPipelineConfig{Warehouse: "databricks", Database: "main", Schema: "stripe"}, "", "mrn://asset/table/unity-catalog/main.stripe.charges"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wt, ok := destinationTable(tt.dp, "charge")
			assert.True(t, ok)
			assert.Equal(t, tt.want, tableMRN(wt, tt.zone))
		})
	}
	_, ok := destinationTable(DataPipelineConfig{Warehouse: "bigquery"}, "charge")
	assert.False(t, ok)
	assert.Equal(t, "h:5440", hostPort("H:5440", 5439))
	assert.Equal(t, "", hostPort(" ", 5439))
}

func TestPipelineTable(t *testing.T) {
	for object, table := range map[string]string{"charge": "charges", "balance_transaction": "balance_transactions", "subscription_item": "subscription_items", "payment_intent": "payment_intents"} {
		assert.Equal(t, table, pipelineTable(object))
	}
}
