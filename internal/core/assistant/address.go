package assistant

import (
	"net/url"
	"regexp"
	"strings"
)

// instanceAddress is the address people reach this Marmot at, from server.root_url, without a trailing slash: empty when it is not set or is not an http or https address with a host. It is fixed for the instance, so the system prompt that names it stays the same for every turn.
func instanceAddress(root string) string {
	u, err := url.Parse(strings.TrimSpace(root))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/")
}

// addressPlaceholder is a stand-in for Marmot's own address, as the documentation writes it and models copy it: https://<your-marmot-server>, <your‑marmot‑host> with gpt-oss's non-breaking hyphens, <your-host>, which in an answer about Marmot means Marmot, https://<instance>.marmotdata.cloud or your-marmot-domain.com. A placeholder for another system's host, such as <grafana-host>, is not one.
var addressPlaceholder = regexp.MustCompile(`(?i)(?:https?://)?(?:<\s*(?:your[-‑ _]*)?marmot[-‑ _]*(?:server|host|hostname|instance|domain|url|address)\s*>|<\s*your[-‑ _]*(?:server|host|hostname|instance|domain|url|address)\s*>|<\s*(?:your[-‑ _]*)?instance(?:[-‑ _]*name)?\s*>\.marmotdata\.cloud|your[-‑]marmot[-‑](?:server|host|domain|instance)\.com)`)

// apiPath is a path of Marmot's API written on its own, with no host, as gpt-oss gave the MCP server: "your Marmot MCP endpoint (`/api/v1/mcp`)". A path that follows anything but a space, a bracket, a quote or a backtick, such as {base_url}/api/v1/mcp or another host's, is left alone.
var apiPath = regexp.MustCompile("(^|[\\s(\\[`'\"])(/api/v1(?:/[A-Za-z0-9_.{}/-]*)?)")

// hostBeforeAPI is any placeholder host followed by Marmot's API path, as gpt-oss wrote http://<host>/api/v1/mcp: whatever it calls the host, the API is this Marmot's.
var hostBeforeAPI = regexp.MustCompile(`(?i)(?:https?://)?<[^<>\s]{1,40}>(/api/v1\b)`)

// ownLinks is text with every link to this instance's own address written as the page's path, which is the form of link sanitize keeps. The tools give pages by their full address and models link them that way.
func ownLinks(text, address string) string {
	if address == "" {
		return text
	}
	text = strings.ReplaceAll(text, "]("+address+"/", "](/")
	return autoLink.ReplaceAllStringFunc(text, func(m string) string {
		full := m[1 : len(m)-1]
		path, ok := strings.CutPrefix(full, address)
		if path == "" {
			path = "/"
		}
		if !ok || strings.ContainsAny(full, "[]()") || !KnownPage(path) {
			return m
		}
		return "[" + full + "](" + path + ")"
	})
}

// withAddress is text with every stand-in for Marmot's own address, and every path of its API given alone, written on this instance's address; text as it was when the address is not known.
func withAddress(text, address string) string {
	if address == "" {
		return text
	}
	text = addressPlaceholder.ReplaceAllString(text, address)
	text = hostBeforeAPI.ReplaceAllString(text, address+"${1}")
	return apiPath.ReplaceAllString(text, "${1}"+address+"${2}")
}
