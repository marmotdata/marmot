package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// guestConfig is what the plugin takes from a guest's configuration. Proxmox sends the notes, the cloud-init user, password and keys, a container's environment and start command, and free arguments in the same answer; none of them is decoded.
type guestConfig struct {
	Name         string `json:"name"`
	Hostname     string `json:"hostname"`
	OSType       string `json:"ostype"`
	Cores        number `json:"cores"`
	Sockets      number `json:"sockets"`
	Memory       string `json:"-"`
	OnBoot       flag   `json:"onboot"`
	Template     flag   `json:"template"`
	Protection   flag   `json:"protection"`
	Unprivileged flag   `json:"unprivileged"`
	Agent        string `json:"-"`
	disks        []disk
	macs         []string
}

// disk is one volume or passed-through path of a guest.
type disk struct {
	slot, volume, size, mountedAt string
}

var (
	diskSlot    = regexp.MustCompile(`^(?:(?:ide|sata|scsi|virtio|mp|efidisk|tpmstate)\d+|rootfs)$`)
	networkSlot = regexp.MustCompile(`^net\d+$`)
	optionName  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	macAddress  = regexp.MustCompile(`(?i)(?:[0-9a-f]{2}:){5}[0-9a-f]{2}`)
	// baseVolume finds the template in the name of a linked clone's disk, such as local-zfs:base-9000-disk-0/vm-101-disk-0.
	baseVolume = regexp.MustCompile(`(?:^|[:/])base(?:vol)?-(\d+)-[^/]*/`)
)

func (g *guestConfig) UnmarshalJSON(data []byte) error {
	type plain guestConfig
	if err := json.Unmarshal(data, (*plain)(g)); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	g.Memory, g.Agent = options(all["memory"])["current"], options(all["agent"])["enabled"]
	for key, raw := range all {
		switch {
		case diskSlot.MatchString(key):
			if d, ok := parseDisk(key, options(raw)); ok {
				g.disks = append(g.disks, d)
			}
		case networkSlot.MatchString(key):
			for _, value := range options(raw) {
				if mac := macAddress.FindString(value); mac == value && mac != "" {
					g.macs = append(g.macs, strings.ToLower(mac))
				}
			}
		}
	}
	slices.SortFunc(g.disks, func(a, b disk) int { return naturalOrder(a.slot, b.slot) })
	return nil
}

// options splits a value such as "local-lvm:vm-101-disk-0,size=32G". The first part may come without its name, and is then filed under every name a first part has.
func options(raw json.RawMessage) map[string]string {
	text := strings.Trim(string(raw), `"`)
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &text) != nil {
			return nil
		}
	}
	out := map[string]string{}
	for i, part := range strings.Split(text, ",") {
		key, value, named := strings.Cut(part, "=")
		// A first part such as /dev/disk/by-id/a=b is a path and not an option.
		named = named && (i > 0 || optionName.MatchString(key))
		switch {
		case named:
			out[key] = value
		case i == 0 && part != "":
			for _, first := range []string{"file", "volume", "current", "enabled"} {
				out[first] = part
			}
		}
	}
	return out
}

// parseDisk leaves out CD drives, which hold an installer or the cloud-init settings and not the guest's data.
func parseDisk(slot string, o map[string]string) (disk, bool) {
	volume := o["file"]
	if volume == "" {
		volume = o["volume"]
	}
	if volume == "" || volume == "none" || o["media"] == "cdrom" {
		return disk{}, false
	}
	return disk{slot: slot, volume: volume, size: o["size"], mountedAt: o["mp"]}, true
}

func (d disk) String() string {
	out := d.slot + ": " + d.volume
	if d.mountedAt != "" {
		out += " at " + d.mountedAt
	}
	if d.size != "" {
		out += ", " + d.size
	}
	return out
}

// storage is the storage that holds the disk, or empty for a disk or folder of the node itself.
func (d disk) storage() string {
	name, _, ok := strings.Cut(d.volume, ":")
	if !ok || strings.HasPrefix(d.volume, "/") {
		return ""
	}
	return name
}

// template is the number of the template a linked clone's disk is built on. Proxmox writes it into the volume's name on ZFS, folders and network shares, and nowhere on LVM-thin.
func (d disk) template() string {
	if m := baseVolume.FindStringSubmatch(d.volume); m != nil {
		return m[1]
	}
	return ""
}

// naturalOrder puts scsi2 before scsi10.
func naturalOrder(a, b string) int {
	if len(a) != len(b) && strings.TrimRight(a, "0123456789") == strings.TrimRight(b, "0123456789") {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

func (g *guestConfig) agentEnabled() bool { return g.Agent == "1" }

func (c *client) guestConfig(ctx context.Context, g *resource) (*guestConfig, error) {
	var out guestConfig
	// Without current Proxmox adds changes that only take effect at the next start.
	err := c.get(ctx, path("nodes", g.Node, g.Type, g.id(), "config"), url.Values{"current": {"1"}}, &out)
	return &out, err
}

// inside is what a guest says about itself.
type inside struct {
	// hostName is as the guest gives it, since that is also what Docker in it calls its host.
	hostName  string
	addresses []string
	// answered is whether the agent of a running virtual machine replied.
	answered bool
}

type networkInterface struct {
	Name      string `json:"name"`
	MAC       string `json:"hardware-address"`
	Addresses []struct {
		Address string `json:"ip-address"`
	} `json:"ip-addresses"`
}

// inside asks a guest its host name and addresses. A virtual machine answers only through its agent; without one nothing is guessed.
func (c *client) inside(ctx context.Context, g *resource, conf *guestConfig, mayAskAgent bool) (inside, error) {
	var out inside
	if conf.Template || g.Template {
		return out, nil
	}
	running := g.Status == "running"
	if g.Type == kindCT {
		// Proxmox writes the part before the first dot into the container.
		out.hostName, _, _ = strings.Cut(conf.Hostname, ".")
		if !running {
			return out, nil
		}
		var list []networkInterface
		err := c.get(ctx, path("nodes", g.Node, g.Type, g.id(), "interfaces"), nil, &list)
		out.addresses = ownAddresses(list, conf.macs)
		return out, unlessRefused(err)
	}
	if !running || !conf.agentEnabled() || !mayAskAgent {
		return out, nil
	}
	var name struct {
		Result struct {
			HostName string `json:"host-name"`
		} `json:"result"`
	}
	agent := path("nodes", g.Node, g.Type, g.id(), "agent")
	if err := c.get(ctx, agent+"/get-host-name", nil, &name); err != nil {
		return out, unlessRefused(err)
	}
	out.answered, out.hostName = true, name.Result.HostName
	var list struct {
		Result []networkInterface `json:"result"`
	}
	err := c.get(ctx, agent+"/network-get-interfaces", nil, &list)
	out.addresses = ownAddresses(list.Result, conf.macs)
	return out, unlessRefused(err)
}

// unlessRefused forgives an answer that is an error: a guest that is starting, or whose agent isn't installed, has nothing to say, which is not a failed read of Proxmox.
func unlessRefused(err error) error {
	var e *apiError
	if errors.As(err, &e) {
		return nil
	}
	return err
}

// ownAddresses keeps the IPv4 addresses of the guest's own network cards. The networks Docker or a VPN make inside it are not where it is reached, and IPv6 addresses change by themselves.
func ownAddresses(list []networkInterface, macs []string) []string {
	var out []string
	for _, i := range list {
		if !slices.Contains(macs, strings.ToLower(i.MAC)) {
			continue
		}
		for _, a := range i.Addresses {
			if ip := net.ParseIP(a.Address).To4(); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				out = append(out, ip.String())
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
