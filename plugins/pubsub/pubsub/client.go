package pubsub

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	gpubsub "cloud.google.com/go/pubsub/v2"
	vkit "cloud.google.com/go/pubsub/v2/apiv1"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/rs/zerolog/log"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// maxListed bounds every paged listing so a project with a runaway number of
// resources cannot make discovery run forever.
const maxListed = 100000

// topicInfo is the part of a Pub/Sub topic's configuration the plugin
// records. Discovery works on these plain structs rather than on the Google
// client types so the mapping to assets can be tested without a live project.
type topicInfo struct {
	ID       string
	FullName string

	Labels                    map[string]string
	KMSKeyName                string
	AllowedPersistenceRegions []string
	RetentionDuration         time.Duration
	State                     string

	SchemaName            string
	SchemaEncoding        string
	SchemaFirstRevisionID string
	SchemaLastRevisionID  string

	// IngestionSource names the external system Pub/Sub pulls messages from,
	// empty when the topic is only written to by publishers.
	IngestionSource           string
	IngestionKinesisStreamARN string
	IngestionBucket           string
}

// subscriptionInfo is the part of a Pub/Sub subscription's configuration the
// plugin records.
type subscriptionInfo struct {
	ID       string
	FullName string
	TopicID  string

	PushEndpoint string

	BigQueryTable          string
	BigQueryUseTopicSchema bool
	BigQueryState          string

	CloudStorageBucket         string
	CloudStorageFilenamePrefix string
	CloudStorageFilenameSuffix string
	CloudStorageState          string

	AckDeadline           time.Duration
	RetainAckedMessages   bool
	RetentionDuration     time.Duration
	ExpirationTTL         time.Duration
	Labels                map[string]string
	EnableMessageOrdering bool
	DeadLetterTopicID     string
	MaxDeliveryAttempts   int
	Filter                string
	Detached              bool
	ExactlyOnceDelivery   bool
	State                 string
}

// schemaInfo is a Pub/Sub schema definition, keyed by its full resource name.
type schemaInfo struct {
	ID         string
	FullName   string
	Type       string
	Definition string
	RevisionID string
}

// sampleMessage is one message read back for an asset preview.
type sampleMessage struct {
	ID          string
	Data        []byte
	Attributes  map[string]string
	PublishTime time.Time
	OrderingKey string
}

// client is the slice of the Pub/Sub API discovery needs. Tests substitute a
// fake so the asset and lineage mapping can be exercised without a project.
type client interface {
	Topics(ctx context.Context) ([]topicInfo, error)
	Subscriptions(ctx context.Context, topicID string) ([]subscriptionInfo, error)
	Schemas(ctx context.Context) ([]schemaInfo, error)
	PullSubscriptionIDs(ctx context.Context, topicID string) ([]string, error)
	ReceiveMessages(ctx context.Context, subscriptionID string, max int, wait time.Duration) ([]sampleMessage, error)
	Close() error
}

// googleClient talks to the real Pub/Sub API.
type googleClient struct {
	pub     *gpubsub.Client
	schemas *vkit.SchemaClient
	// project is the "projects/<id>" parent every list call takes.
	project string
}

// newGoogleClient connects to Pub/Sub, or to an emulator when emulatorHost is
// set. An emulator speaks plaintext gRPC and has no credentials, so both are
// turned off explicitly rather than relying on the PUBSUB_EMULATOR_HOST
// environment variable, which the ingest process may not have.
func newGoogleClient(ctx context.Context, config *Config) (*googleClient, error) {
	var opts []option.ClientOption

	switch {
	case config.EmulatorHost != "":
		opts = append(opts,
			option.WithEndpoint(config.EmulatorHost),
			option.WithoutAuthentication(),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		)
	case config.WorkloadIdentityProvider != "":
		ts, err := config.gcpCredentials().TokenSource(ctx)
		if err != nil {
			return nil, fmt.Errorf("configuring workload identity federation: %w", err)
		}
		opts = append(opts, option.WithTokenSource(ts))
	case config.CredentialsJSON != "":
		opts = append(opts, option.WithCredentialsJSON([]byte(config.CredentialsJSON)))
	case config.CredentialsFile != "":
		opts = append(opts, option.WithCredentialsFile(config.CredentialsFile))
	}

	pub, err := gpubsub.NewClient(ctx, config.ProjectID, opts...)
	if err != nil {
		return nil, fmt.Errorf("creating Pub/Sub client: %w", err)
	}

	c := &googleClient{pub: pub, project: "projects/" + config.ProjectID}

	// Schemas live behind a second client. It is optional: an emulator does
	// not implement the schema service at all, so a failure here must not
	// stop topic discovery.
	schemas, err := vkit.NewSchemaClient(ctx, opts...)
	if err == nil {
		c.schemas = schemas
	}

	return c, nil
}

