package sns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the tools may read, on top of what the AWS principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. An empty list allows none.
type ToolsConfig struct {
	Topics []string `json:"topics,omitempty" label:"Topics" description:"Topic names, or glob patterns such as orders-*, whose subscriptions tools may read. Empty allows none"`
}

func (t ToolsConfig) validate() error {
	for _, e := range t.Topics {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("tools.topics: an entry is empty")
		}
		if _, err := path.Match(e, ""); err != nil {
			return fmt.Errorf("tools.topics: %q is not a name or glob pattern: %w", e, err)
		}
	}
	return nil
}

func (t ToolsConfig) allows(topic string) bool {
	for _, e := range t.Topics {
		if ok, _ := path.Match(strings.TrimSpace(e), topic); ok {
			return true
		}
	}
	return false
}

const (
	kindTopic           pluginsdk.TargetKind = "sns/topic"
	toolSubscriptions                        = "get_topic_subscriptions"
	topicNamePattern                         = `[A-Za-z0-9_-]{1,256}(\.fifo)?`
	maxTopicName                             = 261
	maxSubscriptionsOut                      = 500
)

// ToolSpecs is the plugin's tool manifest: one read of a topic's subscriptions. No tool publishes, subscribes or changes a topic.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolSubscriptions, Version: 1,
			Title:       "Read a topic's subscriptions",
			Description: "Returns an SNS topic's subscriptions, up to 500, each with its protocol, whether it is confirmed, and its endpoint for queues, functions, Firehose streams and apps. Email and SMS endpoints are left out, and an HTTP endpoint is cut to its scheme and host.",
			Targets:     []pluginsdk.TargetKind{kindTopic},
			Params: []pluginsdk.ToolParam{{
				Name: "topic", Description: "Name of the SNS topic, as the topic asset's name shows", Type: pluginsdk.ParamString,
				Required: true, MaxLength: maxTopicName, Pattern: topicNamePattern,
			}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

var (
	errOutOfScope = errors.New("outside the tools settings")
	errNotFound   = errors.New("not found")
)

// PlanTool has nothing to plan: the plugin's one tool only reads, and Serve refuses to plan a read before it gets here.
func (s *Source) PlanTool(context.Context, pluginsdk.RawConfig, pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	return nil, status.Error(codes.InvalidArgument, "the SNS tools only read: execute them directly")
}

// ExecuteTool runs a read.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	if req.Tool != toolSubscriptions {
		return nil, status.Errorf(codes.InvalidArgument, "unknown tool %q", req.Tool)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	name := req.StringParam("topic")
	if !config.Tools.allows(name) {
		return nil, wireError(fmt.Errorf("%w: tools.topics does not list topic %s", errOutOfScope, name))
	}
	c, err := s.clientFor(ctx, config)
	if err != nil {
		return nil, err
	}
	result, err := readSubscriptions(ctx, c, name)
	return result, wireError(err)
}

// wireError gives a refusal the gRPC code that says what to do about it.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, errOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, errNotFound):
		return status.Error(codes.NotFound, err.Error())
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "NotFound", "NotFoundException":
			return status.Error(codes.NotFound, err.Error())
		case "AuthorizationError", "AccessDenied", "AccessDeniedException":
			return status.Error(codes.PermissionDenied, err.Error())
		}
	}
	return err
}

// topicArn finds a topic's ARN by its name, which is the last part of the ARN.
func topicArn(ctx context.Context, c snsAPI, name string) (string, error) {
	paginator := sns.NewListTopicsPaginator(c, &sns.ListTopicsInput{})
	for paginator.HasMorePages() {
		out, err := paginator.NextPage(ctx)
		if err != nil {
			return "", fmt.Errorf("listing topics: %w", err)
		}
		for _, t := range out.Topics {
			if a := aws.ToString(t.TopicArn); extractTopicName(a) == name {
				return a, nil
			}
		}
	}
	return "", fmt.Errorf("%w: SNS has no topic %s", errNotFound, name)
}

// subscriptionEndpoint is what the tool shows of an endpoint. Email addresses and phone numbers are people's contact details and are never returned, and an HTTP endpoint's path and query, which can carry a token, are cut.
func subscriptionEndpoint(protocol, endpoint string) string {
	switch protocol {
	case "sqs", "lambda", "firehose", "application":
		return endpoint
	case "http", "https":
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" {
			return ""
		}
		return u.Scheme + "://" + u.Host
	}
	return ""
}

func readSubscriptions(ctx context.Context, c snsAPI, name string) (*pluginsdk.ToolResult, error) {
	arn, err := topicArn(ctx, c, name)
	if err != nil {
		return nil, err
	}
	subs, err := listSubscriptions(ctx, c, arn, maxSubscriptionsOut)
	if err != nil {
		return nil, err
	}
	truncated := len(subs) > maxSubscriptionsOut
	if truncated {
		subs = subs[:maxSubscriptionsOut]
	}
	type subscription struct {
		Protocol        string `json:"protocol"`
		Confirmed       bool   `json:"confirmed"`
		SubscriptionArn string `json:"subscription_arn,omitempty"`
		Endpoint        string `json:"endpoint,omitempty"`
	}
	list := make([]subscription, 0, len(subs))
	byProtocol := map[string]int{}
	pending := 0
	for _, s := range subs {
		protocol := aws.ToString(s.Protocol)
		subArn := aws.ToString(s.SubscriptionArn)
		// SNS gives an unconfirmed subscription the ARN PendingConfirmation.
		confirmed := strings.HasPrefix(subArn, "arn:")
		if !confirmed {
			subArn = ""
			pending++
		}
		byProtocol[protocol]++
		list = append(list, subscription{Protocol: protocol, Confirmed: confirmed, SubscriptionArn: subArn, Endpoint: subscriptionEndpoint(protocol, aws.ToString(s.Endpoint))})
	}
	out, err := json.Marshal(map[string]any{
		"topic": name, "topic_arn": arn, "subscriptions": list,
		"by_protocol": byProtocol, "pending": pending, "truncated": truncated,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the subscriptions of topic %s: %w", name, err)
	}
	return &pluginsdk.ToolResult{
		Target: "topic/" + name, TargetKind: kindTopic,
		Summary: fmt.Sprintf("Topic %s has %d subscriptions, %d awaiting confirmation", name, len(list), pending),
		Output:  out,
	}, nil
}
