package dockerproxy

import "strings"

// These are the fields that leave the filter. Docker's answers hold more, some of it secret: environment values, commands, volume options with passwords, proxy addresses. A field that is not named here is dropped, so a new one in a later Docker is too.

type versionInfo struct {
	Version       string
	APIVersion    string `json:"ApiVersion"`
	MinAPIVersion string
	Os            string
	Arch          string
	KernelVersion string
}

type hostInfo struct {
	ID                string
	Name              string
	ServerVersion     string
	OperatingSystem   string
	OSType            string
	Architecture      string
	KernelVersion     string
	Driver            string
	CgroupVersion     string
	SecurityOptions   []string
	NCPU              int64
	MemTotal          int64
	Containers        int64
	ContainersRunning int64
	ContainersPaused  int64
	ContainersStopped int64
	Images            int64
}

type containerSummary struct {
	ID              string `json:"Id"`
	Names           []string
	Image           string
	ImageID         string
	Created         int64
	State           string
	Status          string
	Labels          labels
	Ports           []summaryPort
	Mounts          []mount
	NetworkSettings struct{ Networks map[string]endpoint }
}

type summaryPort struct {
	IP          string `json:",omitempty"`
	PrivatePort int
	PublicPort  int `json:",omitempty"`
	Type        string
}

type mount struct {
	Type        string
	Name        string `json:",omitempty"`
	Source      string
	Destination string
	Driver      string `json:",omitempty"`
	Mode        string
	RW          bool
}

type endpoint struct {
	NetworkID string
	IPAddress string
	Aliases   []string
}

type containerDetail struct {
	ID           string `json:"Id"`
	Name         string
	Created      string
	Image        string
	RestartCount int64
	State        struct {
		Status     string
		Running    bool
		Paused     bool
		Restarting bool
		OOMKilled  bool
		Dead       bool
		ExitCode   int
		Error      string
		StartedAt  string
		FinishedAt string
		Health     *health `json:",omitempty"`
	}
	Config struct {
		Image  string
		Tty    bool
		Env    []string
		Labels labels
	}
	HostConfig struct {
		NetworkMode string
		PidMode     string
		Privileged  bool
		// Docker deletes such a container when it stops, so whoever stops one has to see this first.
		AutoRemove    bool
		RestartPolicy struct {
			Name              string
			MaximumRetryCount int
		}
		// A stopped container names its published ports only here.
		PortBindings map[string][]portBinding
	}
	Mounts          []mount
	NetworkSettings struct {
		Networks map[string]endpoint
		Ports    map[string][]portBinding
	}
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string
}

// health leaves out what the check printed: Docker cuts that text at 4 KiB, and a value cut in half can no longer be found and removed.
type health struct {
	Status        string
	FailingStreak int
	Log           []struct {
		Start    string
		End      string
		ExitCode int
	}
}

// clean keeps the names of the environment variables only, and puts a fixed reason in place of Docker's error.
func (c *containerDetail) clean() {
	names := []string{}
	for _, entry := range c.Config.Env {
		name, value, set := strings.Cut(entry, "=")
		// The last line of a pasted key ends in "=" or "==", so it looks like a variable whose value is empty or starts with "=". An empty one still passes with a "_" or "." in its name, which the base64 of keys has not.
		value = strings.TrimSpace(value)
		keyEnd := strings.HasPrefix(value, "=") || value == "" && !strings.ContainsAny(name, "_.")
		if set && !keyEnd && variable.MatchString(name) {
			names = append(names, name)
		}
	}
	c.Config.Env = names
	c.State.Error = reason(c.State.Error)
}

// variable is what the name of a variable looks like: words joined by "_", or by "." as Elasticsearch has them, each in one case or in CamelCase. An entry can also be a line of a key or a file that somebody pasted, and its letters come in no such order.
var variable = whole(`_*(?:[A-Z][A-Z0-9]*|[a-z][a-z0-9]*|` + camel + `)(?:[_.]+(?:[A-Z0-9]+|[a-z0-9]+|` + camel + `))*_*`)

const camel = `[a-z]*(?:[A-Z][a-z]+)+[0-9]*`

// reason never repeats Docker's text: that quotes the container's settings, whole, split or rewritten, so no replacing of known values makes it safe.
func reason(text string) string {
	if text == "" {
		return ""
	}
	for _, known := range []struct{ part, reason string }{
		{"port is already allocated", "a port it publishes is already in use"},
		{"address already in use", "a port it publishes is already in use"},
		{"unable to find user", "its user does not exist in the image"},
		{"unable to find group", "its group does not exist in the image"},
		{"exec: ", "its command could not be run"},
		{"error mounting", "a mount failed"},
		{"failed to mount", "a mount failed"},
	} {
		if strings.Contains(text, known.part) {
			return known.reason
		}
	}
	return "Docker reported an error: run docker inspect on the host to read it"
}

type containerStats struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Read     string `json:"read"`
	PreRead  string `json:"preread"`
	NumProcs uint64 `json:"num_procs"`
	Pids     struct {
		Current uint64 `json:"current"`
		Limit   uint64 `json:"limit"`
	} `json:"pids_stats"`
	CPU    cpuStats `json:"cpu_stats"`
	PreCPU cpuStats `json:"precpu_stats"`
	Memory struct {
		Usage             uint64            `json:"usage"`
		Limit             uint64            `json:"limit"`
		Stats             map[string]uint64 `json:"stats"`
		PrivateWorkingSet uint64            `json:"privateworkingset,omitempty"`
	} `json:"memory_stats"`
	BlkIO struct {
		ServiceBytes []struct {
			Major uint64 `json:"major"`
			Minor uint64 `json:"minor"`
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

type cpuStats struct {
	Usage struct {
		Total uint64 `json:"total_usage"`
	} `json:"cpu_usage"`
	System uint64 `json:"system_cpu_usage"`
	Online uint32 `json:"online_cpus"`
}

type imageSummary struct {
	ID          string `json:"Id"`
	RepoTags    []string
	RepoDigests []string
	Created     int64
	Size        int64
	Labels      labels
}

type network struct {
	ID       string `json:"Id"`
	Name     string
	Created  string
	Driver   string
	Scope    string
	Internal bool
	Labels   labels
	IPAM     struct {
		Driver string
		Config []struct {
			Subnet  string
			Gateway string `json:",omitempty"`
		}
	}
}

type volumes struct {
	Volumes []struct {
		Name       string
		Driver     string
		Scope      string
		Mountpoint string
		CreatedAt  string
		Labels     labels
	}
	Warnings []warning `json:",omitempty"`
}

// warning says that Docker warned and not what of, because its text can hold what a driver answered, such as an address or a user.
type warning struct{}

func (*warning) UnmarshalJSON([]byte) error { return nil }

func (warning) MarshalJSON() ([]byte, error) {
	return []byte(`"Docker gave a warning, which its own log holds"`), nil
}

type event struct {
	Type   string
	Action string
	Actor  struct {
		ID         string
		Attributes map[string]string
	}
	Scope    string `json:"scope"`
	Time     int64  `json:"time"`
	TimeNano int64  `json:"timeNano"`
}
