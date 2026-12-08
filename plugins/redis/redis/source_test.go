package redis

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSource_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  pluginsdk.RawConfig
		wantErr string
	}{
		{
			name: "valid host config",
			config: pluginsdk.RawConfig{
				"host": "localhost",
				"port": 6379,
			},
		},
		{
			name:    "missing host",
			config:  pluginsdk.RawConfig{},
			wantErr: "host",
		},
		{
			name: "invalid port",
			config: pluginsdk.RawConfig{
				"host": "localhost",
				"port": 99999,
			},
			wantErr: "port",
		},
		{
			name: "with tls",
			config: pluginsdk.RawConfig{
				"host":         "localhost",
				"tls":          true,
				"tls_insecure": true,
			},
		},
		{
			name: "with filter",
			config: pluginsdk.RawConfig{
				"host": "localhost",
				"filter": map[string]interface{}{
					"include": []interface{}{"^db0$"},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Source{}
			_, err := s.Validate(tt.config)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestSource_ValidateDefaults(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{
		"host": "localhost",
	})
	require.NoError(t, err)
	assert.Equal(t, 6379, s.config.Port)
	assert.True(t, s.config.DiscoverAllDatabases)
}

func TestParseKeyspaceEntry(t *testing.T) {
	result := parseKeyspaceEntry("keys=100,expires=10,avg_ttl=1000")

	assert.Equal(t, "100", result["keys"])
	assert.Equal(t, "10", result["expires"])
	assert.Equal(t, "1000", result["avg_ttl"])
}

func TestParseKeyspaceEntry_Empty(t *testing.T) {
	result := parseKeyspaceEntry("")
	assert.Empty(t, result)
}

func TestParseInfoSection(t *testing.T) {
	info := `# Server
redis_version:7.2.4
redis_mode:standalone
os:Linux 6.1.0
uptime_in_seconds:86400

# Clients
connected_clients:10
blocked_clients:0

# Memory
used_memory_human:1.50M
maxmemory_policy:noeviction

# Replication
role:master

# Keyspace
db0:keys=100,expires=10,avg_ttl=1000
db1:keys=50,expires=5,avg_ttl=2000
`

	t.Run("Server section", func(t *testing.T) {
		server := parseInfoSection(info, "Server")
		assert.Equal(t, "7.2.4", server["redis_version"])
		assert.Equal(t, "standalone", server["redis_mode"])
		assert.Equal(t, "86400", server["uptime_in_seconds"])
	})

	t.Run("Clients section", func(t *testing.T) {
		clients := parseInfoSection(info, "Clients")
		assert.Equal(t, "10", clients["connected_clients"])
		assert.Equal(t, "0", clients["blocked_clients"])
	})

	t.Run("Memory section", func(t *testing.T) {
		memory := parseInfoSection(info, "Memory")
		assert.Equal(t, "1.50M", memory["used_memory_human"])
		assert.Equal(t, "noeviction", memory["maxmemory_policy"])
	})

	t.Run("Replication section", func(t *testing.T) {
		replication := parseInfoSection(info, "Replication")
		assert.Equal(t, "master", replication["role"])
	})

	t.Run("Keyspace section", func(t *testing.T) {
		keyspace := parseInfoSection(info, "Keyspace")
		assert.Equal(t, "keys=100,expires=10,avg_ttl=1000", keyspace["db0"])
		assert.Equal(t, "keys=50,expires=5,avg_ttl=2000", keyspace["db1"])
	})

	t.Run("nonexistent section", func(t *testing.T) {
		result := parseInfoSection(info, "Nonexistent")
		assert.Empty(t, result)
	})
}

func TestDatabaseAsset_MRNIsTheDatabaseNumberUnderTheZone(t *testing.T) {
	s := &Source{config: &Config{Host: "Cache.internal", Port: 6379}}

	a := s.createDatabaseAsset("Cache.internal", 6379, "db0", nil, nil, nil, nil)

	require.NotNil(t, a.MRN)
	assert.Equal(t, "db0", *a.Name)
	assert.Equal(t, "mrn://asset/database/redis/db0", *a.MRN)
	assert.Equal(t, []string{"mrn://asset/database/redis/cache.internal:6379-db0"}, a.PreviousMRNs)
}

func TestDatabaseAsset_MRNCarriesTheZone(t *testing.T) {
	s := &Source{config: &Config{BaseConfig: pluginsdk.BaseConfig{Zone: "sessions"}, Host: "cache.internal", Port: 6379}}

	a := s.createDatabaseAsset("cache.internal", 6379, "db1", nil, nil, nil, nil)

	assert.Equal(t, "mrn://asset/database/redis@sessions/db1", *a.MRN)
}

func TestDatabaseAsset_MetadataHoldsNoLiveServerStats(t *testing.T) {
	s := &Source{config: &Config{Host: "cache.internal", Port: 6379}}
	replication := map[string]string{"role": "master"}

	first := s.createDatabaseAsset("cache.internal", 6379, "db0", map[string]string{"keys": "3", "expires": "1", "avg_ttl": "59000"}, map[string]string{"redis_version": "8.0.0", "uptime_in_seconds": "10"}, map[string]string{"used_memory_human": "1.00M", "maxmemory_policy": "noeviction"}, replication)
	later := s.createDatabaseAsset("cache.internal", 6379, "db0", map[string]string{"keys": "3", "expires": "1", "avg_ttl": "41000"}, map[string]string{"redis_version": "8.0.0", "uptime_in_seconds": "70"}, map[string]string{"used_memory_human": "1.20M", "maxmemory_policy": "noeviction"}, replication)

	assert.Equal(t, first.Metadata, later.Metadata, "a server whose data has not changed must describe each database the same way on every run")
	assert.Equal(t, map[string]interface{}{
		"host": "cache.internal", "port": 6379, "database": "db0", "redis_version": "8.0.0", "role": "master",
		"maxmemory_policy": "noeviction", "key_count": int64(3), "expires_count": int64(1),
	}, first.Metadata)
}
