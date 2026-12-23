package dockerproxy

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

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
	Labels          map[string]string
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
	// Path and Args are read only to find them in the error, and clean empties them.
	Path  string   `json:",omitempty"`
	Args  []string `json:",omitempty"`
	State struct {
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
		Labels map[string]string
	}
	HostConfig struct {
		NetworkMode   string
		PidMode       string
		Privileged    bool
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

// clean keeps the names of the environment variables only, and takes their values and the command out of the error, where Docker repeats the command.
func (c *containerDetail) clean() {
	hidden := append([]string{c.Path}, c.Args...)
	c.Path, c.Args = "", nil
	for i, entry := range c.Config.Env {
		name, value, _ := strings.Cut(entry, "=")
		c.Config.Env[i] = name
		hidden = append(hidden, value)
	}
	// Docker quotes some of what it repeats, which changes how quotes and line breaks in it look.
	for _, value := range hidden {
		hidden = append(hidden, strings.Trim(strconv.Quote(value), `"`))
	}
	slices.SortFunc(hidden, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, value := range hidden {
		if len(value) >= shortestHidden {
			c.State.Error = strings.ReplaceAll(c.State.Error, value, "[removed]")
		}
	}
}

// shortestHidden spares values such as "1" and "on", which would blank out half of every text.
const shortestHidden = 4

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
	Labels      map[string]string
}

type network struct {
	ID       string `json:"Id"`
	Name     string
	Created  string
	Driver   string
	Scope    string
	Internal bool
	Labels   map[string]string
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
		Labels     map[string]string
	}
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