func (c *googleClient) Close() error {
	if c.schemas != nil {
		c.schemas.Close()
	}
	if c.pub != nil {
		return c.pub.Close()
	}
	return nil
}

// ping reads the first topic under its own short deadline. gRPC retries Unavailable for as long as the context allows, so without it an unreachable server holds the run until the discovery deadline.
func (c *googleClient) ping(ctx context.Context, timeout time.Duration) error {
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if _, err := c.pub.TopicAdminClient.ListTopics(checkCtx, &pubsubpb.ListTopicsRequest{Project: c.project}).Next(); err != nil && err != iterator.Done {
		return fmt.Errorf("listing topics: %w", err)
	}
	return nil
}

func (c *googleClient) Topics(ctx context.Context) ([]topicInfo, error) {
	it := c.pub.TopicAdminClient.ListTopics(ctx, &pubsubpb.ListTopicsRequest{Project: c.project})

	var topics []topicInfo
	for {
		if len(topics) >= maxListed {
			log.Warn().Int("limit", maxListed).Msg("Stopped listing topics at the limit")
			break
		}

		t, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return topics, fmt.Errorf("listing topics: %w", err)
		}
		topics = append(topics, topicInfoFromProto(t))
	}

	return topics, nil
}

func (c *googleClient) Subscriptions(ctx context.Context, topicID string) ([]subscriptionInfo, error) {
	it := c.pub.TopicAdminClient.ListTopicSubscriptions(ctx, &pubsubpb.ListTopicSubscriptionsRequest{Topic: c.project + "/topics/" + topicID})

	var subs []subscriptionInfo
	for {
		if len(subs) >= maxListed {
			log.Warn().Str("topic", topicID).Int("limit", maxListed).Msg("Stopped listing subscriptions at the limit")
			break
		}

		name, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return subs, fmt.Errorf("listing subscriptions for topic %s: %w", topicID, err)
		}

		// ListTopicSubscriptions returns names only, so each subscription's
		// settings need their own call.
		sub, err := c.pub.SubscriptionAdminClient.GetSubscription(ctx, &pubsubpb.GetSubscriptionRequest{Subscription: name})
		if err != nil {
			return subs, fmt.Errorf("reading subscription %s: %w", lastSegment(name), err)
		}
		subs = append(subs, subscriptionInfoFromProto(lastSegment(name), name, sub))
	}

	return subs, nil
}

func (c *googleClient) Schemas(ctx context.Context) ([]schemaInfo, error) {
	if c.schemas == nil {
		return nil, fmt.Errorf("schema client unavailable")
	}

	it := c.schemas.ListSchemas(ctx, &pubsubpb.ListSchemasRequest{Parent: c.project, View: pubsubpb.SchemaView_FULL})

	var schemas []schemaInfo
	for {
		if len(schemas) >= maxListed {
			log.Warn().Int("limit", maxListed).Msg("Stopped listing schemas at the limit")
			break
		}

		cfg, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return schemas, fmt.Errorf("listing schemas: %w", err)
		}
		schemas = append(schemas, schemaInfo{
			ID:         lastSegment(cfg.GetName()),
			FullName:   cfg.GetName(),
			Type:       schemaTypeName(cfg.GetType()),
			Definition: cfg.GetDefinition(),
			RevisionID: cfg.GetRevisionId(),
		})
	}

	return schemas, nil
}

