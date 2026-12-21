package sns

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// endpointMRN maps a subscription's endpoint onto the MRN the plugin that owns it gives the asset, plugins/sqs for a queue and plugins/lambda for a function, so the edge joins the two plugins' assets. It carries the topic's zone, since the zone stands for the AWS account, and reports false for any other protocol and for an endpoint in another account or region, which a pipeline over this account never catalogues.
func endpointMRN(zone, topicArn, protocol, endpoint string) (string, bool) {
	topic, err := arn.Parse(topicArn)
	if err != nil {
		return "", false
	}
	a, err := arn.Parse(endpoint)
	if err != nil || a.AccountID != topic.AccountID || a.Region != topic.Region {
		return "", false
	}
	switch {
	case protocol == "sqs" && a.Service == "sqs" && a.Resource != "":
		p, _ := projection.Lookup("SQS")
		return mrn.Asset("Queue", p.Provider, a.Resource).WithZone(zone).String(), true
	case protocol == "lambda" && a.Service == "lambda":
		// function:name, or function:name:qualifier for a version or alias, which is the same function asset.
		parts := strings.Split(a.Resource, ":")
		if len(parts) < 2 || parts[0] != "function" || parts[1] == "" {
			return "", false
		}
		p, _ := projection.Lookup("Lambda")
		return mrn.Asset("Function", p.Provider, parts[1]).WithZone(zone).String(), true
	}
	return "", false
}
