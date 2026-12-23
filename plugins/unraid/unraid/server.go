package unraid

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
)

// The structs here hold every field the plugin reads.

const (
	// Unraid says how big a disk is in blocks of 1,024 bytes, and everything about file systems and shares in kB.
	diskBlock = 1024
	kilobyte  = 1000

	roleParity = "parity"
	roleData   = "data"
	rolePool   = "pool"
	roleBoot   = "boot"
)

type disk struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Rotational *bool  `json:"rotational"`
	Size       count  `json:"size"`
	Temp       count  `json:"temp"`
	Errors     count  `json:"numErrors"`
	FileSystem string `json:"fsType"`
	FSSize     count  `json:"fsSize"`
	FSFree     count  `json:"fsFree"`
	FSUsed     count  `json:"fsUsed"`
	// Critical is the percentage Unraid warns at, when it was set for this disk.
	Critical count `json:"critical"`
	Spinning *bool `json:"isSpinning"`

	role string
}

// pool is the name of the pool a disk is in. Unraid numbers the disks of a pool from the second on, and no pool's name ends in a number.
func (d *disk) pool() string {
	if d.role != rolePool {
		return ""
	}
	return strings.TrimRight(d.Name, "0123456789")
}

type array struct {
	State    string  `json:"state"`
	Parities []*disk `json:"parities"`
	Data     []*disk `json:"disks"`
	Pools    []*disk `json:"caches"`
	Boot     *disk   `json:"boot"`
	Check    struct {
		Status   string `json:"status"`
		Date     string `json:"date"`
		Progress count  `json:"progress"`
	} `json:"parityCheckStatus"`

	all []*disk
}

// parityCheck is one line of the history, the newest first.
type parityCheck struct {
	Date     string `json:"date"`
	Duration count  `json:"duration"`
	Status   string `json:"status"`
	Errors   count  `json:"errors"`
}

// facts are what Unraid itself goes by to say whether its disks are there and mounted. The state of the array alone says STARTED too early and may say STOPPED on a server that has only pools.
type facts struct {
	State       string `json:"fsState"`
	Mode        string `json:"startMode"`
	Unmountable count  `json:"fsNumUnmountable"`
	Disabled    count  `json:"mdNumDisabled"`
	Missing     count  `json:"mdNumMissing"`
}

// share is a folder that can lie on several disks. Free and Used are those of all the disks it may use: Unraid doesn't say how much a share itself holds.
type share struct {
	Name string `json:"name"`
	Free count  `json:"free"`
	Used count  `json:"used"`
}

type port struct {
	IP      string `json:"ip"`
	Private count  `json:"privatePort"`
	Public  count  `json:"publicPort"`
	Type    string `json:"type"`
}

type container struct {
	Names     []string          `json:"names"`
	Image     string            `json:"image"`
	State     string            `json:"state"`
	Status    string            `json:"status"`
	AutoStart bool              `json:"autoStart"`
	Ports     []port            `json:"ports"`
	Mounts    []json.RawMessage `json:"mounts"`
	// Update is nil when Unraid doesn't know.
	Update *bool `json:"isUpdateAvailable"`

	name string
	// folders are the folders of the server the container has.
	folders []string
}

type vm struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// gap is a part that could not be read, and why.
type gap struct {
	part part
	why  trouble
	// array is the state of the array when it isn't started, so what Unraid says of the part is not to be trusted. unsure is set when that state is not known.
	array  string
	unsure bool
}

func (g gap) String() string {
	switch {
	case g.array != "":
		return fmt.Sprintf("the %s can't be read while the array is %s", g.part.what(), g.array)
	case g.unsure:
		return fmt.Sprintf("the list of %s isn't certain, because %s", g.part.what(), gap{part: partState, why: g.why})
	case g.why == denied:
		return fmt.Sprintf("the key may not read the %s, which needs the right to read %s", g.part.what(), g.part.right())
	case g.why == off && g.part == partContainers:
		return "the containers can't be read, because Docker isn't running on the server"
	case g.why == off && g.part == partVMs:
		return "the virtual machines can't be read, because VM Manager isn't running on the server"
	case g.why == missing:
		return fmt.Sprintf("the %s can't be read, because this Unraid doesn't have what the plugin asks for. It needs version 7.2 or later", g.part.what())
	}
	return fmt.Sprintf("the %s can't be read, because Unraid answered with an error", g.part.what())
}

// server is what was read of one Unraid server.
type server struct {
	name    string
	version string
	api     string

	// array is nil when it was not read, and so are facts and history.
	array      *array
	facts      *facts
	history    []parityCheck
	shares     []share
	containers []*container
	vms        []vm

	asked []part
	left  map[part]bool
	gaps  []gap
}