func (c *googleClient) PullSubscriptionIDs(ctx context.Context, topicID string) ([]string, error) {
	subs, err := c.Subscriptions(ctx, topicID)
	if err != nil {
		return nil, err
	}

	var ids []string
	for _, sub := range subs {
		if deliveryType(sub) == deliveryPull {
			ids = append(ids, sub.ID)
		}
	}
	return ids, nil
}

// ReceiveMessages reads up to max messages from a subscription, or fewer if
// wait elapses first. Every message is nacked so the sample does not consume
// the subscription's backlog; Pub/Sub redelivers them to the real consumer.
func (c *googleClient) ReceiveMessages(ctx context.Context, subscriptionID string, max int, wait time.Duration) ([]sampleMessage, error) {
	sub := c.pub.Subscriber(subscriptionID)
	sub.ReceiveSettings.NumGoroutines = 1
	sub.ReceiveSettings.MaxOutstandingMessages = max

	recvCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()

	var (
		messages []sampleMessage
		mu       sync.Mutex
	)

	err := sub.Receive(recvCtx, func(_ context.Context, m *gpubsub.Message) {
		m.Nack()

		mu.Lock()
		defer mu.Unlock()
		if len(messages) >= max {
			return
		}
		messages = append(messages, sampleMessage{
			ID:          m.ID,
			Data:        m.Data,
			Attributes:  m.Attributes,
			PublishTime: m.PublishTime,
			OrderingKey: m.OrderingKey,
		})
		if len(messages) >= max {
			cancel()
		}
	})
	// A cancelled context is how the read is stopped, both on the timeout and
	// once max messages are in hand, so it is not an error.
	if err != nil && recvCtx.Err() == nil {
		return nil, fmt.Errorf("receiving from subscription %s: %w", subscriptionID, err)
	}

	mu.Lock()
	defer mu.Unlock()
	return messages, nil
}

func topicInfoFromProto(t *pubsubpb.Topic) topicInfo {
	info := topicInfo{
		ID:                        lastSegment(t.GetName()),
		FullName:                  t.GetName(),
		Labels:                    t.GetLabels(),
		KMSKeyName:                t.GetKmsKeyName(),
		AllowedPersistenceRegions: t.GetMessageStoragePolicy().GetAllowedPersistenceRegions(),
		RetentionDuration:         t.GetMessageRetentionDuration().AsDuration(),
		State:                     topicStateName(t.GetState()),
	}

	if ss := t.GetSchemaSettings(); ss != nil {
		info.SchemaName = ss.GetSchema()
		info.SchemaEncoding = schemaEncodingName(ss.GetEncoding())
		info.SchemaFirstRevisionID = ss.GetFirstRevisionId()
		info.SchemaLastRevisionID = ss.GetLastRevisionId()
	}

	switch src := t.GetIngestionDataSourceSettings().GetSource().(type) {
	case *pubsubpb.IngestionDataSourceSettings_AwsKinesis_:
		info.IngestionSource = "aws_kinesis"
		info.IngestionKinesisStreamARN = src.AwsKinesis.GetStreamArn()
	case *pubsubpb.IngestionDataSourceSettings_CloudStorage_:
		info.IngestionSource = "cloud_storage"
		info.IngestionBucket = src.CloudStorage.GetBucket()
	case *pubsubpb.IngestionDataSourceSettings_AzureEventHubs_:
		info.IngestionSource = "azure_event_hubs"
	case *pubsubpb.IngestionDataSourceSettings_AwsMsk_:
		info.IngestionSource = "amazon_msk"
	case *pubsubpb.IngestionDataSourceSettings_ConfluentCloud_:
		info.IngestionSource = "confluent_cloud"
	}

	return info
}

// defaultSubscriptionRetention is what Pub/Sub keeps unacknowledged messages for when a subscription sets no retention; the v1 client filled it in for an unset field and the plugin keeps doing so, so the recorded retention does not change.
const defaultSubscriptionRetention = 7 * 24 * time.Hour

