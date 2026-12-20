package salesforce

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestReportTypeObjects(t *testing.T) {
	for in, want := range map[string][]string{
		"AccountList":             {"Account"},
		"Opportunity":             {"Opportunity"},
		"CustomEntity$Invoice__c": {"Invoice__c"},
		"CustomEntityCustomEntity$Invoice__c$Line__c": {"Invoice__c", "Line__c"},
		"CustomEntity$Invoice__c$Line__c":             nil,
		"Invoices_with_Lines__c":                      nil,
		"mCustomEntity$Invoice__c":                    nil,
		"CustomEntity$bad name":                       nil,
		"":                                            nil,
	} {
		assert.Equal(t, want, reportTypeObjects(in), in)
	}
}

func TestMRNForms(t *testing.T) {
	c := &Config{BaseConfig: pluginsdk.BaseConfig{Zone: "acme"}}
	assert.Equal(t, "mrn://asset/table/salesforce@acme/invoice__c", c.objectMRN("Invoice__c"))
	assert.Equal(t, "mrn://asset/document/salesforce@acme/ka0000000000001aaa", c.articleMRN("kA0000000000001AAA"))
	assert.Equal(t, "mrn://asset/report/salesforce@acme/00o000000000001aaa", c.reportMRN(idReportAcc))
	assert.Equal(t, "mrn://asset/dashboard/salesforce@acme/01z000000000001aaa", c.dashboardMRN(idDashboard))
}
