package docker

import (
	"net"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// needs returns the containers that c cannot do without: those its compose file says it depends on, and those whose network or processes it shares.
func needs(c *containerInfo, all []*containerInfo) []*containerInfo {
	var out []*containerInfo
	services, project := dependsOn(c.Config.Labels), c.Config.Labels[labelProject]
	for _, o := range all {
		depends := project != "" && project == o.Config.Labels[labelProject] && !oneOff(o.Config.Labels) && slices.Contains(services, o.Config.Labels[labelService])
		if o.ID != c.ID && (o.is(c.networkOf()) || o.is(c.processesOf()) || depends) {
			out = append(out, o)
		}
	}
	return out
}

// is reports whether another container means c by ref, an ID or a name.
func (c *containerInfo) is(ref string) bool { return ref != "" && (ref == c.ID || ref == c.Name) }

// networkOwner returns the container whose network c is on, which is c itself unless it borrows one.
func networkOwner(c *containerInfo, all []*containerInfo) *containerInfo {
	for _, o := range all {
		if o.is(c.networkOf()) {
			return o
		}
	}
	return c
}

func holds(list []*containerInfo, c *containerInfo) bool {
	return slices.ContainsFunc(list, func(o *containerInfo) bool { return o.ID == c.ID })
}

// marmot tells which containers Marmot itself lives on, so that no change can cut the branch it sits on.
type marmot struct {
	// self is the ID of the container this process runs in, empty outside one. In a container that borrows a network it is the one that lends it.
	self string
	// remote is the address the Docker endpoint was reached at, nil for a socket.
	remote *net.TCPAddr
}

// ownContainer finds the container this process runs in: Docker mounts /etc/hosts and two more files from a folder named after the container's ID. The host itself shows other mounts of its containers, which do not count.
var ownContainer = func() string {
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	return containerIn(string(mounts))
}

var containerFolder = regexp.MustCompile(`/containers/([0-9a-f]{64})/(?:hosts|hostname|resolv\.conf) `)

func containerIn(mounts string) string {
	if m := containerFolder.FindStringSubmatch(mounts); m != nil {
		return m[1]
	}
	return ""
}

// reliesOn says why Marmot relies on c, or nothing if it does not as far as Docker can tell. What it cannot see, such as a database that Marmot reaches through a port of the host, is what the label marmot.tools=false is for.
func (m *marmot) reliesOn(c *containerInfo, all []*containerInfo) string {
	owner := networkOwner(c, all)
	if m.reachedThrough(owner) {
		return "Marmot reaches Docker through it or its network"
	}
	homes := m.homes(all)
	if holds(homes, c) {
		return "Marmot itself runs in it, or may"
	}
	for _, own := range homes {
		found := []*containerInfo{own}
		for i := 0; i < len(found); i++ {
			for _, n := range needs(found[i], all) {
				if !holds(found, n) {
					found = append(found, n)
				}
			}
		}
		if holds(found, c) {
			return "Marmot needs it to run"
		}
		home := networkOwner(own, all)
		if c.isPostgres() && (home.ID == owner.ID || slices.ContainsFunc(owner.networks(), func(n string) bool { return slices.Contains(home.networks(), n) })) {
			return "it is a PostgreSQL on Marmot's network, so it may be Marmot's database"
		}
	}
	return ""
}

// homes returns the containers Marmot runs in: those of its image, and its own. When several share the network this process is on and none has the image, any of them may be the one, so all count.
func (m *marmot) homes(all []*containerInfo) []*containerInfo {
	var out, family []*containerInfo
	known := false
	for _, c := range all {
		repo := repository(c.Config.Image)
		image := path.Base(repo) == "marmot" && path.Base(path.Dir(repo)) == "marmotdata"
		if image {
			out = append(out, c)
		}
		if m.self != "" && networkOwner(c, all).ID == m.self {
			family = append(family, c)
			known = known || image
		}
	}
	if !known {
		out = append(out, family...)
	}
	return out
}

func (m *marmot) reachedThrough(c *containerInfo) bool {
	if m.remote == nil {
		return false
	}
	for _, n := range c.NetworkSettings.Networks {
		if ip := net.ParseIP(n.IPAddress); ip != nil && ip.Equal(m.remote.IP) {
			return true
		}
	}
	for _, bindings := range c.NetworkSettings.Ports {
		for _, b := range bindings {
			if b.HostPort == strconv.Itoa(m.remote.Port) {
				return true
			}
		}
	}
	return false
}

// isPostgres knows a PostgreSQL by the variable that its official image, and most made from it, set.
func (c *containerInfo) isPostgres() bool {
	return slices.Contains(envNames(c.Config.Env), "PGDATA") || strings.HasPrefix(path.Base(repository(c.Config.Image)), "postgres")
}
