package openmetadata

import "net/url"

// This file is the same in every plugin that stores links to a source's pages.

// webLink is the address of a page for people to open. It keeps its query, which often says which page, but no setting in it that is a secret. An address with a user, or one that can't be read, is cleaned like any other.
func webLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return cleanAddress(raw, true)
	}
	return withoutSecretSettings(raw)
}
