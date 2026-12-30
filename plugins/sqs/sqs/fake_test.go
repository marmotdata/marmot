package sqs

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const fakeURL = "https://sqs.us-east-1.amazonaws.com/123456789012/"

func queueArn(name string) string { return "arn:aws:sqs:us-east-1:123456789012:" + name }

// fake is an in-memory SQS holding queues by name, each with its attributes. failOn makes the named call fail.
type fake struct {
	queues map[string]map[string]string
	failOn map[string]error
	moves  []*sqs.StartMessageMoveTaskInput
	purged []string
}

func newFake() *fake {
	return &fake{queues: map[string]map[string]string{}, failOn: map[string]error{}}
}

func apiErr(code string) error { return &smithy.GenericAPIError{Code: code, Message: code} }

// add creates a queue holding messages, sending its failures to dlq when that is set.
func (f *fake) add(name string, messages int, dlq string) {
	a := map[string]string{
		"QueueArn":                              queueArn(name),
		"CreatedTimestamp":                      "1700000000",
		"ApproximateNumberOfMessages":           strconv.Itoa(messages),
		"ApproximateNumberOfMessagesNotVisible": "1",
		"ApproximateNumberOfMessagesDelayed":    "0",
	}
	if dlq != "" {
		policy, _ := json.Marshal(map[string]string{"deadLetterTargetArn": queueArn(dlq), "maxReceiveCount": "3"})
		a["RedrivePolicy"] = string(policy)
	}
	f.queues[name] = a
}

func (f *fake) source() *Source {
	return &Source{newClient: func(context.Context, *Config) (sqsAPI, error) { return f, nil }}
}

func (f *fake) name(url *string) string { return aws.ToString(url)[len(fakeURL):] }

func (f *fake) ListQueues(_ context.Context, _ *sqs.ListQueuesInput, _ ...func(*sqs.Options)) (*sqs.ListQueuesOutput, error) {
	out := &sqs.ListQueuesOutput{}
	for name := range f.queues {
		out.QueueUrls = append(out.QueueUrls, fakeURL+name)
	}
	return out, f.failOn["ListQueues"]
}

func (f *fake) GetQueueAttributes(_ context.Context, in *sqs.GetQueueAttributesInput, _ ...func(*sqs.Options)) (*sqs.GetQueueAttributesOutput, error) {
	if err := f.failOn["GetQueueAttributes"]; err != nil {
		return nil, err
	}
	if err := f.failOn[f.name(in.QueueUrl)]; err != nil {
		return nil, err
	}
	a, ok := f.queues[f.name(in.QueueUrl)]
	if !ok {
		return nil, apiErr("AWS.SimpleQueueService.NonExistentQueue")
	}
	out := map[string]string{}
	for _, n := range in.AttributeNames {
		if n == types.QueueAttributeNameAll {
			return &sqs.GetQueueAttributesOutput{Attributes: a}, nil
		}
		if v, ok := a[string(n)]; ok {
			out[string(n)] = v
		}
	}
	return &sqs.GetQueueAttributesOutput{Attributes: out}, nil
}

func (f *fake) ListQueueTags(context.Context, *sqs.ListQueueTagsInput, ...func(*sqs.Options)) (*sqs.ListQueueTagsOutput, error) {
	return &sqs.ListQueueTagsOutput{}, nil
}

func (f *fake) GetQueueUrl(_ context.Context, in *sqs.GetQueueUrlInput, _ ...func(*sqs.Options)) (*sqs.GetQueueUrlOutput, error) {
	if err := f.failOn["GetQueueUrl"]; err != nil {
		return nil, err
	}
	if _, ok := f.queues[aws.ToString(in.QueueName)]; !ok {
		return nil, apiErr("AWS.SimpleQueueService.NonExistentQueue")
	}
	return &sqs.GetQueueUrlOutput{QueueUrl: aws.String(fakeURL + aws.ToString(in.QueueName))}, nil
}

func (f *fake) StartMessageMoveTask(_ context.Context, in *sqs.StartMessageMoveTaskInput, _ ...func(*sqs.Options)) (*sqs.StartMessageMoveTaskOutput, error) {
	if err := f.failOn["StartMessageMoveTask"]; err != nil {
		return nil, err
	}
	f.moves = append(f.moves, in)
	return &sqs.StartMessageMoveTaskOutput{TaskHandle: aws.String("handle-1")}, nil
}

func (f *fake) PurgeQueue(_ context.Context, in *sqs.PurgeQueueInput, _ ...func(*sqs.Options)) (*sqs.PurgeQueueOutput, error) {
	if err := f.failOn["PurgeQueue"]; err != nil {
		return nil, err
	}
	name := f.name(in.QueueUrl)
	f.purged = append(f.purged, name)
	f.queues[name]["ApproximateNumberOfMessages"] = "0"
	return &sqs.PurgeQueueOutput{}, nil
}

func toolConfig(queues []any, allowPurge bool) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"credentials": map[string]any{"region": "us-east-1"},
		"tools":       map[string]any{"queues": queues, "allow_purge": allowPurge},
	}
}

func toolReq(tool string, params map[string]any, precondition string) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: "task_run:1", Precondition: precondition}
}
