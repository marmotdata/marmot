package community

import (
	"fmt"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/net/publicsuffix"
)

// CheckWildcards refuses a network rule whose wildcard sits at or directly under a public suffix, from either section of the list, so it would reach names anyone can register: "*.github.io" and "*.herokuapp.com" as much as "*.co.uk". It is the plugin SDK's own check, made here as well so that it holds for manifests checked by an SDK that predates it.
func CheckWildcards(permissions pluginsdk.Permissions) error {
	for i, rule := range permissions.Network {
		name, ok := strings.CutPrefix(rule.Host, "*.")
		if !ok {
			continue
		}
		if suffix := wildcardSuffix(name); suffix != "" {
			return fmt.Errorf("permissions.network[%d]: host %q would allow every name under the public suffix %q, where anyone can register a name", i, rule.Host, suffix)
		}
	}
	return nil
}

// wildcardSuffix returns the public suffix a wildcard over name would reach, or "": name itself when it is a public suffix, or the names directly under it when each of those is one.
func wildcardSuffix(name string) string {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if suffix, _ := publicsuffix.PublicSuffix(name); suffix == name {
		return name
	}
	// A label no list names stands for every label: a rule such as "*.compute.amazonaws.com" makes each name directly under name a public suffix.
	probe := "marmot-wildcard-probe." + name
	if suffix, _ := publicsuffix.PublicSuffix(probe); suffix == probe {
		return "*." + name
	}
	return ""
}
