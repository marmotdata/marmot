package eventhubs

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs"
)

// The data plane is read over AMQP with the Event Hubs SDK. Its management node answers for one named event hub at a time and cannot list a namespace's event hubs or consumer groups, so the connection string path reads the event hubs the config names. It is the path the Event Hubs emulator serves, since the emulator has no Azure Resource Manager API.

// clientOptions retry a failed management call twice, so a namespace that cannot be reached fails the run promptly.
var clientOptions = &azeventhubs.ProducerClientOptions{RetryOptions: azeventhubs.RetryOptions{MaxRetries: 2, RetryDelay: time.Second, MaxRetryDelay: 5 * time.Second}}

// hubInfo is what the AMQP management node says about an event hub.
type hubInfo struct {
	Name         string
	CreatedOn    time.Time
	PartitionIDs []string
}

// partitionInfo is what the AMQP management node says about a partition: sequence numbers and offsets, never an event.
type partitionInfo struct {
	PartitionID                string    `json:"partition_id"`
	BeginningSequenceNumber    int64     `json:"beginning_sequence_number"`
	LastEnqueuedSequenceNumber int64     `json:"last_enqueued_sequence_number"`
	LastEnqueuedOffset         int64     `json:"last_enqueued_offset"`
	LastEnqueuedOn             time.Time `json:"last_enqueued_time"`
	IsEmpty                    bool      `json:"is_empty"`
}

// hubReader reads event hub and partition properties from one namespace.
type hubReader interface {
	hub(ctx context.Context, name string) (*hubInfo, error)
	partition(ctx context.Context, hub, id string) (*partitionInfo, error)
	close(ctx context.Context)
}

// sdkReader reads through the Event Hubs SDK, with a connection string or an Entra credential.
type sdkReader struct {
	connectionString string
	fqdn             string
	credential       azcore.TokenCredential
	clients          map[string]*azeventhubs.ProducerClient
}

func newSDKReader(connectionString, fqdn string, credential azcore.TokenCredential) *sdkReader {
	return &sdkReader{connectionString: connectionString, fqdn: fqdn, credential: credential, clients: map[string]*azeventhubs.ProducerClient{}}
}

func (r *sdkReader) client(name string) (*azeventhubs.ProducerClient, error) {
	if c, ok := r.clients[name]; ok {
		return c, nil
	}
	var (
		c   *azeventhubs.ProducerClient
		err error
	)
	if r.connectionString != "" {
		c, err = azeventhubs.NewProducerClientFromConnectionString(r.connectionString, name, clientOptions)
	} else {
		c, err = azeventhubs.NewProducerClient(r.fqdn, name, r.credential, clientOptions)
	}
	if err != nil {
		return nil, fmt.Errorf("connecting to event hub %s: %w", name, err)
	}
	r.clients[name] = c
	return c, nil
}

func (r *sdkReader) hub(ctx context.Context, name string) (*hubInfo, error) {
	c, err := r.client(name)
	if err != nil {
		return nil, err
	}
	p, err := c.GetEventHubProperties(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("reading event hub %s: %w", name, err)
	}
	return &hubInfo{Name: p.Name, CreatedOn: p.CreatedOn, PartitionIDs: p.PartitionIDs}, nil
}

func (r *sdkReader) partition(ctx context.Context, hub, id string) (*partitionInfo, error) {
	c, err := r.client(hub)
	if err != nil {
		return nil, err
	}
	p, err := c.GetPartitionProperties(ctx, id, nil)
	if err != nil {
		return nil, fmt.Errorf("reading partition %s of event hub %s: %w", id, hub, err)
	}
	return &partitionInfo{
		PartitionID: p.PartitionID, BeginningSequenceNumber: p.BeginningSequenceNumber, LastEnqueuedSequenceNumber: p.LastEnqueuedSequenceNumber,
		LastEnqueuedOffset: p.LastEnqueuedOffset, LastEnqueuedOn: p.LastEnqueuedOn, IsEmpty: p.IsEmpty,
	}, nil
}

func (r *sdkReader) close(ctx context.Context) {
	for _, c := range r.clients {
		_ = c.Close(ctx)
	}
}

// connectionEndpoint reads the namespace host from a connection string's Endpoint, such as sb://contoso.servicebus.windows.net/, and whether it names an entity, which the plugin refuses: it reads a namespace.
func connectionEndpoint(cs string) (host string, entity bool) {
	for _, part := range strings.Split(cs, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(k) {
		case "endpoint":
			v = strings.TrimSpace(v)
			if i := strings.Index(v, "://"); i >= 0 {
				v = v[i+3:]
			}
			host, _, _ = strings.Cut(v, "/")
		case "entitypath":
			entity = strings.TrimSpace(v) != ""
		}
	}
	return host, entity
}

// namespaceFromHost is the namespace a host names: its first label, or the host itself for an IP address or a single-label name such as localhost.
func namespaceFromHost(host string) string {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	if net.ParseIP(h) != nil {
		return h
	}
	first, _, _ := strings.Cut(h, ".")
	return strings.ToLower(first)
}
