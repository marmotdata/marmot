package unraid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	toolArray      = "array_status"
	toolContainers = "container_status"
	toolShares     = "share_usage"

	kindServer    pluginsdk.TargetKind = "unraid/server"
	kindContainer pluginsdk.TargetKind = "unraid/container"
	kindShare     pluginsdk.TargetKind = "unraid/share"

	toolTimeout = 20 * time.Second

	// Unraid's API doesn't say which limits were set, so these are the ones Unraid comes with, in degrees and per cent.
	hotDisk = 45
	hotSSD  = 60
	fullAt  = 90
)

// Tools is the plugin's tool manifest. Every tool here only reads.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	name := func(what string) []pluginsdk.ToolParam {
		return []pluginsdk.ToolParam{{Name: "name", Description: what, Type: pluginsdk.ParamString, MaxLength: 255}}
	}
	return []pluginsdk.ToolSpec{
		{
			Name: toolArray, Version: 1, Title: "Read the state of the array",
			Description:   "Returns whether the array of the Unraid server is started, what is wrong with it or its disks, the status, temperature and errors of each disk, and the last parity check. Use it for questions about failing, missing or hot disks and about parity. It says when Marmot can't tell, and it doesn't see SMART results, a disk missing from a pool or the health of a pool's file system.",
			Targets:       []pluginsdk.TargetKind{kindServer},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolContainers, Version: 1, Title: "Read the state of containers",
			Description:   "Returns the containers of the Unraid server with their state, whether they start by themselves and whether Unraid knows of an update, and what looks wrong, such as one that should be running and isn't. With a name it also returns the ports and shares of that container.",
			Targets:       []pluginsdk.TargetKind{kindServer, kindContainer},
			Params:        name("Name of one container. Leave it empty for all of them"),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolShares, Version: 1, Title: "Read how full shares and disks are",
			Description:   "Returns for each share of the Unraid server the space left on the disks it may use, how full those disks are and which containers have a folder of it or can reach it, and how full each disk is. The fullest come first. Unraid doesn't say how much a share itself holds.",
			Targets:       []pluginsdk.TargetKind{kindServer, kindShare},
			Params:        name("Name of one share. Leave it empty for all shares and disks"),
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

// PlanTool refuses, because a read has no plan.
func (s *Source) PlanTool(_ context.Context, _ pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Errorf(codes.InvalidArgument, "%s only reads, so there is nothing to plan", req.Tool)
}

// ExecuteTool runs a read. Unlike a run it goes on without a part it can do without, and says so.
func (s *Source) ExecuteTool(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if _, err := pluginsdk.CheckToolRequest(s.Tools(), req, true); err != nil {
		return nil, err
	}
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	c := newClient(ctx, config)
	defer c.close()

	needs, more, kind := partDisks, []part(nil), kindServer
	name := strings.TrimSpace(req.StringParam("name"))
	switch req.Tool {
	case toolContainers:
		needs = partContainers
		if name != "" {
			more, kind = []part{partShares, partDisks}, kindContainer
		}
	case toolShares:
		needs, more = partShares, []part{partDisks, partContainers}
		if name != "" {
			kind = kindShare
		}
	}
	h, err := gather(ctx, c, config, append([]part{needs}, more...)...)
	if err != nil {
		return nil, wireError(err)
	}
	if !h.has(needs) {
		return nil, status.Error(codes.FailedPrecondition, h.reason(needs))
	}

	result := &pluginsdk.ToolResult{Target: name, TargetKind: kind}
	if name == "" {
		result.Target = h.name
	}
	var out any
	switch req.Tool {
	case toolArray:
		if len(h.array.Parities) > 0 {
			if err := h.readHistory(ctx, c); err != nil {
				return nil, wireError(err)
			}
		}
		out, result.Summary = h.arrayStatus()
	case toolContainers:
		out, result.Summary, err = h.containerStatus(name)
	case toolShares:
		out, result.Summary, err = h.shareUsage(name)
	}
	if err != nil {
		return nil, err
	}
	if result.Output, err = json.Marshal(out); err != nil {
		return nil, fmt.Errorf("encoding the read: %w", err)
	}
	// People and app templates pick the names of shares and containers, so no answer is trusted.
	result.Untrusted = true
	return result, nil
}

func wireError(err error) error {
	switch {
	case errors.Is(err, errKey):
		return status.Error(codes.Unauthenticated, err.Error())
	case errors.Is(err, errTooMany):
		return status.Error(codes.ResourceExhausted, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	return err
}

// reason says why a part was not read.
func (s *server) reason(p part) string {
	for _, g := range s.gaps {
		if g.part == p {
			return g.String()
		}
	}
	return "the " + p.what() + " are left out in the plugin's settings"
}

// notRead names the parts an answer is without.
func (s *server) notRead() []string {
	var out []string
	for _, p := range append(slices.Clone(optionalParts), partState) {
		if s.left[p] || slices.Contains(s.asked, p) && !s.has(p) {
			out = append(out, s.reason(p))
		}
	}
	return out
}

const (
	answerProblems = "problems found"
	answerNone     = "no problem found"
	answerUnknown  = "unknown"
)

type diskAnswer struct {
	Name        string   `json:"name"`
	Role        string   `json:"role"`
	Status      string   `json:"status"`
	Temperature string   `json:"temperature"`
	Errors      *float64 `json:"errors"`
}

type parityAnswer struct {
	Disks     int      `json:"disks"`
	Now       string   `json:"now,omitempty"`
	LastDate  string   `json:"last_check,omitempty"`
	LastState string   `json:"last_check_result,omitempty"`
	Errors    *float64 `json:"last_check_errors,omitempty"`
}

type arrayAnswer struct {
	Server   string       `json:"server"`
	Answer   string       `json:"answer"`
	State    string       `json:"array"`
	Problems []string     `json:"problems"`
	NotKnown []string     `json:"not_known"`
	Parity   parityAnswer `json:"parity"`
	Disks    []diskAnswer `json:"disks"`
	NotRead  []string     `json:"not_read,omitempty"`
}

func (s *server) arrayStatus() (*arrayAnswer, string) {
	a := s.array
	out := &arrayAnswer{Server: s.name, State: s.arrayWords(), Problems: []string{}, NotKnown: []string{}, Disks: []diskAnswer{}, NotRead: s.notRead()}
	// unsure is set by what is missing to rule a problem out.
	unsure := false
	doubt := func(format string, args ...any) {
		unsure = true
		out.NotKnown = append(out.NotKnown, fmt.Sprintf(format, args...))
	}
	problem := func(format string, args ...any) { out.Problems = append(out.Problems, fmt.Sprintf(format, args...)) }

	if out.State != started && out.State != diskUnknown {
		problem("The array is %s", out.State)
	}
	listed := 0
	for _, d := range a.all {
		words := diskWords(d.Status)
		answer := diskAnswer{Name: d.Name, Role: d.role, Status: words}
		switch d.Status {
		case diskOK:
		case "":
			doubt("Unraid doesn't say the status of %s", d.Name)
		default:
			problem("%s is %s", d.Name, words)
		}
		if strings.Contains(d.Status, "DSBL") && (d.role == roleParity || d.role == roleData) {
			listed++
		}
		if d.Errors.known {
			answer.Errors = &d.Errors.n
			if d.Errors.n > 0 {
				problem("%s has %.0f errors", d.Name, d.Errors.n)
			}
		} else {
			doubt("Unraid doesn't say how many errors %s has", d.Name)
		}
		hot, limit := d.hot()
		switch {
		case d.Temp.known:
			answer.Temperature = fmt.Sprintf("%.0f °C", d.Temp.n)
			if hot {
				problem("%s is at %.0f °C, and Unraid warns from %d °C unless you changed that", d.Name, d.Temp.n, limit)
			}
		case d.Spinning != nil && !*d.Spinning:
			answer.Temperature = "not measured while the disk is at rest"
		default:
			answer.Temperature = diskUnknown
			// A USB stick has no temperature.
			if d.role != roleBoot {
				out.NotKnown = append(out.NotKnown, "Unraid doesn't say the temperature of "+d.Name)
			}
		}
		out.Disks = append(out.Disks, answer)
	}
	if n, known := s.hiddenDisks(listed); !known {
		doubt("Marmot can't see Unraid's counts of missing disks, which its list leaves out, and of disks it can't mount")
	} else if n > 0 {
		problem("%s missing or disabled and not in Unraid's list", plural(n, "disk of the array is", "disks of the array are"))
	}
	s.mounts(out.State == started, problem, doubt)
	s.parity(out, problem, doubt)
	out.NotKnown = append(out.NotKnown, poolLimit)

	summary := ""
	switch {
	case len(out.Problems) > 0:
		out.Answer, summary = answerProblems, strings.Join(first(out.Problems, 5), ". ")
	case unsure:
		out.Answer, summary = answerUnknown, "No problem in what Marmot sees, but it can't rule one out: "+strings.Join(first(out.NotKnown, 5), ". ")
	default:
		out.Answer, summary = answerNone, "The array is started, and Unraid reports no problem with it or the disks it lists. "+poolLimit
	}
	if len(a.Parities) == 0 && len(a.Data) > 0 {
		summary += ". Unraid lists no parity disk, so what is on a disk is lost when it fails. If there was one, it is missing"
	}
	if out.Parity.LastState == "cancelled" {
		summary += ". The last parity check was cancelled"
	}
	return out, summary
}

// poolLimit is said with every answer, since no answer may pass for one about this.
const poolLimit = "Unraid's API leaves out a disk that is missing from a pool, so look at Unraid's Main page for that"

// mounts finds disks whose files can't be reached. Unraid gives only their number, and such a disk has no size of its file system.
func (s *server) mounts(started bool, problem, doubt func(string, ...any)) {
	if !started || s.facts == nil {
		return
	}
	bare := s.withoutSize()
	switch n := s.facts.Unmountable; {
	case !n.known:
		doubt("Unraid doesn't say whether there are disks it can't mount")
	case n.n > 0:
		text := "Unraid can't mount " + plural(int(n.n), "disk, so the files on it can't be reached", "disks, so the files on them can't be reached")
		if len(bare) > 0 {
			text += ". Those without a file system Marmot can see: " + strings.Join(bare, ", ")
		}
		problem("%s", text)
	default:
		for _, d := range s.array.Data {
			if d.FSSize.n == 0 {
				doubt("Unraid doesn't say how big the file system of %s is, so it may not be mounted", d.Name)
			}
		}
	}
}

// withoutSize returns the data disks and pools that show no size of a file system. Of a pool only the first disk shows one.
func (s *server) withoutSize() []string {
	var out []string
	sized := map[string]bool{}
	for _, d := range s.array.Pools {
		sized[d.pool()] = sized[d.pool()] || d.FSSize.n > 0
	}
	for _, d := range s.array.Data {
		if d.FSSize.n == 0 {
			out = append(out, d.Name)
		}
	}
	for _, d := range s.array.Pools {
		if !sized[d.pool()] && !slices.Contains(out, d.pool()) {
			out = append(out, d.pool())
		}
	}
	return out
}

// hiddenDisks returns how many disks of the array Unraid counts as missing or disabled beyond the listed ones. Unraid counts each of the two places for parity as disabled while it is empty.
func (s *server) hiddenDisks(listed int) (int, bool) {
	if s.facts == nil {
		return 0, false
	}
	hidden := int(s.facts.Disabled.n) - listed - max(0, 2-len(s.array.Parities))
	return max(hidden, int(s.facts.Missing.n), 0), true
}

func (s *server) parity(out *arrayAnswer, problem, doubt func(string, ...any)) {
	out.Parity.Disks = len(s.array.Parities)
	if out.Parity.Disks == 0 {
		return
	}
	now := s.array.Check
	switch now.Status {
	case "RUNNING", "PAUSED":
		out.Parity.Now = "a check or rebuild is " + plain(now.Status)
		if now.Progress.known {
			out.Parity.Now += fmt.Sprintf(" at %.0f%%", now.Progress.n)
		}
	case "NEVER_RUN":
		out.Parity.Now = "Unraid knows of no parity check so far"
	}
	if len(s.history) == 0 {
		if now.Status != "NEVER_RUN" {
			doubt("Unraid doesn't say how the last parity check ended")
		}
		return
	}
	last := s.history[0]
	date, _, _ := strings.Cut(last.Date, "T")
	out.Parity.LastDate, out.Parity.LastState = date, plain(last.Status)
	on := ""
	if date != "" {
		on = " of " + date
	}
	if last.Status == "FAILED" {
		problem("The last parity check%s failed", on)
	}
	if !last.Errors.known {
		doubt("Unraid doesn't say how many errors the last parity check found")
		return
	}
	out.Parity.Errors = &last.Errors.n
	if last.Errors.n > 0 {
		problem("The last parity check%s found %.0f errors", on, last.Errors.n)
	}
}

// hot says whether a disk is at the temperature Unraid warns from, and what that is.
func (d *disk) hot() (bool, int) {
	limit := hotSSD
	if d.Rotational == nil || *d.Rotational {
		limit = hotDisk
	}
	return d.Temp.known && d.Temp.n >= float64(limit), limit
}

type containerAnswer struct {
	Name      string   `json:"name"`
	State     string   `json:"state"`
	Health    string   `json:"health,omitempty"`
	Status    string   `json:"status,omitempty"`
	Image     string   `json:"image"`
	AutoStart bool     `json:"starts_by_itself"`
	Update    string   `json:"update_available"`
	Ports     []string `json:"ports,omitempty"`
	Shares    []string `json:"shares,omitempty"`
	Above     []string `json:"reaches_all_shares_in,omitempty"`
}

type containersAnswer struct {
	Server     string            `json:"server"`
	Problems   []string          `json:"problems"`
	Containers []containerAnswer `json:"containers"`
	NotKnown   []string          `json:"not_known,omitempty"`
	NotRead    []string          `json:"not_read,omitempty"`
}

func (s *server) containerStatus(name string) (*containersAnswer, string, error) {
	out := &containersAnswer{Server: s.name, Problems: []string{}, Containers: []containerAnswer{}, NotRead: s.notRead()}
	var names []string
	running, updates, unknown := 0, 0, 0
	for _, c := range s.containers {
		names = append(names, c.name)
	}
	name = named(names, strings.TrimPrefix(name, "/"))
	for _, c := range s.containers {
		if name != "" && c.name != name {
			continue
		}
		state, health := c.state()
		answer := containerAnswer{Name: c.name, State: state, Health: health, Status: c.Status, Image: c.Image, AutoStart: c.AutoStart, Update: answerUnknown}
		if c.Update == nil {
			unknown++
		} else if answer.Update = "no"; *c.Update {
			answer.Update = "yes"
			updates++
		}
		if name != "" {
			answer.Ports, answer.Shares, answer.Above = c.published(), s.sharesOf(c), s.aboveShares(c)
		}
		switch state {
		case "running":
			running++
		case "paused":
		case "restarting":
			out.Problems = append(out.Problems, c.name+" keeps restarting")
		case "dead":
			out.Problems = append(out.Problems, c.name+" is dead: Docker could not remove it")
		default:
			if c.AutoStart {
				out.Problems = append(out.Problems, fmt.Sprintf("%s starts by itself with the server but is %s now", c.name, state))
			}
		}
		if health == "unhealthy" {
			out.Problems = append(out.Problems, c.name+" fails its own health check")
		}
		out.Containers = append(out.Containers, answer)
	}
	if unknown > 0 {
		out.NotKnown = append(out.NotKnown, "Whether there is an update for "+plural(unknown, "container", "containers")+". Unraid tells it from version 7.2.5 on, once it has checked for updates")
	}
	slices.SortStableFunc(out.Containers, func(a, b containerAnswer) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	if name != "" {
		if len(out.Containers) == 0 {
			return nil, "", notFound("container", name, names)
		}
		c := out.Containers[0]
		return out, c.Name + " is " + c.State + strings.TrimSuffix(", "+c.Health, ", "), nil
	}
	summary := fmt.Sprintf("%d of %s running", running, plural(len(out.Containers), "container is", "containers are"))
	if updates > 0 {
		summary += fmt.Sprintf(", %d with an update", updates)
	}
	if len(out.Problems) > 0 {
		summary += ". " + strings.Join(first(out.Problems, 5), ". ")
	}
	return out, summary, nil
}

// published returns the ports others on the network can use, once for each, since Docker lists them for IPv4 and IPv6.
func (c *container) published() []string {
	var out []string
	for _, p := range c.Ports {
		if !p.Public.known || p.Public.n == 0 {
			continue
		}
		text := fmt.Sprintf("%.0f:%.0f/%s", p.Public.n, p.Private.n, strings.ToLower(p.Type))
		if p.IP != "" && p.IP != "0.0.0.0" && p.IP != "::" {
			text = p.IP + ":" + text
		}
		if !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	slices.Sort(out)
	return out
}

type spaceAnswer struct {
	Name string   `json:"name"`
	Role string   `json:"role,omitempty"`
	Free string   `json:"free"`
	Full string   `json:"full"`
	Used []string `json:"used_by_containers,omitempty"`
	// Reach are the containers with a folder above the shares.
	Reach []string `json:"may_also_be_used_by_containers,omitempty"`

	percent float64
}

type sharesAnswer struct {
	Server   string        `json:"server"`
	Problems []string      `json:"problems"`
	Shares   []spaceAnswer `json:"shares"`
	Disks    []spaceAnswer `json:"disks,omitempty"`
	Note     string        `json:"note"`
	NotRead  []string      `json:"not_read,omitempty"`
}

func space(name string, used, free count) spaceAnswer {
	out := spaceAnswer{Name: name, Free: diskUnknown, Full: diskUnknown, percent: -1}
	if free.known {
		out.Free = size(free.n * kilobyte)
		if used.known && used.n+free.n > 0 {
			out.percent = 100 * used.n / (used.n + free.n)
			out.Full = fmt.Sprintf("%.0f%%", out.percent)
		}
	}
	return out
}

func (s *server) shareUsage(name string) (*sharesAnswer, string, error) {
	out := &sharesAnswer{Server: s.name, Problems: []string{}, Shares: []spaceAnswer{}, NotRead: s.notRead(), Note: "For a share, free and full are about all the disks it may use. Unraid doesn't say how much a share itself holds"}
	var names []string
	for _, sh := range s.shares {
		names = append(names, sh.Name)
	}
	name = named(names, name)
	for _, sh := range s.shares {
		if name != "" && sh.Name != name {
			continue
		}
		answer := space(sh.Name, sh.Used, sh.Free)
		for _, c := range s.containers {
			if slices.Contains(s.sharesOf(c), sh.Name) {
				answer.Used = append(answer.Used, c.name)
			} else if len(s.aboveShares(c)) > 0 {
				answer.Reach = append(answer.Reach, c.name)
			}
		}
		if answer.percent >= fullAt {
			out.Problems = append(out.Problems, fmt.Sprintf("The disks %s may use are %s full, with %s left", sh.Name, answer.Full, answer.Free))
		}
		out.Shares = append(out.Shares, answer)
	}
	if name != "" && len(out.Shares) == 0 {
		return nil, "", notFound("share", name, names)
	}
	if name == "" && s.array != nil {
		for _, d := range s.array.all {
			// Parity has no file system.
			if d.FSSize.n == 0 {
				continue
			}
			answer := space(d.Name, d.FSUsed, d.FSFree)
			answer.Role = d.role
			limit := float64(fullAt)
			if d.Critical.known {
				limit = d.Critical.n
			}
			if limit > 0 && answer.percent >= limit {
				out.Problems = append(out.Problems, fmt.Sprintf("%s is %s full, with %s left", d.Name, answer.Full, answer.Free))
			}
			out.Disks = append(out.Disks, answer)
		}
		for _, bare := range s.withoutSize() {
			out.Disks = append(out.Disks, spaceAnswer{Name: bare, Free: diskUnknown, Full: diskUnknown, percent: -1})
		}
	}
	for _, list := range [][]spaceAnswer{out.Shares, out.Disks} {
		slices.SortStableFunc(list, func(a, b spaceAnswer) int { return int(1000*b.percent) - int(1000*a.percent) })
	}
	summary := "Nothing is nearly full"
	switch {
	case name != "":
		sh := out.Shares[0]
		summary = fmt.Sprintf("%s has %s free, and the disks it may use are %s full", sh.Name, sh.Free, sh.Full)
	case len(out.Problems) > 0:
		summary = strings.Join(first(out.Problems, 5), ". ")
	case s.array == nil:
		summary = "No share is nearly full. Marmot couldn't see each disk"
	}
	var unsure []string
	for _, a := range slices.Concat(out.Shares, out.Disks) {
		if a.percent < 0 {
			unsure = append(unsure, a.Name)
		}
	}
	if len(unsure) > 0 {
		summary += ". Unraid doesn't say how full it is for " + strings.Join(first(unsure, 5), ", ")
	}
	return out, summary, nil
}

// named finds the name that was meant. Capitals count only between names that differ in nothing else.
func named(names []string, name string) string {
	if i := slices.IndexFunc(names, func(n string) bool { return strings.EqualFold(n, name) }); i >= 0 && !slices.Contains(names, name) {
		return names[i]
	}
	return name
}

func notFound(kind, name string, names []string) error {
	slices.Sort(names)
	if len(names) == 0 {
		return status.Errorf(codes.NotFound, "the server has no %s", kind)
	}
	return status.Errorf(codes.NotFound, "the server has no %s %q. It has %s", kind, name, strings.Join(first(names, 20), ", "))
}

func first(list []string, n int) []string {
	if len(list) > n {
		return append(slices.Clone(list[:n]), fmt.Sprintf("and %d more", len(list)-n))
	}
	return list
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// size writes bytes as disks are sold and Unraid shows them, in steps of 1,000.
func size(bytes float64) string {
	units := []string{"B", "kB", "MB", "GB", "TB", "PB"}
	i := 0
	for bytes >= 1000 && i < len(units)-1 {
		bytes, i = bytes/1000, i+1
	}
	if i < 2 || bytes >= 100 {
		return fmt.Sprintf("%.0f %s", bytes, units[i])
	}
	return fmt.Sprintf("%.1f %s", bytes, units[i])
}
