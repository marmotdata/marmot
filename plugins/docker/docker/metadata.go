package docker

// The structs here are both the metadata of the assets and its documentation, so the two cannot differ.

// HostFields are the metadata of a Docker host.
type HostFields struct {
	EngineVersion string `json:"engine_version,omitempty" metadata:"engine_version" description:"Version of the Docker Engine"`
	APIVersion    string `json:"api_version,omitempty" metadata:"api_version" description:"Newest Engine API version the daemon speaks"`
	OS            string `json:"os,omitempty" metadata:"os" description:"Operating system of the machine"`
	Architecture  string `json:"architecture,omitempty" metadata:"architecture" description:"Processor architecture of the machine"`
	Rootless      bool   `json:"rootless" metadata:"rootless" description:"Whether the daemon runs without root privileges"`
	StorageDriver string `json:"storage_driver,omitempty" metadata:"storage_driver" description:"Driver Docker keeps images and containers with"`
}

// ProjectFields are the metadata of a compose project.
type ProjectFields struct {
	Host             string   `json:"host" metadata:"host" description:"Docker host the project runs on"`
	WorkingDirectory string   `json:"working_directory,omitempty" metadata:"working_directory" description:"Folder the project was started from"`
	ConfigFiles      []string `json:"config_files,omitempty" metadata:"config_files" description:"Compose files the project was started from"`
	Services         []string `json:"services,omitempty" metadata:"services" description:"Services of the project that have a container"`
}

// ContainerFields are the metadata of a container.
type ContainerFields struct {
	Host             string            `json:"host" metadata:"host" description:"Docker host the container is on"`
	Image            string            `json:"image,omitempty" metadata:"image" description:"Image reference the container was created with"`
	ImageID          string            `json:"image_id,omitempty" metadata:"image_id" description:"ID of the exact image the container runs, which stays the same when the tag moves to a newer image"`
	State            string            `json:"state,omitempty" metadata:"state" description:"State Docker reports, such as running, restarting or exited"`
	Health           string            `json:"health,omitempty" metadata:"health" description:"Result of the container's health check: healthy, unhealthy, starting or no health check"`
	RestartPolicy    string            `json:"restart_policy,omitempty" metadata:"restart_policy" description:"When Docker starts the container again by itself"`
	Ports            []string          `json:"ports,omitempty" metadata:"ports" description:"Ports published on the host, as host port, container port and protocol, with the host address when a single one is bound"`
	Mounts           []string          `json:"mounts,omitempty" metadata:"mounts" description:"Volumes and host folders in the container, as source and path, with ro when it can only read them"`
	Networks         []string          `json:"networks,omitempty" metadata:"networks" description:"Networks the container is on"`
	Addresses        []string          `json:"addresses,omitempty" metadata:"addresses" description:"Addresses the running container has on its networks, which Docker may change when it starts again"`
	NetworkOf        string            `json:"network_of,omitempty" metadata:"network_of" description:"Container whose network this one uses instead of its own, such as a VPN container"`
	Privileged       bool              `json:"privileged" metadata:"privileged" description:"Whether the container has full access to the host"`
	ComposeProject   string            `json:"compose_project,omitempty" metadata:"compose_project" description:"Compose project the container belongs to"`
	ComposeService   string            `json:"compose_service,omitempty" metadata:"compose_service" description:"Service of the compose project the container runs"`
	EnvironmentNames []string          `json:"environment_names,omitempty" metadata:"environment_names" description:"Names of the container's environment variables. Their values are never stored"`
	Labels           map[string]string `json:"labels,omitempty" metadata:"labels" description:"Values of well-known labels and of those chosen in the settings"`
	LabelNames       []string          `json:"label_names,omitempty" metadata:"label_names" description:"Names of all other labels. Their values are never stored"`
	ManagedBy        []manager         `json:"managed_by,omitempty" metadata:"managed_by" description:"What looks after the container and would undo a change made directly to it: compose, portainer, watchtower, unraid or truenas, with the evidence and the file to change instead"`
}

// ImageFields are the metadata of an image.
type ImageFields struct {
	Host             string            `json:"host" metadata:"host" description:"Docker host the image is on"`
	ImageID          string            `json:"image_id" metadata:"image_id" description:"ID of the image"`
	Tags             []string          `json:"tags,omitempty" metadata:"tags" description:"Repository names and tags that point at the image"`
	Digests          []string          `json:"digests,omitempty" metadata:"digests" description:"Digests the image has in its registries"`
	CreatedAt        string            `json:"created_at,omitempty" metadata:"created_at" description:"When the image was built"`
	SourceRepository string            `json:"source_repository,omitempty" metadata:"source_repository" description:"Address of the source code the image was built from, as its label says"`
	Labels           map[string]string `json:"labels,omitempty" metadata:"labels" description:"Values of well-known labels and of those chosen in the settings"`
	LabelNames       []string          `json:"label_names,omitempty" metadata:"label_names" description:"Names of all other labels. Their values are never stored"`
}

// NetworkFields are the metadata of a network.
type NetworkFields struct {
	Host       string            `json:"host" metadata:"host" description:"Docker host the network is on"`
	Driver     string            `json:"driver,omitempty" metadata:"driver" description:"Driver of the network, such as bridge or macvlan"`
	Scope      string            `json:"scope,omitempty" metadata:"scope" description:"How far the network reaches: local or swarm"`
	Internal   bool              `json:"internal" metadata:"internal" description:"Whether the network is cut off from the outside"`
	Subnets    []string          `json:"subnets,omitempty" metadata:"subnets" description:"Address ranges of the network"`
	Labels     map[string]string `json:"labels,omitempty" metadata:"labels" description:"Values of well-known labels and of those chosen in the settings"`
	LabelNames []string          `json:"label_names,omitempty" metadata:"label_names" description:"Names of all other labels. Their values are never stored"`
}

// VolumeFields are the metadata of a volume.
type VolumeFields struct {
	Host       string            `json:"host" metadata:"host" description:"Docker host the volume is on"`
	Driver     string            `json:"driver,omitempty" metadata:"driver" description:"Driver that stores the volume"`
	MountPoint string            `json:"mount_point,omitempty" metadata:"mount_point" description:"Folder of the volume on the host"`
	Labels     map[string]string `json:"labels,omitempty" metadata:"labels" description:"Values of well-known labels and of those chosen in the settings"`
	LabelNames []string          `json:"label_names,omitempty" metadata:"label_names" description:"Names of all other labels. Their values are never stored"`
}
