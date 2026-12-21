package lambda

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// functionMRN is the single place a Lambda function MRN is built. The account is the zone, so the path is the function name alone.
func (s *Source) functionMRN(name string) string {
	return s.config.AssetMRN("Function", "Lambda", name)
}

// functionName returns the function an ARN names, without the version or alias a qualified ARN adds, since every version is the same function asset.
func functionName(a arn.ARN) (string, bool) {
	parts := strings.Split(a.Resource, ":")
	if a.Service != "lambda" || len(parts) < 2 || parts[0] != "function" || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

// nativeMRN maps the ARN of a resource another plugin catalogues onto the MRN that plugin gives it, so an edge to it joins the two plugins' assets: plugins/sqs for a queue, plugins/sns for a topic, plugins/kinesis for a stream, plugins/dynamodb for the table behind a stream, plugins/s3 for a bucket, and this plugin for another function. It carries the function's zone, since the zone stands for the AWS account, and reports false for a resource in another account or region, which a pipeline over this account never catalogues, and for every other service.
func nativeMRN(zone string, fn arn.ARN, a arn.ARN) (string, bool) {
	if a.Service == "s3" {
		// A bucket ARN names neither account nor region: the bucket is the part before any key.
		bucket, _, _ := strings.Cut(a.Resource, "/")
		if bucket == "" {
			return "", false
		}
		p, _ := projection.Lookup("S3")
		return mrn.Asset(p.ContainerType, p.Provider, bucket).WithZone(zone).String(), true
	}
	if a.AccountID != fn.AccountID || a.Region != fn.Region {
		return "", false
	}
	var m mrn.MRN
	switch a.Service {
	case "sqs":
		if a.Resource == "" {
			return "", false
		}
		p, _ := projection.Lookup("SQS")
		m = mrn.Asset("Queue", p.Provider, a.Resource)
	case "sns":
		if a.Resource == "" {
			return "", false
		}
		p, _ := projection.Lookup("SNS")
		m = mrn.Asset(p.TopicType, p.Provider, a.Resource)
	case "lambda":
		name, ok := functionName(a)
		if !ok {
			return "", false
		}
		p, _ := projection.Lookup("Lambda")
		m = mrn.Asset("Function", p.Provider, name)
	case "kinesis":
		name, ok := strings.CutPrefix(a.Resource, "stream/")
		if !ok || name == "" || strings.Contains(name, "/") {
			return "", false
		}
		p, _ := projection.Lookup("Kinesis")
		m = mrn.Asset(p.TopicType, p.Provider, name)
	case "dynamodb":
		// table/<name>/stream/<label>: a stream's records are the table's changes, so the edge starts at the table.
		parts := strings.Split(a.Resource, "/")
		if len(parts) < 2 || parts[0] != "table" || parts[1] == "" {
			return "", false
		}
		p, _ := projection.Lookup("DynamoDB")
		m = p.TableMRN(p.TableType, "", "", parts[1])
	default:
		return "", false
	}
	return m.WithZone(zone).String(), true
}

// kafkaTopicMRN maps a topic a Kafka event source reads onto the MRN plugins/kafka gives it. A self-managed cluster's first bootstrap server becomes a host hint, which Marmot resolves to the zone of the Kafka pipeline reading that host. An Amazon MSK event source names its cluster by ARN only, so its topics carry no zone and join a Kafka pipeline that has none.
func kafkaTopicMRN(topic, bootstrapServer string) string {
	p, _ := projection.Lookup("Kafka")
	return mrn.Asset(p.TopicType, p.Provider, topic).WithHost(bootstrapServer).String()
}
