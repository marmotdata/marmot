package openmetadata

import "net/url"

// webLink is the address of a page for people to open. It keeps its query, which often says which page, unless it has a user or can't be read: then it is cleaned like any other address.
func webLink(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User == nil {
		return raw
	}
	return cleanAddress(raw, true)
}
