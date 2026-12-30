package rabbitmq

import (
	"net"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

const (
	provider     = "RabbitMQ"
	vhostType    = "Virtual Host"
	exchangeType = "Exchange"
	queueType    = "Queue"
	streamType   = "Stream"
)

// assetMRN is the single place an MRN of an asset this plugin owns is built: the virtual host, then the object's name.
func assetMRN(config *Config, assetType, vh string, name ...string) string {
	return config.AssetMRN(assetType, provider, append([]string{vh}, name...)...)
}

func vhostMRN(config *Config, vh string) string { return assetMRN(config, vhostType, vh) }

func exchangeMRN(config *Config, vh, name string) string {
	return assetMRN(config, exchangeType, vh, name)
}

// queueAssetType is Stream for a stream queue and Queue for classic and quorum queues.
func queueAssetType(q queue) string {
	if q.Type == "stream" {
		return streamType
	}
	return queueType
}

// endpoint is one end of a shovel or federation link: a queue or exchange on this broker or on another one an AMQP URI names.
type endpoint struct {
	// Host is host:port of another broker, or "" for this one.
	Host  string
	VHost string
	Type  string
	Name  string
}

// remoteMRN is the MRN of an object on another broker. The plugin cannot know that broker's zone, so its AMQP host and port go in as a hint and Marmot resolves them to the zone whose RabbitMQ pipeline reported that address.
func remoteMRN(e endpoint) string {
	return mrn.Asset(e.Type, provider, e.VHost, e.Name).WithHost(e.Host).String()
}

// amqpTarget reads an AMQP URI as a shovel or federation upstream gives it: the broker's host:port, with the scheme's default port filled in, and the virtual host. A URI without a host, "amqp://", is this broker's default virtual host. ok is false for a URI that cannot be read.
func amqpTarget(raw string) (host, vh string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "amqp" && scheme != "amqps" {
		return "", "", false
	}
	vh = "/"
	if p := strings.TrimPrefix(u.Path, "/"); p != "" {
		vh = p
	}
	if u.Hostname() == "" {
		return "", vh, true
	}
	port := u.Port()
	if port == "" {
		port = "5672"
		if scheme == "amqps" {
			port = "5671"
		}
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port)), vh, true
}

// redactURI drops the user info and query of an AMQP URI, which can hold a password and certificate paths, before it goes into metadata.
func redactURI(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	if u.Scheme == "" {
		return ""
	}
	if strings.Contains(u.Path, "@") {
		// A password with a / in it is read as the path
		return ""
	}
	// Built by hand so a URI without a host, this broker, keeps its "//".
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

// zoneBinding tells Marmot that this broker's AMQP address is this pipeline's zone, so a shovel or federation link on another broker that names the address lands its lineage here.
func zoneBinding(config *Config) pluginsdk.ZoneBinding {
	return pluginsdk.ZoneBinding{Provider: provider, Host: strings.ToLower(config.AMQPAddress), Zone: config.Zone}
}
