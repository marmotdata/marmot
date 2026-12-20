package kafka

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

// fakeCluster is an in-memory Kafka cluster from franz-go's kfake, seeded with the topics, records and group offsets the tool and trigger tests use.
type fakeCluster struct {
	t       *testing.T
	cluster *kfake.Cluster
	client  *kgo.Client
	admin   *kadm.Client
}

func newFakeCluster(t *testing.T) *fakeCluster {
	t.Helper()
	c, err := kfake.NewCluster(kfake.NumBrokers(1))
	require.NoError(t, err)
	t.Cleanup(c.Close)
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	require.NoError(t, err)
	t.Cleanup(cl.Close)
	return &fakeCluster{t: t, cluster: c, client: cl, admin: kadm.NewClient(cl)}
}

func (f *fakeCluster) addr() string { return f.cluster.ListenAddrs()[0] }

// topic creates a topic with configs and produces records to each partition in turn.
func (f *fakeCluster) topic(name string, partitions int32, configs map[string]string, records int) {
	f.t.Helper()
	require.NoError(f.t, f.cluster.CreateTopic(name, partitions, configs))
	for i := 0; i < records; i++ {
		f.produce(name, int32(i)%partitions)
	}
}

// produce writes one record to a partition.
func (f *fakeCluster) produce(topic string, partition int32) {
	f.t.Helper()
	r := &kgo.Record{Topic: topic, Partition: partition, Value: []byte("x")}
	require.NoError(f.t, f.client.ProduceSync(context.Background(), r).FirstErr())
}

// commit sets an empty group's committed offset on one partition.
func (f *fakeCluster) commit(group, topic string, partition int32, at int64) {
	f.t.Helper()
	var os kadm.Offsets
	os.Add(kadm.Offset{Topic: topic, Partition: partition, At: at, LeaderEpoch: -1})
	resps, err := f.admin.CommitOffsets(context.Background(), group, os)
	require.NoError(f.t, err)
	require.NoError(f.t, resps.Error())
}

func (f *fakeCluster) committed(group, topic string) map[int32]int64 {
	f.t.Helper()
	resps, err := f.admin.FetchOffsetsForTopics(context.Background(), group, topic)
	require.NoError(f.t, err)
	out := map[int32]int64{}
	resps.Each(func(o kadm.OffsetResponse) {
		if o.Topic == topic && o.At >= 0 {
			out[o.Partition] = o.At
		}
	})
	return out
}

// partitions reads a topic's partition count through a new client, since kgo answers metadata requests from a short-lived cache.
func (f *fakeCluster) partitions(topic string) int {
	f.t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(f.addr()))
	require.NoError(f.t, err)
	defer cl.Close()
	d, err := kadm.NewClient(cl).ListTopics(context.Background(), topic)
	require.NoError(f.t, err)
	return len(d[topic].Partitions)
}

func (f *fakeCluster) retention(topic string) (string, string) {
	f.t.Helper()
	rc, err := f.admin.DescribeTopicConfigs(context.Background(), topic)
	require.NoError(f.t, err)
	for _, c := range rc[0].Configs {
		if c.Key == retentionKey {
			return *c.Value, configSource(c)
		}
	}
	f.t.Fatalf("no %s on %s", retentionKey, topic)
	return "", ""
}

// join starts a consumer in a group and waits until the group has a member, so the group is active.
func (f *fakeCluster) join(group, topic string) {
	f.t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(f.addr()), kgo.ConsumerGroup(group), kgo.ConsumeTopics(topic))
	require.NoError(f.t, err)
	f.t.Cleanup(cl.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		pctx, pcancel := context.WithTimeout(ctx, 500*time.Millisecond)
		cl.PollFetches(pctx)
		pcancel()
		g, err := f.admin.DescribeGroups(context.Background(), group)
		if err == nil && g[group].State == "Stable" {
			return
		}
	}
	f.t.Fatalf("group %s never became stable", group)
}

// seed is the fixture the tool tests share: orders with a retention override and 30 records over 3 partitions, customers with the broker's default retention, and the empty group billing 10 messages behind on each partition of orders.
func (f *fakeCluster) seed() {
	f.topic("orders", 3, map[string]string{"retention.ms": "86400000"}, 30)
	f.topic("customers", 1, nil, 4)
	for p := int32(0); p < 3; p++ {
		f.commit("billing", "orders", p, 0)
	}
}

func (f *fakeCluster) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"bootstrap_servers": f.addr(), "tls": map[string]any{"enabled": false}}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

// fakeRegistry is a Schema Registry answering the subject, version and config calls the compatibility tools make, after the Confluent Schema Registry API reference.
type fakeRegistry struct {
	mu       sync.Mutex
	global   string
	subjects map[string][]int
	levels   map[string]string
}

func newFakeRegistry(t *testing.T) (*fakeRegistry, string) {
	r := &fakeRegistry{global: "BACKWARD", subjects: map[string][]int{"orders-value": {1, 2}}, levels: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(srv.Close)
	return r, srv.URL
}

func (r *fakeRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w.Header().Set("Content-Type", "application/vnd.schemaregistry.v1+json")
	notFound := func(code int, msg string) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error_code": code, "message": msg})
	}
	p := req.URL.Path
	switch {
	case p == "/config" && req.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"compatibilityLevel": r.global})
	case strings.HasPrefix(p, "/config/"):
		subject := strings.TrimPrefix(p, "/config/")
		switch req.Method {
		case http.MethodGet:
			l, ok := r.levels[subject]
			if !ok {
				notFound(40408, "Subject '"+subject+"' does not have subject-level compatibility configured")
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"compatibilityLevel": l})
		case http.MethodPut:
			var body struct {
				Compatibility string `json:"compatibility"`
			}
			_ = json.NewDecoder(req.Body).Decode(&body)
			r.levels[subject] = body.Compatibility
			_ = json.NewEncoder(w).Encode(map[string]any{"compatibility": body.Compatibility})
		case http.MethodDelete:
			l, ok := r.levels[subject]
			if !ok {
				notFound(40401, "Subject '"+subject+"' not found.")
				return
			}
			delete(r.levels, subject)
			_ = json.NewEncoder(w).Encode(map[string]any{"compatibilityLevel": l})
		}
	case strings.HasPrefix(p, "/subjects/") && strings.HasSuffix(p, "/versions"):
		subject := strings.TrimSuffix(strings.TrimPrefix(p, "/subjects/"), "/versions")
		v, ok := r.subjects[subject]
		if !ok {
			notFound(40401, "Subject '"+subject+"' not found.")
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	default:
		http.NotFound(w, req)
	}
}

func (r *fakeRegistry) level(subject string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.levels[subject]
	return l, ok
}