// has says whether a part was read.
func (s *server) has(p part) bool {
	return slices.Contains(s.asked, p) && !slices.ContainsFunc(s.gaps, func(g gap) bool { return g.part == p })
}

// gather reads the server's name and the parts asked for that the config doesn't leave out. A part Unraid gives no answer for becomes a gap, and any other failure ends the read.
func gather(ctx context.Context, c *client, config *Config, parts ...part) (*server, error) {
	s := &server{left: map[part]bool{}}
	if err := s.readServer(ctx, c); err != nil {
		return nil, err
	}
	var mu sync.Mutex
	group, ctx := errgroup.WithContext(ctx)
	read := map[part]func(context.Context, *client) error{
		partDisks: s.readArray, partShares: s.readShares, partContainers: s.readContainers, partVMs: s.readVMs, partState: s.readState,
	}
	if slices.ContainsFunc(parts, func(p part) bool { return (p == partDisks || p == partShares) && !config.leavesOut(p) }) {
		parts = append(slices.Clone(parts), partState)
	}
	for _, p := range parts {
		if config.leavesOut(p) {
			s.left[p] = true
			continue
		}
		s.asked = append(s.asked, p)
		group.Go(func() error {
			err := read[p](ctx, c)
			w, known := why(err)
			if !known {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			s.gaps = append(s.gaps, gap{part: p, why: w})
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	s.doubtShares()
	slices.SortFunc(s.gaps, func(a, b gap) int { return cmp.Compare(a.part, b.part) })
	return s, nil
}

// doubtShares turns the shares into a gap unless the array is known to be started, since they are on it and Unraid lists none while it isn't.
func (s *server) doubtShares() {
	if !s.has(partShares) {
		return
	}
	g := gap{part: partShares}
	if s.facts == nil {
		g.unsure, g.why = true, s.gaps[slices.IndexFunc(s.gaps, func(g gap) bool { return g.part == partState })].why
	} else if g.array = s.arrayWords(); g.array == started {
		return
	}
	s.shares = nil
	s.gaps = append(s.gaps, g)
}

// started is the only state in words in which the disks are mounted.
const started = "started"

// arrayWords says what state the array is in, as Unraid's own page does.
func (s *server) arrayWords() string {
	words, onlyPools := started, true
	if s.array != nil {
		words, onlyPools = stateWords(s.array.State), len(s.array.Parities)+len(s.array.Data) == 0
	}
	if s.facts == nil {
		// STARTED comes too early, and a server with only pools may say STOPPED all the time.
		if words == started || onlyPools {
			return diskUnknown
		}
		return words
	}
	switch state := plain(s.facts.State); state {
	case started:
		if s.facts.Mode == "Maintenance" {
			return "in maintenance mode"
		}
		if onlyPools {
			return started
		}
		return words
	case "stopped":
		if words == started {
			return state
		}
		return words
	default:
		return state
	}
}

func (s *server) readServer(ctx context.Context, c *client) error {
	var out struct {
		Info struct {
			OS struct {
				HostName string `json:"hostname"`
			} `json:"os"`
			Versions struct {
				Core struct {
					Unraid string `json:"unraid"`
					API    string `json:"api"`
				} `json:"core"`
			} `json:"versions"`
		} `json:"info"`
	}
	err := c.ask(ctx, askServer, &out)
	if w, known := why(err); known {
		return errors.New(gap{part: partServer, why: w}.String())
	}
	if err != nil {
		return err
	}
	if s.name = strings.TrimSpace(out.Info.OS.HostName); s.name == "" {
		return errors.New("Unraid doesn't say the server's name. If it has just started, try again in a minute") //nolint:staticcheck // a sentence that starts with a name
	}
	s.version, s.api = out.Info.Versions.Core.Unraid, out.Info.Versions.Core.API
	return nil
}

func (s *server) readArray(ctx context.Context, c *client) error {
	var out struct {
		Array *array `json:"array"`
	}
	if err := c.ask(ctx, askArray, &out); err != nil {
		return err
	}
	a := out.Array
	if a == nil || a.State == "" || a.Parities == nil || a.Data == nil || a.Pools == nil {
		return &noAnswer{failed}
	}
	add := func(role string, disks ...*disk) error {
		for _, d := range disks {
			if d == nil || d.Name == "" {
				return &noAnswer{failed}
			}
			d.role = role
			a.all = append(a.all, d)
		}
		return nil
	}
	if err := errors.Join(add(roleParity, a.Parities...), add(roleData, a.Data...), add(rolePool, a.Pools...)); err != nil {
		return err
	}
	if a.Boot != nil {
		if err := add(roleBoot, a.Boot); err != nil {
			return err
		}
	}
	s.array = a
	return nil
}

func (s *server) readState(ctx context.Context, c *client) error {
	var out struct {
		Vars *facts `json:"vars"`
	}
	if err := c.ask(ctx, askState, &out); err != nil {
		return err
	}
	if out.Vars == nil || out.Vars.State == "" || !out.Vars.Disabled.known || !out.Vars.Missing.known {
		return &noAnswer{failed}
	}
	s.facts = out.Vars
	return nil
}

// readHistory reads the past parity checks. Unraid answers with an error when there was none yet.
func (s *server) readHistory(ctx context.Context, c *client) error {
	var out struct {
		History []parityCheck `json:"parityHistory"`
	}
	err := c.ask(ctx, askHistory, &out)
	if _, known := why(err); known {
		return nil
	}
	// A line without a date is what Unraid makes of an empty file.
	s.history = slices.DeleteFunc(out.History, func(p parityCheck) bool { return p.Date == "" })
	return err
}

func (s *server) readShares(ctx context.Context, c *client) error {
	var out struct {
		Shares []share `json:"shares"`
	}
	if err := c.ask(ctx, askShares, &out); err != nil {
		return err
	}
	if out.Shares == nil {
		return &noAnswer{failed}
	}
	for _, sh := range out.Shares {
		switch {
		case sh.Name == "":
			return &noAnswer{failed}
		// Unraid also lists each disk that is shared as a whole, which is catalogued as a disk.
		case !wholeDisk.MatchString(sh.Name):
			// Unraid writes 0 for a number it can't work out, and no disk is both empty and full.
			if sh.Free.n == 0 && sh.Used.n == 0 {
				sh.Free, sh.Used = count{}, count{}
			}
			s.shares = append(s.shares, sh)
		}
	}
	slices.SortFunc(s.shares, func(a, b share) int { return cmp.Compare(a.Name, b.Name) })
	return nil
}

var wholeDisk = regexp.MustCompile(`^disk[0-9]+$`)

func (c *client) containers(ctx context.Context, question string) ([]*container, error) {
	var out struct {
		Docker *struct {
			Containers []*container `json:"containers"`
		} `json:"docker"`
	}
	if err := c.ask(ctx, question, &out); err != nil {
		return nil, err
	}
	if out.Docker == nil || out.Docker.Containers == nil {
		return nil, &noAnswer{failed}
	}
	for _, d := range out.Docker.Containers {
		if d == nil {
			return nil, &noAnswer{failed}
		}
		for _, name := range d.Names {
			// A container that is linked to another has further names, with that one's name in front.
			if name = strings.TrimPrefix(name, "/"); name != "" && !strings.Contains(name, "/") {
				d.name = name
				break
			}
		}
		if d.name == "" {
			return nil, &noAnswer{failed}
		}
		for _, raw := range d.Mounts {
			var m struct {
				Type   string `json:"Type"`
				Source string `json:"Source"`
			}
			if json.Unmarshal(raw, &m) == nil && m.Type == "bind" && m.Source != "" {
				d.folders = append(d.folders, path.Clean(m.Source))
			}
		}
	}
	return out.Docker.Containers, nil
}

func (s *server) readContainers(ctx context.Context, c *client) error {
	all, err := c.containers(ctx, askContainers)
	if err != nil {
		return err
	}
	// Without the updates everything else still stands.
	updates, err := c.containers(ctx, askUpdates)
	if _, known := why(err); err != nil && !known {
		return err
	}
	for _, u := range updates {
		for _, d := range all {
			if d.name == u.name {
				d.Update = u.Update
			}
		}
	}
	// The Docker plugin names them in this order, which decides which of Web and web gets the plain name.
	slices.SortFunc(all, func(a, b *container) int { return cmp.Compare(a.name, b.name) })
	s.containers = all
	return nil
}

func (s *server) readVMs(ctx context.Context, c *client) error {
	var out struct {
		VMs *struct {
			Domains []vm `json:"domains"`
		} `json:"vms"`
	}
	if err := c.ask(ctx, askVMs, &out); err != nil {
		return err
	}
	if out.VMs == nil || out.VMs.Domains == nil {
		return &noAnswer{failed}
	}
	for _, v := range out.VMs.Domains {
		if v.Name == "" {
			return &noAnswer{failed}
		}
	}
	s.vms = out.VMs.Domains
	slices.SortFunc(s.vms, func(a, b vm) int { return cmp.Compare(a.Name, b.Name) })
	return nil
}
