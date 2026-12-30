package github

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Only names that can stand for a host or an account leave a dbt profile as an address. Which of them mean something on another machine is for Marmot to say.
func TestRepoSourcesTesterHosts(t *testing.T) {
	read := func(output string) []string {
		var urls []string
		for _, c := range readClues(pickedFile{treeEntry: treeEntry{Path: "profiles.yml"}, reader: &clueReaders[1]}, "p:\n  outputs:\n    x:\n"+output) {
			if c.Kind == clueURL {
				urls = append(urls, c.Value)
			}
		}
		return urls
	}
	for host, want := range map[string]string{
		"db.acme.io": "postgres://db.acme.io:5432", "db.eu-west-1.compute.internal": "postgres://db.eu-west-1.compute.internal:5432", "localhost.": "", "host.containers.internal": "", "<b>.x": "", "u:pw@db.acme.io": "", "db.acme.io/x?password=pw": "",
	} {
		got := read("      type: postgres\n      host: '" + host + "'\n      port: 5432\n")
		if want == "" {
			assert.Empty(t, got, host)
			continue
		}
		assert.Equal(t, []string{want}, got, host)
	}
	for account, want := range map[string]string{"ACME-PROD": "snowflake://acme-prod", "xy12345.eu-west-1": "snowflake://xy12345.eu-west-1", "acme_prod": "snowflake://acme_prod"} {
		assert.Equal(t, []string{want}, read("      type: snowflake\n      account: "+account+"\n"), account)
	}
}
