package dockerproxy

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

type labels map[string]string

// storedLabels are the labels whose values the Docker plugin stores without being asked to, the list shownLabels there. People keep passwords in the others.
var storedLabels = []string{
	"com.docker.compose.project", "com.docker.compose.service", "com.docker.compose.project.working_dir", "com.docker.compose.project.config_files",
	"com.docker.compose.depends_on", "com.docker.compose.oneoff",
	"org.opencontainers.image.source", "org.opencontainers.image.version", "org.opencontainers.image.revision", "org.opencontainers.image.title", "org.opencontainers.image.url",
	"com.centurylinklabs.watchtower", "com.centurylinklabs.watchtower.enable", "net.unraid.docker.managed", "marmot.tools",
}

// lists are the stored labels that hold more than one value, with commas between them.
var lists = []string{"com.docker.compose.project.config_files", "com.docker.compose.depends_on"}

var (
	// address is a proper one: what comes before the host, the host with its path, and a query or a fragment after it.
	address = regexp.MustCompile(`^([a-z][a-z0-9+.-]*://)(?:[^\s/?#;@]*@)?([^\s?#;@]*)(?:[?#;][^\s@]*)?$`)
	// clone is the address of a repository over SSH, whose user is always git.
	clone  = regexp.MustCompile(`^git@[^\s/:@?#;]+:[^\s:@?#;]+$`)
	folder = regexp.MustCompile(`^/[^/:,?#;][^:,?#;]*$`)
	number = regexp.MustCompile(`^[0-9]{1,3}$`)
)

// hide leaves the names of all labels and the values of those that are stored, without the credentials in an address.
func (l labels) hide() {
	for name, value := range l {
		if !slices.Contains(storedLabels, name) {
			value = ""
		}
		l[name] = withoutCredentials(name, value)
	}
}

// withoutCredentials takes a user, a token and a query out of the addresses in the value of a label. What may hold them in no proper address is left out whole, as nobody can tell where a password ends.
func withoutCredentials(name, value string) string {
	if !strings.ContainsAny(value, "@?#;") {
		return value
	}
	parts := []string{value}
	if slices.Contains(lists, name) {
		parts = strings.Split(value, ",")
	}
	for i, part := range parts {
		if clone.MatchString(part) || (folder.MatchString(part) && !strings.Contains(value, "://")) {
			continue
		}
		found := address.FindStringSubmatch(part)
		// A folder without any of those characters beside an address.
		if found == nil && folder.MatchString(part) && !strings.Contains(part, "@") {
			continue
		}
		if found == nil {
			return ""
		}
		parts[i] = found[1] + found[2]
	}
	return strings.Join(parts, ",")
}

func hideLabels(answer any) {
	switch v := answer.(type) {
	case *[]containerSummary:
		for _, c := range *v {
			c.Labels.hide()
		}
	case *containerDetail:
		v.Config.Labels.hide()
	case *[]imageSummary:
		for _, i := range *v {
			i.Labels.hide()
		}
	case *[]network:
		for _, n := range *v {
			n.Labels.hide()
		}
	case *volumes:
		for _, o := range v.Volumes {
			o.Labels.hide()
		}
	}
}

// hideAttributes leaves what the plugin reads from an event, the signal of a kill. Docker puts the labels among the attributes, under any name.
func (e *event) hideAttributes() {
	maps.DeleteFunc(e.Actor.Attributes, func(name, value string) bool {
		return name != "signal" || e.Type != "container" || e.Action != "kill" || !number.MatchString(value)
	})
}
