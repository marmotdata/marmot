package proxmox

// The structs here are both the metadata of the assets and its documentation, so the two cannot differ.

// NodeFields are the metadata of a node.
type NodeFields struct {
	Cluster  string `json:"cluster,omitempty" metadata:"cluster" description:"Cluster the node belongs to, and empty when it is alone"`
	Version  string `json:"version,omitempty" metadata:"version" description:"Version of Proxmox VE on the node"`
	CPUModel string `json:"cpu_model,omitempty" metadata:"cpu_model" description:"Model of the processor"`
	CPUs     int    `json:"cpus,omitempty" metadata:"cpus" description:"Number of processor threads"`
	Memory   int64  `json:"memory_bytes,omitempty" metadata:"memory_bytes" description:"Memory of the machine in bytes"`
	HostName string `json:"hostname" metadata:"hostname" description:"Host name of the machine"`
}

// GuestFields are the metadata of a virtual machine or a container.
type GuestFields struct {
	VMID         int      `json:"vmid" metadata:"vmid" description:"Number of the guest, which is unique in the cluster"`
	Node         string   `json:"node" metadata:"node" description:"Node the guest is on"`
	State        string   `json:"state,omitempty" metadata:"state" description:"State Proxmox reports, such as running, stopped or paused"`
	StartAtBoot  bool     `json:"start_at_boot" metadata:"start_at_boot" description:"Whether Proxmox starts the guest when the node starts, so that a stopped guest with this set was probably meant to run"`
	Template     bool     `json:"template" metadata:"template" description:"Whether this is a template, which never runs and is there to be cloned"`
	ClonedFrom   []int    `json:"cloned_from,omitempty" metadata:"cloned_from" description:"Numbers of the templates whose disks this linked clone is built on, where the storage records it"`
	OSType       string   `json:"os_type,omitempty" metadata:"os_type" description:"Kind of operating system Proxmox was told the guest runs"`
	CPUs         int      `json:"cpus,omitempty" metadata:"cpus" description:"Number of processors the guest may use, and empty when it may use all"`
	MemoryMiB    int      `json:"memory_mib,omitempty" metadata:"memory_mib" description:"Memory the guest may use in MiB"`
	Disks        []string `json:"disks,omitempty" metadata:"disks" description:"Disks of the guest, as slot, storage and volume, with the path in a container and the size. CD drives are left out"`
	HostName     string   `json:"hostname,omitempty" metadata:"hostname" description:"Host name inside the guest in lower case and without its domain. For a virtual machine only the guest agent knows it, and only while the machine runs"`
	Addresses    []string `json:"addresses,omitempty" metadata:"addresses" description:"IPv4 addresses of the guest's network cards while it runs. For a virtual machine only the guest agent knows them"`
	GuestAgent   *bool    `json:"guest_agent,omitempty" metadata:"guest_agent" description:"Whether the guest agent is switched on for a virtual machine"`
	Unprivileged *bool    `json:"unprivileged,omitempty" metadata:"unprivileged" description:"Whether a container's root user has no rights on the node"`
	Tags         []string `json:"proxmox_tags,omitempty" metadata:"proxmox_tags" description:"Tags the guest has in Proxmox"`
	Pool         string   `json:"pool,omitempty" metadata:"pool" description:"Resource pool the guest is in"`
	Protected    bool     `json:"protected" metadata:"protected" description:"Whether Proxmox refuses to remove the guest or its disks"`
	HA           bool     `json:"high_availability" metadata:"high_availability" description:"Whether the cluster starts the guest again by itself, on another node if need be"`
	BackupJob    *bool    `json:"in_backup_job,omitempty" metadata:"in_backup_job" description:"Whether a scheduled backup job covers the guest. It says nothing about whether the backups succeed"`
}

// StorageFields are the metadata of a storage.
type StorageFields struct {
	Kind       string   `json:"storage_type,omitempty" metadata:"storage_type" description:"Kind of storage, such as zfspool, lvmthin, dir, nfs or pbs"`
	Content    []string `json:"content,omitempty" metadata:"content" description:"What Proxmox may keep there, such as images, rootdir, backup or iso"`
	Shared     bool     `json:"shared" metadata:"shared" description:"Whether all nodes see the same content"`
	Nodes      []string `json:"nodes,omitempty" metadata:"nodes" description:"Nodes that use the storage"`
	Server     string   `json:"server,omitempty" metadata:"server" description:"Machine that serves a network storage"`
	RemotePath string   `json:"remote_path,omitempty" metadata:"remote_path" description:"Export, share or datastore on that machine"`
	Path       string   `json:"path,omitempty" metadata:"path" description:"Folder or pool on the node"`
}
