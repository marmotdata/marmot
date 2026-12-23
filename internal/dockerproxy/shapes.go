package dockerproxy

import (
	"cmp"
	"slices"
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
	}
	Mounts          []mount
	NetworkSettings struct {
		Networks map[string]endpoint
		Ports    map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string
		}
	}
}

type health struct {
	Status        string
	FailingStreak int
	Log           []struct {
		Start    string
		End      string
		ExitCode int
		Output   string
	}
}

// clean keeps the names of the environment variables only, and takes their values out of the two texts in which a program or Docker may repeat them.
func (c *containerDetail) clean() {
	var values []string
	for i, entry := range c.Config.Env {
		name, value, _ := strings.Cut(entry, "=")
		c.Config.Env[i] = name
		if len(value) >= shortestHidden {
			values = append(values, value)
		}
	}
	slices.SortFunc(values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	for _, value := range values {
		c.State.Error = strings.ReplaceAll(c.State.Error, value, "[removed]")
		if c.State.Health == nil {
			continue
		}
		for i := range c.State.Health.Log {
			c.State.Health.Log[i].Output = strings.ReplaceAll(c.State.Health.Log[i].Output, value, "[removed]")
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
