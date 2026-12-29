package atlassian

import pluginsdk "github.com/marmotdata/plugin-sdk"

// notListed says that a run could not list the assets of a type, everywhere or under one asset, so that Marmot keeps the ones earlier runs found instead of taking them for removed. Marmot says so once a run for each reason, and only when it had any.
func notListed(under, assetType, what string) pluginsdk.NotRead {
	return pluginsdk.NotRead{Under: under, Type: assetType, Reason: "The " + what + " could not be listed. The login may lack the right to list them."}
}

// nameEmptyProduct names what one product holds when it answered with an empty list while the other still had something. Jira and Confluence say the same to a login that lost its access as for a site with nothing in it. A run in which both are empty sends nothing, and Marmot keeps everything then, unless the run names something it leaves out.
func (b *builder) nameEmptyProduct() {
	if len(b.result.Assets)+len(b.left) == 0 {
		return
	}
	name := func(reason string, types ...string) {
		for _, t := range types {
			b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Type: t, Reason: reason})
		}
	}
	if b.noProjects {
		name("Jira listed no projects. The login may have lost its access to them. If Jira is no longer used, turn off Jira projects and issues in the pipeline.", projectType, issueType)
	}
	if b.noSpaces {
		name("Confluence listed no spaces to read. The login may have lost its access to them. If Confluence is no longer used, turn off Confluence spaces and pages in the pipeline.", spaceType, pageType)
	}
}
