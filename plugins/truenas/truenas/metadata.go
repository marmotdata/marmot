package truenas

// The structs here are both the metadata of the assets and its documentation, so the two cannot differ.

// SystemFields are the metadata of a TrueNAS server.
type SystemFields struct {
	Version    string   `json:"version,omitempty" metadata:"version" description:"Version of TrueNAS"`
	HostName   string   `json:"hostname,omitempty" metadata:"hostname" description:"Host name in lower case and without its domain"`
	Addresses  []string `json:"addresses,omitempty" metadata:"addresses" description:"IPv4 addresses of the server"`
	Hardware   string   `json:"hardware,omitempty" metadata:"hardware" description:"Product name the maker of the machine gave it"`
	CPUModel   string   `json:"cpu_model,omitempty" metadata:"cpu_model" description:"Model of the processor"`
	Memory     int64    `json:"memory_bytes,omitempty" metadata:"memory_bytes" description:"Memory of the machine in bytes"`
	ECC        bool     `json:"ecc_memory" metadata:"ecc_memory" description:"Whether the memory corrects errors by itself"`
	Credential string   `json:"credential_warning,omitempty" metadata:"credential_warning" description:"What Marmot's API key can do beyond reading, and what to do about it. Empty when it can only read"`
}

// PoolFields are the metadata of a pool.
type PoolFields struct {
	Status   string `json:"status,omitempty" metadata:"status" description:"State of the pool, such as ONLINE, DEGRADED or FAULTED"`
	Healthy  bool   `json:"healthy" metadata:"healthy" description:"Whether TrueNAS finds nothing wrong with the pool"`
	Layout   string `json:"layout,omitempty" metadata:"layout" description:"How the disks that hold the data are grouped, such as RAIDZ2 of 6 disks"`
	LastScan string `json:"last_scan,omitempty" metadata:"last_scan" description:"When all data was last checked or rebuilt, and how many errors that found"`
	Path     string `json:"path,omitempty" metadata:"path" description:"Folder the pool is mounted at"`
}

// DatasetFields are the metadata of a dataset or volume.
type DatasetFields struct {
	Kind           string   `json:"dataset_type,omitempty" metadata:"dataset_type" description:"FILESYSTEM for a folder of files, or VOLUME for a virtual disk"`
	Path           string   `json:"path,omitempty" metadata:"path" description:"Folder the dataset is mounted at"`
	Schedules      []string `json:"snapshot_schedules,omitempty" metadata:"snapshot_schedules" description:"When TrueNAS takes snapshots of it and how long it keeps them. Missing when no active task does"`
	ReplicatedTo   []string `json:"replicated_to,omitempty" metadata:"replicated_to" description:"Datasets an active replication task copies it to"`
	ReplicatedFrom []string `json:"replicated_from,omitempty" metadata:"replicated_from" description:"Datasets an active replication task copies into it"`
	Quota          int64    `json:"quota_bytes,omitempty" metadata:"quota_bytes" description:"Most space it may use in bytes, with everything below it"`
	OwnQuota       int64    `json:"own_quota_bytes,omitempty" metadata:"own_quota_bytes" description:"Most space its own data may use in bytes, without snapshots and what is below it"`
	VolumeSize     int64    `json:"volume_size_bytes,omitempty" metadata:"volume_size_bytes" description:"Size of the virtual disk in bytes"`
	Encrypted      bool     `json:"encrypted" metadata:"encrypted" description:"Whether the data is encrypted"`
	Locked         bool     `json:"locked" metadata:"locked" description:"Whether it is encrypted and nobody entered the key since the server started, so its data can't be used"`
	ReadOnly       bool     `json:"read_only" metadata:"read_only" description:"Whether nothing can be written to it"`
}

// DiskFields are the metadata of a disk.
type DiskFields struct {
	Device   string `json:"device,omitempty" metadata:"device" description:"Name of the disk in the system, such as sda. It can change when the server restarts"`
	Serial   string `json:"serial,omitempty" metadata:"serial" description:"Serial number on the disk's label"`
	Model    string `json:"model,omitempty" metadata:"model" description:"Model of the disk"`
	Kind     string `json:"disk_type,omitempty" metadata:"disk_type" description:"Kind of disk, such as HDD or SSD"`
	Size     int64  `json:"capacity_bytes,omitempty" metadata:"capacity_bytes" description:"Capacity in bytes"`
	Rotation int    `json:"rotation_rpm,omitempty" metadata:"rotation_rpm" description:"Turns per minute of a hard disk"`
	Bus      string `json:"bus,omitempty" metadata:"bus" description:"How the disk is connected"`
	Pool     string `json:"pool,omitempty" metadata:"pool" description:"Pool the disk belongs to, and empty when it is free"`
}

// ShareFields are the metadata of a share.
type ShareFields struct {
	Protocol string   `json:"protocol" metadata:"protocol" description:"SMB or NFS"`
	Path     string   `json:"path,omitempty" metadata:"path" description:"Folder that is shared"`
	Enabled  bool     `json:"enabled" metadata:"enabled" description:"Whether the share is switched on"`
	Serving  bool     `json:"reachable" metadata:"reachable" description:"Whether the share is switched on, its service runs and its data is not locked"`
	ReadOnly bool     `json:"read_only" metadata:"read_only" description:"Whether clients can only read"`
	Purpose  string   `json:"purpose,omitempty" metadata:"purpose" description:"Preset an SMB share uses, such as TIMEMACHINE_SHARE"`
	Clients  []string `json:"allowed_clients,omitempty" metadata:"allowed_clients" description:"Networks and machines that may mount an NFS share. Missing when any may"`
}

// AppFields are the metadata of an app.
type AppFields struct {
	State        string   `json:"state,omitempty" metadata:"state" description:"State TrueNAS reports, such as RUNNING, STOPPED or CRASHED"`
	Version      string   `json:"version,omitempty" metadata:"version" description:"Version of the app in the TrueNAS catalog"`
	HumanVersion string   `json:"software_version,omitempty" metadata:"software_version" description:"Version of the software together with that of the app"`
	Upgrade      bool     `json:"upgrade_available" metadata:"upgrade_available" description:"Whether TrueNAS offers a newer version"`
	ImageUpdates bool     `json:"image_updates_available" metadata:"image_updates_available" description:"Whether there are newer images for its containers"`
	Custom       bool     `json:"custom_app" metadata:"custom_app" description:"Whether it is a custom app instead of one from the TrueNAS catalog"`
	Images       []string `json:"images,omitempty" metadata:"images" description:"Images its containers run. Known only while it runs"`
	Listens      []string `json:"listens,omitempty" metadata:"listens" description:"Ports of the server it answers on, as port and protocol. Known only while it runs"`
	Paths        []string `json:"paths,omitempty" metadata:"paths" description:"Folders of the pools it uses. Known only while it runs"`
}

// MachineFields are the metadata of a virtual machine or an LXC container.
type MachineFields struct {
	State     string   `json:"state,omitempty" metadata:"state" description:"State TrueNAS reports, such as RUNNING or STOPPED"`
	AutoStart bool     `json:"start_at_boot" metadata:"start_at_boot" description:"Whether TrueNAS starts it when the server starts"`
	CPUs      int      `json:"cpus,omitempty" metadata:"cpus" description:"Number of processors a virtual machine has"`
	MemoryMiB int64    `json:"memory_mib,omitempty" metadata:"memory_mib" description:"Memory it may use in MiB, and empty when a container may use all"`
	Paths     []string `json:"paths,omitempty" metadata:"paths" description:"Virtual disks and folders of the server it uses"`
}
