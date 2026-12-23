package truenas

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPublishedAPI checks the calls and fields the plugin and its fake use against TrueNAS's public API reference, for the versions the README names. It never calls a TrueNAS.
func TestPublishedAPI(t *testing.T) {
	if os.Getenv("MARMOT_TRUENAS_PUBLISHED_API") == "" {
		t.Skip("set MARMOT_TRUENAS_PUBLISHED_API=1 to read TrueNAS's API reference")
	}
	calls := map[string][]string{
		"auth.login_ex": {"API_KEY_PLAIN", "username", "api_key", "response_type", "SUCCESS", "AUTH_ERR", "EXPIRED", "OTP_REQUIRED", "REDIRECT", "user_info", "privilege"},
		"system.info":   {"version", "hostname", "system_product", "model", "physmem", "ecc_memory"}, "interface.ip_in_use": {"ipv6", "address"},
		"pool.query":         {"name", "status", "healthy", "warning", "path", "size", "allocated", "free", "scan", "topology", "function", "state", "start_time", "end_time", "errors"},
		"pool.dataset.query": {"flat", "properties", "retrieve_user_props", "id", "type", "pool", "mountpoint", "encrypted", "locked", "used", "available", "quota", "refquota", "volsize", "usedbydataset", "usedbysnapshots", "usedbychildren", "readonly", "rawvalue"},
		"disk.query":         {"pools", "identifier", "name", "serial", "model", "type", "size", "rotationrate", "bus", "pool"}, "disk.temperatures": {"name"}, "pool.dataset.snapshot_count": {"dataset"}, "zfs.resource.query": {"paths", "properties", "name"},
		"pool.snapshottask.query": {"dataset", "recursive", "exclude", "enabled", "lifetime_value", "lifetime_unit", "schedule", "minute", "hour", "dom", "month", "dow", "begin", "end"},
		"replication.query":       {"name", "direction", "transport", "source_datasets", "target_dataset", "recursive", "exclude", "enabled", "state", "PUSH", "PULL", "LOCAL"},
		"service.query":           {"service", "state"}, "sharing.smb.query": {"name", "path", "enabled", "readonly", "purpose"}, "sharing.nfs.query": {"path", "enabled", "ro", "networks", "hosts"},
		"docker.status": {"status", "UNCONFIGURED", "RUNNING"}, "docker.config": {"pool"},
		"app.query":       {"name", "state", "version", "human_version", "latest_version", "upgrade_available", "image_updates_available", "custom_app", "active_workloads", "used_ports", "host_ports", "host_port", "container_details", "service_name", "image", "volumes", "source", "CRASHED", "crashed"},
		"vm.query":        {"name", "vcpus", "cores", "threads", "memory", "autostart", "status", "devices", "attributes", "path"},
		"container.query": {"name", "memory", "autostart", "status", "dataset", "devices", "attributes", "source"},
		"alert.list":      {"klass", "level", "text", "formatted", "datetime", "dismissed"},
	}
	client := &http.Client{Timeout: 30 * time.Second}
	// The reference for 25.04 lacks most of these calls, so nothing is promised for it.
	for _, version := range []string{"v25.10", "v27.1"} {
		for method, words := range calls {
			if version == "v25.10" && method == "container.query" {
				continue
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.truenas.com/"+version+"/api_methods_"+method+".html", nil)
			require.NoError(t, err)
			res, err := client.Do(req)
			require.NoError(t, err)
			page, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			require.NoError(t, err)
			if !assert.Equal(t, http.StatusOK, res.StatusCode, "%s %s", version, method) {
				continue
			}
			for _, word := range words {
				assert.True(t, strings.Contains(string(page), word), "%s %s has no %s", version, method, word)
			}
		}
	}
}
