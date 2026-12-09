package asset

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/rs/zerolog/log"
)

// IsWebURL reports whether a link is an absolute http or https URL with a host, the only kind Marmot keeps as an asset's external link since every other scheme, such as javascript: or data:, runs or renders something in the browser of whoever clicks it.
func IsWebURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.Host != ""
	}
	return false
}

// ValidateExternalLinks refuses links that are not http or https URLs, for writes a person makes and can correct.
func ValidateExternalLinks(links []ExternalLink) error {
	for _, l := range links {
		if !IsWebURL(l.URL) {
			return fmt.Errorf("%w: external link %q must be an http or https URL", ErrInvalidInput, l.Name)
		}
	}
	return nil
}

// WebLinksOnly returns the links that are http or https URLs, leaving out the rest, and the number it left out. It returns the same slice when nothing is left out.
func WebLinksOnly(links []ExternalLink) ([]ExternalLink, int) {
	dropped := 0
	for _, l := range links {
		if !IsWebURL(l.URL) {
			dropped++
		}
	}
	if dropped == 0 {
		return links, 0
	}
	kept := make([]ExternalLink, 0, len(links)-dropped)
	for _, l := range links {
		if IsWebURL(l.URL) {
			kept = append(kept, l)
		}
	}
	return kept, dropped
}

// checkWriterLinks refuses non-web links from a person, who can correct them, and leaves them out of what a source such as a plugin or OpenLineage sends, so one bad link does not stop the rest of the asset being recorded.
func checkWriterLinks(links []ExternalLink, role, writer, assetRef string) ([]ExternalLink, error) {
	if role == "" || role == RoleManual {
		return links, ValidateExternalLinks(links)
	}
	return dropNonWebLinks(links, writer, assetRef), nil
}

// dropNonWebLinks leaves out links that are not http or https URLs and logs how many it left out.
func dropNonWebLinks(links []ExternalLink, writer, assetRef string) []ExternalLink {
	kept, dropped := WebLinksOnly(links)
	if dropped > 0 {
		log.Warn().Str("asset", assetRef).Str("writer", writer).Int("dropped", dropped).Msg("Left out external links that are not http or https URLs")
	}
	return kept
}
