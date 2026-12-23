package docker

import (
	"path"
	"strings"
)

// manager says what looks after a container, so that a change made directly to it would be undone or get in the way.
type manager struct {
	Manager  string `json:"manager"`
	Name     string `json:"name,omitempty"`
	Evidence string `json:"evidence"`
	Source   string `json:"source,omitempty"`
}

const (
	// portainerFolder is where Portainer keeps the compose files of its stacks.
	portainerFolder = "/data/compose/"
	// trueNASPrefix starts the compose project name of every TrueNAS app.
	trueNASPrefix = "ix-"
)

// managedBy is the one place that decides what manages a container, from its labels and from whether Watchtower runs on the host. Whether Watchtower was told to update only some containers is in its environment, which this plugin does not read, so a running Watchtower counts for every container that is not labelled out.
func managedBy(labels map[string]string, watchtower bool) []manager {
	var out []manager
	if project := labels[labelProject]; project != "" {
		file := firstConfigFile(labels)
		m := manager{Manager: "compose", Name: project, Evidence: "label " + labelProject, Source: file}
		if app, ok := strings.CutPrefix(project, trueNASPrefix); ok {
			m.Manager, m.Name, m.Evidence = "truenas", app, "compose project name starts with "+trueNASPrefix
		} else if strings.HasPrefix(path.Clean(file), portainerFolder) {
			m.Manager, m.Evidence = "portainer", "compose file in "+portainerFolder
		}
		out = append(out, m)
	}
	// Unraid's compose add-on sets the label to another value; those containers are compose's.
	if labels[labelUnraid] == "dockerman" {
		out = append(out, manager{Manager: "unraid", Evidence: "label " + labelUnraid})
	}
	if watchtower && !strings.EqualFold(labels[labelWatched], "false") {
		out = append(out, manager{Manager: "watchtower", Evidence: "Watchtower runs on this host"})
	}
	return out
}

func configFiles(labels map[string]string) []string {
	var files []string
	for f := range strings.SplitSeq(labels[labelConfigFiles], ",") {
		if f = strings.TrimSpace(f); f != "" {
			files = append(files, f)
		}
	}
	return files
}

func firstConfigFile(labels map[string]string) string {
	if files := configFiles(labels); len(files) > 0 {
		return files[0]
	}
	return ""
}

// watchtowerRuns reports whether one of the containers is a running Watchtower. Its image carries the label; the name covers a copy built without it.
func watchtowerRuns(items []containerItem) bool {
	for _, c := range items {
		if c.State != "running" {
			continue
		}
		if c.Labels[labelWatchtower] == "true" || path.Base(repository(c.Image)) == "watchtower" {
			return true
		}
	}
	return false
}

// repository strips the tag and digest from an image reference.
func repository(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return image
}
