package proxmox

import (
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// machine is what a process can see of the machine it runs on, also from inside a Docker container and without being root.
type machine struct {
	// container is the number of the LXC container whose disk Marmot runs from.
	container string
	macs      []string
	cpus      int
	// maybeVM and maybeContainer say that it could be a guest of that kind.
	maybeVM, maybeContainer bool
}

// guestVolume finds the guest in the name of the disk behind a mount, as LVM writes it (pve-vm--102--disk--0) or as Proxmox does (subvol-102-disk-0). Of a linked clone the last name is its own.
var guestVolume = regexp.MustCompile(`(?:vm|subvol)-{1,2}(\d+)-{1,2}disk`)

// thisMachine is a variable so that tests can put Marmot elsewhere.
var thisMachine = func() machine {
	read := func(path string) string {
		data, _ := os.ReadFile(path)
		return string(data)
	}
	m := seeMachine(read("/proc/cpuinfo"), read("/proc/sys/kernel/osrelease"), read("/sys/devices/system/cpu/present"), read("/proc/self/mountinfo"), ownMACs())
	// Only x86 processors tell a virtual machine from a real one.
	m.maybeVM = m.maybeVM || runtime.GOARCH != "amd64"
	return m
}

func seeMachine(cpuinfo, kernel, cpus, mounts string, macs []string) machine {
	m := machine{
		macs: macs, cpus: countCPUs(cpus),
		// What can't be read rules nothing out.
		maybeVM:        cpuinfo == "" || strings.Contains(cpuinfo, "hypervisor"),
		maybeContainer: kernel == "" || strings.Contains(kernel, "-pve"),
	}
	for line := range strings.Lines(mounts) {
		fields := strings.Fields(line)
		// Docker mounts these files from the disk it lives on. Other mounts can be of another guest's disk, as on the node itself.
		if len(fields) < 5 || !slices.Contains([]string{"/", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}, fields[4]) {
			continue
		}
		if found := guestVolume.FindAllStringSubmatch(fields[len(fields)-2], -1); found != nil {
			m.container = found[len(found)-1][1]
		}
	}
	return m
}

func ownMACs() []string {
	var out []string
	list, _ := os.ReadDir("/sys/class/net")
	for _, i := range list {
		if data, err := os.ReadFile("/sys/class/net/" + i.Name() + "/address"); err == nil {
			out = append(out, strings.ToLower(strings.TrimSpace(string(data))))
		}
	}
	return out
}

// countCPUs counts what Linux writes as 0-3 or 0,2-3, and is 0 when it can't tell.
func countCPUs(text string) int {
	n := 0
	for part := range strings.SplitSeq(strings.TrimSpace(text), ",") {
		first, last, isRange := strings.Cut(part, "-")
		if !isRange {
			last = first
		}
		from, err := strconv.Atoi(first)
		to, err2 := strconv.Atoi(last)
		if err != nil || err2 != nil || to < from {
			return 0
		}
		n += to - from + 1
	}
	return n
}

// isIn says whether Marmot runs in a guest with this state: surely, or perhaps when nothing rules it out.
func (m machine) isIn(g *resource, conf *guestConfig, status string) (surely, perhaps bool) {
	if status == "stopped" {
		return false, false
	}
	if slices.ContainsFunc(conf.macs, func(mac string) bool { return slices.Contains(m.macs, mac) }) {
		return true, true
	}
	if g.Type == kindCT {
		if m.container != "" {
			return m.container == g.id(), m.container == g.id()
		}
		return false, m.maybeContainer
	}
	// Marmot can be in a smaller machine inside the guest but never sees more processors than the guest has, unless those can be changed while it runs.
	fits := m.cpus == 0 || conf.VCPUs > 0 || strings.Contains(conf.Hotplug, "cpu") || conf.Hotplug == "1" || m.cpus <= max(int(conf.Cores), 1)*max(int(conf.Sockets), 1)
	return false, m.maybeVM && fits
}
