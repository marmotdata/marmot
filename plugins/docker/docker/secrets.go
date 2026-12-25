package docker

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// The rule about secrets is to read less, in the places where Docker is known to hold them: values of environment variables, commands and driver options never leave this package, of labels only the values below do, and without the credentials in an address. Docker's error texts quote commands and options, so a fixed reason stands in for them. Log lines are what the program wrote and are passed on as they are.

// envName is the shape of a variable's name. A key pasted into an env file leaves lines that Docker takes for variables, and this keeps most of them out.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.\-]*$`)

// envNames returns the sorted names of environment variables. Nothing else reads Config.Env, so no value goes any further.
func envNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, e := range env {
		// A value that is only a sign is the padding of base64 text.
		if name, value, _ := strings.Cut(e, "="); envName.MatchString(name) && value != "=" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

const (
	labelProject     = "com.docker.compose.project"
	labelService     = "com.docker.compose.service"
	labelWorkingDir  = "com.docker.compose.project.working_dir"
	labelConfigFiles = "com.docker.compose.project.config_files"
	labelDependsOn   = "com.docker.compose.depends_on"
	labelOneOff      = "com.docker.compose.oneoff"
	labelImageSource = "org.opencontainers.image.source"
	labelWatchtower  = "com.centurylinklabs.watchtower"
	labelWatched     = "com.centurylinklabs.watchtower.enable"
	labelUnraid      = "net.unraid.docker.managed"
	labelAnonymous   = "com.docker.volume.anonymous"
)

// shownLabels are the labels whose values are stored without being asked for: each has a fixed meaning that is not a secret.
var shownLabels = []string{
	labelProject, labelService, labelWorkingDir, labelConfigFiles, labelDependsOn, labelOneOff,
	labelImageSource, "org.opencontainers.image.version", "org.opencontainers.image.revision", "org.opencontainers.image.title", "org.opencontainers.image.url",
	labelWatchtower, labelWatched, labelUnraid, labelTools,
}

// splitLabels returns the labels whose values may be stored and the names of all others. A source address can carry a build token, so addresses lose their credentials. A label without a value is its name only.
func splitLabels(labels map[string]string, extra []string) (map[string]string, []string) {
	shown := map[string]string{}
	var names []string
	for k, v := range labels {
		if v != "" && (slices.Contains(shownLabels, k) || slices.Contains(extra, k)) {
			shown[k] = cleanAddress(v)
		} else {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return shown, names
}

// credentials are what an address can carry: a user, a password or a token before the @, and a query.
var credentials = regexp.MustCompile(`(://)(?:[^\s/?#]*@)?([^\s?]*)(?:\?\S*)?`)

// cleanAddress takes the credentials out of each address in a text that is stored, such as a source repository with a build token in it.
func cleanAddress(s string) string {
	return credentials.ReplaceAllString(plainText(s), "$1$2")
}

// startErrors are the reasons that stand in for Docker's error of a container that did not start. Docker's text quotes the container's settings, whole, split or escaped, so no replacing of known values makes it safe. marmot docker-proxy sends the same reasons already.
var startErrors = []struct{ part, reason string }{
	{"port is already allocated", "a port it publishes is already in use"},
	{"address already in use", "a port it publishes is already in use"},
	{"unable to find user", "its user does not exist in the image"},
	{"unable to find group", "its group does not exist in the image"},
	{"exec: ", "its command could not be run"},
	{"error mounting", "a mount failed"},
	{"failed to mount", "a mount failed"},
}

func startError(text string) string {
	if text == "" {
		return ""
	}
	for _, e := range startErrors {
		if text == e.reason || strings.Contains(text, e.part) {
			return e.reason
		}
	}
	return "Docker reported an error: run docker inspect on the host to read it"
}

// escapes are whole terminal sequences: colours and cursor moves, titles and links, and the short ones.
var escapes = regexp.MustCompile(`(?:\x1b\[|\x{9b})[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[ -/]*[0-~]`)

// plainText drops terminal sequences, control characters other than tab and newline, and the invisible ones that reorder text.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t', r == '\n':
			return r
		case r == '\r':
			return ' '
		case r < 0x20, r >= 0x7f && r < 0xa0, r == 0xad, r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2060 && r <= 0x2069, r == 0xfeff:
			return -1
		}
		return r
	}, escapes.ReplaceAllString(strings.ToValidUTF8(s, ""), ""))
}

// capText cuts s to at most n bytes on a character boundary.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