func subscriptionInfoFromProto(id, fullName string, s *pubsubpb.Subscription) subscriptionInfo {
	info := subscriptionInfo{
		ID:                     id,
		FullName:               fullName,
		TopicID:                lastSegment(s.GetTopic()),
		PushEndpoint:           s.GetPushConfig().GetPushEndpoint(),
		BigQueryTable:          s.GetBigqueryConfig().GetTable(),
		BigQueryUseTopicSchema: s.GetBigqueryConfig().GetUseTopicSchema(),
		AckDeadline:            time.Duration(s.GetAckDeadlineSeconds()) * time.Second,
		RetainAckedMessages:    s.GetRetainAckedMessages(),
		RetentionDuration:      defaultSubscriptionRetention,
		ExpirationTTL:          s.GetExpirationPolicy().GetTtl().AsDuration(),
		Labels:                 s.GetLabels(),
		EnableMessageOrdering:  s.GetEnableMessageOrdering(),
		Filter:                 s.GetFilter(),
		Detached:               s.GetDetached(),
		ExactlyOnceDelivery:    s.GetEnableExactlyOnceDelivery(),
		State:                  subscriptionStateName(s.GetState()),
	}

	if rd := s.GetMessageRetentionDuration(); rd != nil {
		info.RetentionDuration = rd.AsDuration()
	}
	if info.BigQueryTable != "" {
		info.BigQueryState = bigQueryStateName(s.GetBigqueryConfig().GetState())
	}
	if cs := s.GetCloudStorageConfig(); cs.GetBucket() != "" {
		info.CloudStorageBucket = cs.GetBucket()
		info.CloudStorageFilenamePrefix = cs.GetFilenamePrefix()
		info.CloudStorageFilenameSuffix = cs.GetFilenameSuffix()
		info.CloudStorageState = cloudStorageStateName(cs.GetState())
	}
	if dlp := s.GetDeadLetterPolicy(); dlp != nil {
		info.DeadLetterTopicID = lastSegment(dlp.GetDeadLetterTopic())
		info.MaxDeliveryAttempts = int(dlp.GetMaxDeliveryAttempts())
	}

	return info
}

func topicStateName(state pubsubpb.Topic_State) string {
	switch state {
	case pubsubpb.Topic_ACTIVE:
		return "ACTIVE"
	case pubsubpb.Topic_INGESTION_RESOURCE_ERROR:
		return "INGESTION_RESOURCE_ERROR"
	default:
		return ""
	}
}

func subscriptionStateName(state pubsubpb.Subscription_State) string {
	switch state {
	case pubsubpb.Subscription_ACTIVE:
		return "ACTIVE"
	case pubsubpb.Subscription_RESOURCE_ERROR:
		return "RESOURCE_ERROR"
	default:
		return ""
	}
}

func bigQueryStateName(state pubsubpb.BigQueryConfig_State) string {
	if state == pubsubpb.BigQueryConfig_ACTIVE {
		return "ACTIVE"
	}
	return ""
}

func cloudStorageStateName(state pubsubpb.CloudStorageConfig_State) string {
	if state == pubsubpb.CloudStorageConfig_ACTIVE {
		return "ACTIVE"
	}
	return ""
}

func schemaTypeName(t pubsubpb.Schema_Type) string {
	switch t {
	case pubsubpb.Schema_AVRO:
		return "AVRO"
	case pubsubpb.Schema_PROTOCOL_BUFFER:
		return "PROTOCOL_BUFFER"
	default:
		return ""
	}
}

func schemaEncodingName(e pubsubpb.Encoding) string {
	switch e {
	case pubsubpb.Encoding_JSON:
		return "JSON"
	case pubsubpb.Encoding_BINARY:
		return "BINARY"
	default:
		return ""
	}
}

// lastSegment returns the id at the end of a resource name such as
// "projects/p/topics/orders".
func lastSegment(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[i+1:]
	}
	return name
}
