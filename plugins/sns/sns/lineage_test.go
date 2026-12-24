package sns

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sns/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const ordersTopic = "arn:aws:sns:us-east-1:123456789012:e2e-order-events"

// The targets are the MRNs plugins/sqs and plugins/lambda give the same queue and function, as test/e2e/plugins/sqs/expected.json and test/e2e/plugins/lambda/expected.json assert them.
func TestEndpointMRNJoinsTheNativePlugins(t *testing.T) {
	for _, tc := range []struct {
		protocol, endpoint, want string
	}{
		{"sqs", "arn:aws:sqs:us-east-1:123456789012:e2e-orders", "mrn://asset/queue/sqs@acct/e2e-orders"},
		{"sqs", "arn:aws:sqs:us-east-1:123456789012:e2e-ledger.fifo", "mrn://asset/queue/sqs@acct/e2e-ledger.fifo"},
		{"lambda", "arn:aws:lambda:us-east-1:123456789012:function:e2e-enrich-orders", "mrn://asset/function/lambda@acct/e2e-enrich-orders"},
		{"lambda", "arn:aws:lambda:us-east-1:123456789012:function:e2e-enrich-orders:live", "mrn://asset/function/lambda@acct/e2e-enrich-orders"},
	} {
		got, ok := endpointMRN("acct", ordersTopic, tc.protocol, tc.endpoint)
		assert.True(t, ok, tc.endpoint)
		assert.Equal(t, tc.want, got)
	}
	got, ok := endpointMRN("", ordersTopic, "sqs", "arn:aws:sqs:us-east-1:123456789012:e2e-orders")
	assert.True(t, ok)
	assert.Equal(t, "mrn://asset/queue/sqs/e2e-orders", got)
}

func TestEndpointMRNSkipsWhatNoPipelineHereCatalogues(t *testing.T) {
	for _, tc := range []struct{ protocol, endpoint string }{
		{"email", "ada@example.com"},
		{"https", "https://hooks.example.com/x"},
		{"sqs", "arn:aws:sqs:eu-west-1:123456789012:orders"}, // another region
		{"sqs", "arn:aws:sqs:us-east-1:999999999999:orders"}, // another account
		{"lambda", "arn:aws:lambda:us-east-1:123456789012:layer:x:1"},
		{"firehose", "arn:aws:firehose:us-east-1:123456789012:deliverystream/s"},
	} {
		_, ok := endpointMRN("", ordersTopic, tc.protocol, tc.endpoint)
		assert.False(t, ok, tc.endpoint)
	}
}

// fake is an in-memory SNS holding topics and their subscriptions. failOn makes the named call fail.
type fake struct {
	subs   map[string][]types.Subscription
	failOn map[string]error
}

func (f *fake) source() *Source {
	return &Source{newClient: func(context.Context, *Config) (snsAPI, error) { return f, nil }}
}

func (f *fake) ListTopics(context.Context, *sns.ListTopicsInput, ...func(*sns.Options)) (*sns.ListTopicsOutput, error) {
	out := &sns.ListTopicsOutput{}
	for arn := range f.subs {
		out.Topics = append(out.Topics, types.Topic{TopicArn: aws.String(arn)})
	}
	return out, nil
}

func (f *fake) GetTopicAttributes(_ context.Context, in *sns.GetTopicAttributesInput, _ ...func(*sns.Options)) (*sns.GetTopicAttributesOutput, error) {
	if err := f.failOn[aws.ToString(in.TopicArn)]; err != nil {
		return nil, err
	}
	return &sns.GetTopicAttributesOutput{Attributes: map[string]string{"TopicArn": aws.ToString(in.TopicArn)}}, nil
}

func (f *fake) ListTagsForResource(context.Context, *sns.ListTagsForResourceInput, ...func(*sns.Options)) (*sns.ListTagsForResourceOutput, error) {
	return &sns.ListTagsForResourceOutput{}, nil
}

func (f *fake) ListSubscriptionsByTopic(_ context.Context, in *sns.ListSubscriptionsByTopicInput, _ ...func(*sns.Options)) (*sns.ListSubscriptionsByTopicOutput, error) {
	if err := f.failOn["ListSubscriptionsByTopic"]; err != nil {
		return nil, err
	}
	return &sns.ListSubscriptionsByTopicOutput{Subscriptions: f.subs[aws.ToString(in.TopicArn)]}, nil
}

func sub(protocol, endpoint, arn string) types.Subscription {
	return types.Subscription{Protocol: aws.String(protocol), Endpoint: aws.String(endpoint), SubscriptionArn: aws.String(arn)}
}

