package lambda

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/smithy-go"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Edge types: an event source FEEDS the function and the function FEEDS where its successful results go; a dead letter queue, and any destination for failed events, is a DLQ edge, as plugins/sqs draws between a queue and its dead letter queue.
const (
	edgeFeeds = "FEEDS"
	edgeDLQ   = "DLQ"
)

// selfManagedKafka is the endpoint key of a self-managed Kafka event source's bootstrap servers.
const selfManagedKafka = "KAFKA_BOOTSTRAP_SERVERS"

// edgeSet collects edges once each: Marmot keeps one edge per pair of assets.
type edgeSet struct {
	edges []pluginsdk.LineageEdge
	seen  map[[2]string]bool
}

func (e *edgeSet) add(source, target, edgeType string) {
	if e.seen == nil {
		e.seen = map[[2]string]bool{}
	}
	key := [2]string{source, target}
	if source == target || e.seen[key] {
		return
	}
	e.seen[key] = true
	e.edges = append(e.edges, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// discoverLineage draws the edges of the functions this run catalogued: from their event source mappings, to their dead letter queues, and to the destinations of asynchronous invocations.
func (s *Source) discoverLineage(ctx context.Context, functions []types.FunctionConfiguration) ([]pluginsdk.LineageEdge, error) {
	byName := make(map[string]arn.ARN, len(functions))
	var set edgeSet
	for _, fn := range functions {
		fnArn, err := arn.Parse(aws.ToString(fn.FunctionArn))
		if err != nil {
			continue
		}
		name := aws.ToString(fn.FunctionName)
		byName[name] = fnArn
		self := s.functionMRN(name)
		if fn.DeadLetterConfig != nil {
			s.destinationEdge(&set, fnArn, self, aws.ToString(fn.DeadLetterConfig.TargetArn), edgeDLQ)
		}

		invoke, err := s.eventInvokeConfig(ctx, name)
		if err != nil {
			return nil, err
		}
		if invoke != nil && invoke.DestinationConfig != nil {
			d := invoke.DestinationConfig
			if d.OnSuccess != nil {
				s.destinationEdge(&set, fnArn, self, aws.ToString(d.OnSuccess.Destination), edgeFeeds)
			}
			if d.OnFailure != nil {
				s.destinationEdge(&set, fnArn, self, aws.ToString(d.OnFailure.Destination), edgeDLQ)
			}
		}
	}

	mappings, err := s.eventSourceMappings(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range mappings {
		mapped, err := arn.Parse(aws.ToString(m.FunctionArn))
		if err != nil {
			continue
		}
		name, ok := functionName(mapped)
		if !ok {
			continue
		}
		fnArn, catalogued := byName[name]
		if !catalogued {
			continue
		}
		self := s.functionMRN(name)
		for _, source := range s.eventSources(fnArn, m) {
			set.add(source, self, edgeFeeds)
		}
		if d := m.DestinationConfig; d != nil && d.OnFailure != nil {
			s.destinationEdge(&set, fnArn, self, aws.ToString(d.OnFailure.Destination), edgeDLQ)
		}
	}
	return set.edges, nil
}

// destinationEdge adds an edge from a function to a destination ARN that another plugin catalogues.
func (s *Source) destinationEdge(set *edgeSet, fnArn arn.ARN, self, destination, edgeType string) {
	a, err := arn.Parse(destination)
	if err != nil {
		return
	}
	if target, ok := nativeMRN(s.config.Zone, fnArn, a); ok {
		set.add(self, target, edgeType)
	}
}

// eventSources returns the MRNs of the assets an event source mapping reads: the queue, stream or table its ARN names, or each topic of a Kafka source. Sources no plugin catalogues, such as Amazon MQ or DocumentDB, have none.
func (s *Source) eventSources(fnArn arn.ARN, m types.EventSourceMappingConfiguration) []string {
	if m.SelfManagedEventSource != nil {
		servers := m.SelfManagedEventSource.Endpoints[selfManagedKafka]
		if len(servers) == 0 {
			return nil
		}
		var out []string
		for _, t := range m.Topics {
			out = append(out, kafkaTopicMRN(t, servers[0]))
		}
		return out
	}
	a, err := arn.Parse(aws.ToString(m.EventSourceArn))
	if err != nil {
		return nil
	}
	if a.Service == "kafka" {
		if a.AccountID != fnArn.AccountID || a.Region != fnArn.Region {
			return nil
		}
		var out []string
		for _, t := range m.Topics {
			out = append(out, kafkaTopicMRN(t, ""))
		}
		return out
	}
	if source, ok := nativeMRN(s.config.Zone, fnArn, a); ok {
		return []string{source}
	}
	return nil
}

func (s *Source) eventSourceMappings(ctx context.Context) ([]types.EventSourceMappingConfiguration, error) {
	var out []types.EventSourceMappingConfiguration
	paginator := lambda.NewListEventSourceMappingsPaginator(s.client, &lambda.ListEventSourceMappingsInput{})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing event source mappings: %w", err)
		}
		out = append(out, page.EventSourceMappings...)
	}
	return out, nil
}

// eventInvokeConfig reads the asynchronous invocation settings of a function's unqualified ARN, or nil when it has none. Settings made on a version or alias alone are not read.
func (s *Source) eventInvokeConfig(ctx context.Context, function string) (*lambda.GetFunctionEventInvokeConfigOutput, error) {
	out, err := s.client.GetFunctionEventInvokeConfig(ctx, &lambda.GetFunctionEventInvokeConfigInput{FunctionName: aws.String(function)})
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "ResourceNotFoundException" {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the asynchronous invocation settings of function %s: %w", function, err)
	}
	return out, nil
}
