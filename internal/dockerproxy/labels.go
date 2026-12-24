package dockerproxy

import (
	"maps"
	"regexp"
	"slices"
)

type labels map[string]string

// storedLabels are the labels whose values the Docker plugin stores without being asked to, the list shownLabels there. People keep passwords in the others.
var storedLabels = []string{
	"com.docker.compose.project", "com.docker.compose.service", "com.docker.compose.project.working_dir", "com.docker.compose.project.config_files",
	"com.docker.compose.depends_on", "com.docker.compose.oneoff",
	"org.opencontainers.image.source", "org.opencontainers.image.version", "org.opencontainers.image.revision", "org.opencontainers.image.title", "org.opencontainers.image.url",
	"com.centurylinklabs.watchtower", "com.centurylinklabs.watchtower.enable", "net.unraid.docker.managed", "marmot.tools",
}

// credentials are what an address can carry: a user, a password or a token before the @, and a query.
var credentials = regexp.MustCompile(`(://)(?:[^\s/?#]*@)?([^\s?]*)(?:\?\S*)?`)

// odd is what is left of a user and a password in no proper address, such as one without a scheme or with a slash in the password.
var odd = regexp.MustCompile(`[^\s/,]*:[^\s,]*@`)

// hide leaves the names of all labels and the values of those that are stored, without the credentials in an address.
func (l labels) hide() {
	for name, value := range l {
		if !slices.Contains(storedLabels, name) {
			value = ""
		}
		l[name] = odd.ReplaceAllString(credentials.ReplaceAllString(value, "$1$2"), "")
	}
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

// hideAttributes leaves what the plugin reads from an event. Docker puts the labels among the attributes.
func hideAttributes(attributes map[string]string) {
	maps.DeleteFunc(attributes, func(name, _ string) bool { return name != "signal" && name != "name" && name != "image" })
}
