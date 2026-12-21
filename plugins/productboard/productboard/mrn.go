package productboard

import (
	"regexp"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// jiraKeyPattern is the shape of a Jira issue key, such as PAY-123.
var jiraKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,254}-[0-9]{1,18}$`)

// jiraIssueMRN names a Jira issue the way the Atlassian plugin does, AssetMRN("Issue", "Jira", site host, project key, issue key) with that pipeline's zone, so a feature's link lands on the issue that pipeline catalogs. It returns "" for a key that is not an issue key.
func jiraIssueMRN(site, zone, key string) string {
	if site == "" || !jiraKeyPattern.MatchString(key) {
		return ""
	}
	project := key[:strings.LastIndex(key, "-")]
	return mrn.Asset("Issue", "Jira", site, project, key).WithZone(zone).String()
}
