package unraid

// The structs here are both the metadata of the assets and its documentation, so the two cannot differ.

// ServerFields are the metadata of a server.
type ServerFields struct {
	HostName   string `json:"hostname" metadata:"hostname" description:"Name of the server on your network"`
	Version    string `json:"unraid_version,omitempty" metadata:"unraid_version" description:"Version of Unraid"`
	API        string `json:"api_version,omitempty" metadata:"api_version" description:"Version of Unraid's API"`
	ArrayState string `json:"array_state,omitempty" metadata:"array_state" description:"State of the array, such as started or stopped"`
}

// DiskFields are the metadata of a disk.
type DiskFields struct {
	Role       string `json:"role" metadata:"role" description:"What the disk is for: parity, data, pool or boot"`
	Pool       string `json:"pool,omitempty" metadata:"pool" description:"Pool the disk is in, such as cache"`
	Status     string `json:"status" metadata:"status" description:"What Unraid says about the disk, such as in use, disabled or missing"`
	Kind       string `json:"disk_type,omitempty" metadata:"disk_type" description:"Whether it is a hard disk or an SSD"`
	FileSystem string `json:"file_system,omitempty" metadata:"file_system" description:"File system on the disk"`
	Size       int64  `json:"size_bytes,omitempty" metadata:"size_bytes" description:"Size of the disk in bytes"`
}

// ShareFields are the metadata of a share.
type ShareFields struct {
	Path string `json:"path" metadata:"path" description:"Folder of the share on the server"`
}

// ContainerFields are the metadata of a container. The names are those the Docker plugin uses, except for the last two, which only Unraid knows.
type ContainerFields struct {
	Host      string `json:"host" metadata:"host" description:"Server the container is on"`
	Image     string `json:"image,omitempty" metadata:"image" description:"Image reference the container was created with"`
	State     string `json:"state,omitempty" metadata:"state" description:"State of the container, such as running, restarting or exited"`
	Health    string `json:"health,omitempty" metadata:"health" description:"Result of the container's health check, when it has one"`
	AutoStart bool   `json:"unraid_autostart" metadata:"unraid_autostart" description:"Whether Unraid starts the container when the array starts"`
	Update    *bool  `json:"unraid_update_available,omitempty" metadata:"unraid_update_available" description:"Whether there is a newer image, as of Unraid's last check. Empty when Unraid doesn't know"`
}

// VMFields are the metadata of a virtual machine.
type VMFields struct {
	State string `json:"state" metadata:"state" description:"State of the virtual machine, such as running or shut off"`
}
