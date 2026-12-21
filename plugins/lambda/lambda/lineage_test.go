package lambda

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustARN(t *testing.T, s string) arn.ARN {
	t.Helper()
	a, err := arn.Parse(s)
	require.NoError(t, err)
	return a
}

// Each MRN is the one the plugin that owns the resource gives it, as that plugin's test/e2e/plugins/<name>/expected.json asserts, so the edges join across plugins.
func TestNativeMRNJoinsTheOwningPlugins(t *testing.T) {
	fn := mustARN(t, acct+"e2e-enrich-orders")
	for in, want := range map[string]string{
		"arn:aws:sqs:us-east-1:123456789012:e2e-orders":                                           "mrn://asset/queue/sqs@z/e2e-orders",
		"arn:aws:sqs:us-east-1:123456789012:e2e-ledger.fifo":                                      "mrn://asset/queue/sqs@z/e2e-ledger.fifo",
		"arn:aws:sns:us-east-1:123456789012:e2e-order-events":                                     "mrn://asset/topic/sns@z/e2e-order-events",
		"arn:aws:kinesis:us-east-1:123456789012:stream/e2e-clicks":                                "mrn://asset/stream/kinesis@z/e2e-clicks",
		"arn:aws:dynamodb:us-east-1:123456789012:table/e2e-orders/stream/2026-01-01T00:00:00.000": "mrn://asset/table/dynamodb@z/e2e-orders",
		"arn:aws:s3:::e2e-landing":                                                                "mrn://asset/bucket/s3@z/e2e-landing",
		acct + "e2e-notify":                                                                       "mrn://asset/function/lambda@z/e2e-notify",
		acct + "e2e-notify:live":                                                                  "mrn://asset/function/lambda@z/e2e-notify",
	} {
		got, ok := nativeMRN("z", fn, mustARN(t, in))
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	// The Kafka form is plugins/kafka's, as test/e2e/plugins/kafka/expected.json asserts it, with the host as a hint Marmot resolves to a zone.
	assert.Equal(t, "mrn://asset/topic/kafka/orders", kafkaTopicMRN("orders", ""))
	assert.Equal(t, "mrn://asset/topic/kafka@host=broker-1.example.com:9092/orders", kafkaTopicMRN("orders", "broker-1.example.com:9092"))
}

func TestNativeMRNSkipsOtherAccountsRegionsAndServices(t *testing.T) {
	fn := mustARN(t, acct+"f")
	for _, in := range []string{
		"arn:aws:sqs:eu-west-1:123456789012:orders",
		"arn:aws:sqs:us-east-1:999999999999:orders",
		"arn:aws:events:us-east-1:123456789012:event-bus/default",
		"arn:aws:mq:us-east-1:123456789012:broker:b:b-1",
		"arn:aws:lambda:us-east-1:123456789012:layer:x:1",
	} {
		_, ok := nativeMRN("", fn, mustARN(t, in))
		assert.False(t, ok, in)
	}
}

func TestDiscoverDrawsLineage(t *testing.T) {
	f := newFake()
	f.addFunction("e2e-enrich-orders", func(fn *types.FunctionConfiguration) {
		fn.DeadLetterConfig = &types.DeadLetterConfig{TargetArn: aws.String("arn:aws:sqs:us-east-1:123456789012:e2e-orders-dlq")}
	})
	f.addFunction("e2e-notify")
	f.invoke["e2e-enrich-orders"] = types.FunctionEventInvokeConfig{DestinationConfig: &types.DestinationConfig{
		OnSuccess: &types.OnSuccess{Destination: aws.String("arn:aws:sns:us-east-1:123456789012:e2e-order-events")},
		OnFailure: &types.OnFailure{Destination: aws.String("arn:aws:events:us-east-1:123456789012:event-bus/default")},
	}}
	f.mappings = []types.EventSourceMappingConfiguration{
		{FunctionArn: aws.String(acct + "e2e-enrich-orders"), EventSourceArn: aws.String("arn:aws:sqs:us-east-1:123456789012:e2e-orders")},
		{FunctionArn: aws.String(acct + "e2e-enrich-orders:live"), EventSourceArn: aws.String("arn:aws:kinesis:us-east-1:123456789012:stream/e2e-clicks"),
			DestinationConfig: &types.DestinationConfig{OnFailure: &types.OnFailure{Destination: aws.String("arn:aws:s3:::e2e-landing")}}},
		{FunctionArn: aws.String(acct + "e2e-notify"), EventSourceArn: aws.String("arn:aws:dynamodb:us-east-1:123456789012:table/e2e-orders/stream/2026")},
		{FunctionArn: aws.String(acct + "e2e-notify"), EventSourceArn: aws.String("arn:aws:kafka:us-east-1:123456789012:cluster/c/1"), Topics: []string{"orders"}},
		{FunctionArn: aws.String(acct + "e2e-notify"), SelfManagedEventSource: &types.SelfManagedEventSource{Endpoints: map[string][]string{selfManagedKafka: {"broker-1:9092", "broker-2:9092"}}}, Topics: []string{"payments.v1"}},
		// A function this run did not catalogue gets no edges.
		{FunctionArn: aws.String(acct + "elsewhere"), EventSourceArn: aws.String("arn:aws:sqs:us-east-1:123456789012:e2e-orders")},
	}

	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"zone": "z"})
	require.NoError(t, err)
	fnE, fnN := "mrn://asset/function/lambda@z/e2e-enrich-orders", "mrn://asset/function/lambda@z/e2e-notify"
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: fnE, Target: "mrn://asset/queue/sqs@z/e2e-orders-dlq", Type: "DLQ"},
		{Source: fnE, Target: "mrn://asset/topic/sns@z/e2e-order-events", Type: "FEEDS"},
		{Source: "mrn://asset/queue/sqs@z/e2e-orders", Target: fnE, Type: "FEEDS"},
		{Source: "mrn://asset/stream/kinesis@z/e2e-clicks", Target: fnE, Type: "FEEDS"},
		{Source: fnE, Target: "mrn://asset/bucket/s3@z/e2e-landing", Type: "DLQ"},
		{Source: "mrn://asset/table/dynamodb@z/e2e-orders", Target: fnN, Type: "FEEDS"},
		{Source: "mrn://asset/topic/kafka/orders", Target: fnN, Type: "FEEDS"},
		{Source: "mrn://asset/topic/kafka@host=broker-1:9092/payments.v1", Target: fnN, Type: "FEEDS"},
	}, res.Lineage)

	res, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"discover_lineage": false})
	require.NoError(t, err)
	assert.Empty(t, res.Lineage)
}

// A run that sent the functions without their edges would remove them, so a failed lineage read fails the run.
func TestDiscoverFailsWhenLineageCannotBeRead(t *testing.T) {
	for _, call := range []string{"ListEventSourceMappings", "GetFunctionEventInvokeConfig"} {
		f := newFake()
		f.addFunction("e2e-notify")
		f.failOn[call] = apiErr("AccessDeniedException")
		_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{})
		assert.Error(t, err, call)
	}
}
