package productboard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestJiraIssueMRN(t *testing.T) {
	// The Atlassian plugin names an issue AssetMRN("Issue", "Jira", host, project key, issue key); its e2e expects mrn://asset/issue/jira@zone/"e2e-test.atlassian.net".eng.eng-1.
	assert.Equal(t, `mrn://asset/issue/jira/"acme.atlassian.net".pay.pay-123`, jiraIssueMRN("acme.atlassian.net", "", "PAY-123"))
	assert.Equal(t, `mrn://asset/issue/jira@prod/"acme.atlassian.net".pay.pay-123`, jiraIssueMRN("acme.atlassian.net", "prod", "PAY-123"))
	assert.Equal(t, `mrn://asset/issue/jira/"acme.atlassian.net".data_2.data_2-7`, jiraIssueMRN("acme.atlassian.net", "", "DATA_2-7"))
	assert.Empty(t, jiraIssueMRN("", "", "PAY-123"), "no site, no link")
	assert.Empty(t, jiraIssueMRN("acme.atlassian.net", "", "pay-123"), "not an issue key")
	assert.Empty(t, jiraIssueMRN("acme.atlassian.net", "", "PAY-"), "not an issue key")
}