func newSNSFake() *fake {
	return &fake{failOn: map[string]error{}, subs: map[string][]types.Subscription{
		ordersTopic: {
			sub("sqs", "arn:aws:sqs:us-east-1:123456789012:e2e-orders", ordersTopic+":1"),
			sub("sqs", "arn:aws:sqs:us-east-1:123456789012:e2e-orders", ordersTopic+":2"),
			sub("lambda", "arn:aws:lambda:us-east-1:123456789012:function:e2e-enrich-orders", ordersTopic+":3"),
			sub("email", "ada@example.com", "PendingConfirmation"),
			sub("https", "https://hooks.example.com/in?token=secret", ordersTopic+":4"),
		},
	}}
}

func TestDiscoverDrawsSubscriptionLineage(t *testing.T) {
	f := newSNSFake()
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"zone": "prod"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: "mrn://asset/topic/sns@prod/e2e-order-events", Target: "mrn://asset/queue/sqs@prod/e2e-orders", Type: "FEEDS"},
		{Source: "mrn://asset/topic/sns@prod/e2e-order-events", Target: "mrn://asset/function/lambda@prod/e2e-enrich-orders", Type: "FEEDS"},
	}, res.Lineage)

	res, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"discover_subscriptions": false})
	require.NoError(t, err)
	assert.Empty(t, res.Lineage)
}

// A run that sent the topic without its edges would remove them, so a failed subscription read fails the run.
func TestDiscoverFailsWhenSubscriptionsCannotBeRead(t *testing.T) {
	f := newSNSFake()
	f.failOn["ListSubscriptionsByTopic"] = &smithy.GenericAPIError{Code: "AuthorizationError"}
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{})
	assert.Error(t, err)
}

// A topic the login may list but not read is still there, so it is sent by its name with its subscriptions.
func TestDiscoverSendsTheNameOfATopicThatCannotBeRead(t *testing.T) {
	const billing = "arn:aws:sns:us-east-1:123456789012:billing"
	f := newSNSFake()
	f.subs[billing] = nil
	f.failOn[ordersTopic] = &smithy.GenericAPIError{Code: "AuthorizationError"}
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"zone": "prod"})
	require.NoError(t, err)
	require.Len(t, res.Assets, 2)
	assert.Len(t, res.Lineage, 2)
	for _, a := range res.Assets {
		assert.Equal(t, "Topic", a.Type)
		if *a.Name == "e2e-order-events" {
			assert.Equal(t, "mrn://asset/topic/sns@prod/e2e-order-events", *a.MRN)
			assert.Empty(t, a.Metadata)
		}
	}

	f.failOn[billing] = f.failOn[ordersTopic]
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{})
	require.Error(t, err, "a run that read no topic at all has read nothing")

	f.failOn[billing] = nil
	f.failOn[ordersTopic] = &types.NotFoundException{}
	res, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{})
	require.NoError(t, err)
	assert.Len(t, res.Assets, 1, "one deleted during the run is gone")
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	assert.True(t, ToolSpecs()[0].ReadOnly())
}

func toolReq(params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: toolSubscriptions, Params: params, Identity: "user:ada@example.com", Origin: "task_run:1"}
}

func TestTopicSubscriptions(t *testing.T) {
	f := newSNSFake()
	s := f.source()
	ctx := context.Background()

	_, err := s.ExecuteTool(ctx, pluginsdk.RawConfig{}, toolReq(map[string]any{"topic": "e2e-order-events"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "an empty tools.topics allows none")

	cfg := pluginsdk.RawConfig{"tools": map[string]any{"topics": []any{"e2e-*"}}}
	_, err = s.ExecuteTool(ctx, cfg, toolReq(map[string]any{"topic": "e2e-missing"}))
	assert.Equal(t, codes.NotFound, status.Code(err))

	res, err := s.ExecuteTool(ctx, cfg, toolReq(map[string]any{"topic": "e2e-order-events"}))
	require.NoError(t, err)
	var out struct {
		TopicArn      string           `json:"topic_arn"`
		Subscriptions []map[string]any `json:"subscriptions"`
		ByProtocol    map[string]int   `json:"by_protocol"`
		Pending       int              `json:"pending"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, ordersTopic, out.TopicArn)
	assert.Equal(t, 1, out.Pending)
	assert.Equal(t, map[string]int{"sqs": 2, "lambda": 1, "email": 1, "https": 1}, out.ByProtocol)
	require.Len(t, out.Subscriptions, 5)
	assert.Equal(t, map[string]any{"protocol": "email", "confirmed": false}, out.Subscriptions[3], "an email address is never returned")
	assert.Equal(t, "https://hooks.example.com", out.Subscriptions[4]["endpoint"], "an HTTP endpoint is cut to scheme and host")
	assert.NotContains(t, string(res.Output), "secret")
	assert.NotContains(t, string(res.Output), "ada@example.com")
}
