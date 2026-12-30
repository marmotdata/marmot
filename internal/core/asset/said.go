package asset

import (
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// testDay is the key under which a source's fact, such as a unique key or a list of accepted values, holds the day a test last showed it to be so.
const testDay = "tested"

// WithoutTestDays is metadata without the days its facts were last tested, and whether it had any. A list it changes is a copy.
func WithoutTestDays(metadata map[string]interface{}) (map[string]interface{}, bool) {
	var out map[string]interface{}
	for key, value := range metadata {
		facts, ok := value.([]interface{})
		if !ok {
			continue
		}
		var bare []interface{}
		for i, f := range facts {
			fact, _ := f.(map[string]interface{})
			if _, dated := fact[testDay]; !dated {
				continue
			}
			if bare == nil {
				bare = append(bare, facts...)
			}
			without := make(map[string]interface{}, len(fact))
			for k, v := range fact {
				if k != testDay {
					without[k] = v
				}
			}
			bare[i] = without
		}
		if bare == nil {
			continue
		}
		if out == nil {
			out = make(map[string]interface{}, len(metadata))
			for k, v := range metadata {
				out[k] = v
			}
		}
		out[key] = bare
	}
	if out == nil {
		return metadata, false
	}
	return out, true
}

// onlyNewDays reports whether metadata differs in nothing but the days its facts were tested, if at all.
func onlyNewDays(old, now map[string]interface{}) bool {
	a, _ := WithoutTestDays(old)
	b, _ := WithoutTestDays(now)
	return reflect.DeepEqual(a, b)
}

// isNowOfType reports whether an asset is of another type than it says: its MRN names the type its sources give, as after a move, and not the one it has. An asset that another was merged into keeps its own.
func isNowOfType(a *Asset, said string) bool {
	if said == "" || said == a.Type || a.MRN == nil {
		return false
	}
	is, err := mrn.ParseMRN(*a.MRN)
	if err != nil {
		return false
	}
	named := func(t string) bool {
		m, err := mrn.ParseMRN(mrn.New(t, "provider", "name"))
		return err == nil && m.Type == is.Type
	}
	return named(said) && !named(a.Type)
}

// madeUpSentences are what plugins write as the description of what has none. {name} is the asset's name and the others are keys of its metadata.
var madeUpSentences = []string{
	"PostgreSQL database {name}",
	"PostgreSQL table {schema}.{table_name} in database {database}",
	"PostgreSQL view {schema}.{table_name} in database {database}",
	"PostgreSQL materialized view {schema}.{table_name} in database {database}",
	"TimescaleDB hypertable {schema}.{table_name} in database {database}",
	"TimescaleDB continuous aggregate {schema}.{table_name} in database {database}",
	"MySQL table {schema}.{table_name} in database {database}",
	"MySQL view {schema}.{table_name} in database {database}",
	"RisingWave table {schema}.{table_name} in database {database}",
	"RisingWave materialized view {schema}.{table_name} in database {database}",
	"RisingWave view {schema}.{table_name} in database {database}",
	"RisingWave source {schema}.{table_name} in database {database}",
	"RisingWave sink {schema}.{table_name} in database {database}",
	"RisingWave index {schema}.{table_name} in database {database}",
	"RisingWave function {schema}.{name} in database {database}",
	"BigQuery dataset {name} in project {project_id}",
	"BigQuery table {dataset_id}.{table_id} in project {project_id}",
	"BigQuery view {dataset_id}.{table_id} in project {project_id}",
	"BigQuery external table {dataset_id}.{table_id} in project {project_id}",
	"MongoDB database {name}",
	"MongoDB collection {database}.{collection}",
	"MongoDB view {database}.{collection}",
	"Couchbase bucket {name}",
	"Couchbase collection {bucket}.{scope}.{collection}",
	"Elasticsearch index {index_name} in cluster {cluster}",
	"Elasticsearch data stream {data_stream_name} in cluster {cluster}",
	"Elasticsearch alias {alias_name} in cluster {cluster}",
	"OpenSearch index {index_name} in cluster {cluster}",
	"OpenSearch data stream {data_stream_name} in cluster {cluster}",
	"OpenSearch alias {alias_name} in cluster {cluster}",
	"Firestore database {database_id}",
	"Firestore collection {collection_path} in database {database_id}",
	"Firebase Realtime Database instance {instance_id}",
	"Weaviate alias of collection {collection_name}",
	"OpenAPI service: {name}",
	"AsyncAPI service: {name}",
	"Channel: {channel_name}",
	"WebSocket channel: {channel_name}",
	"AMQP exchange for channel {channel_name}",
	"AMQP queue for channel {channel_name}",
	"Anypoint MQ Exchange for channel {channel_name}",
	"Anypoint MQ FIFOQueue for channel {channel_name}",
	"Anypoint MQ Queue for channel {channel_name}",
	"Google Pub/Sub topic for channel {channel_name}",
	"HTTP endpoint for channel {channel_name}",
	"IBM MQ queue for channel {channel_name}",
	"IBM MQ topic for channel {channel_name}",
	"JMS Queue for channel {channel_name}",
	"JMS Topic for channel {channel_name}",
	"Kafka topic for channel {channel_name}",
	"MQTT topic for channel {channel_name}",
	"NATS subject for channel {channel_name}",
	"Pulsar topic for channel {channel_name}",
	"SNS topic for channel {channel_name}",
	"SQS queue for channel {channel_name}",
	"Solace queue for channel {channel_name}",
	"Solace topic for channel {channel_name}",
}

var blank = regexp.MustCompile(`\{(\w+)\}`)

// ownName are the keys that hold an asset's own name.
var ownName = []string{"name", "table_name", "table_id", "collection", "index_name", "data_stream_name", "alias_name"}

// isMadeUp reports whether a description is the sentence a plugin writes for this very asset when the source has no description, as old versions of them will go on to. Anything else is somebody's word.
func isMadeUp(f ContributionFields) bool { return isSentenceOf(f, false) }

// isCopyOfMadeUp is isMadeUp for the place of people's words, where an old release put a copy. A person may have typed the like of another plugin's sentence there, so the asset has to say everything the sentence does, and be of the system it names when that is all there is to tell.
func isCopyOfMadeUp(f ContributionFields) bool { return isSentenceOf(f, true) }

func isSentenceOf(f ContributionFields, certain bool) bool {
	said := *f.Description
	return slices.ContainsFunc(madeUpSentences, func(sentence string) bool {
		if certain && strings.Count(sentence, "{") == strings.Count(sentence, "{name}") && !slices.ContainsFunc(f.Providers, func(p string) bool { return p != "" && strings.HasPrefix(sentence, p+" ") }) {
			return false
		}
		if start, _, _ := strings.Cut(sentence, "{"); !strings.HasPrefix(said, start) {
			return false
		}
		pattern, last := "", 0
		for _, at := range blank.FindAllStringSubmatchIndex(sentence, -1) {
			key := sentence[at[2]:at[3]]
			value, known := f.Metadata[key].(string)
			if !known && f.Name != nil && slices.Contains(ownName, key) {
				value, known = *f.Name, true
			}
			// A plugin that doesn't tell the place in the metadata still names it in the sentence.
			fill := `[^,;:\n]+`
			switch {
			case known:
				fill = regexp.QuoteMeta(value)
			case certain:
				return false
			}
			pattern += regexp.QuoteMeta(sentence[last:at[0]]) + fill
			last = at[1]
		}
		is, err := regexp.MatchString("^"+pattern+regexp.QuoteMeta(sentence[last:])+"$", said)
		return err == nil && is
	})
}

// madeUpBy are the plugins that sent these sentences.
var madeUpBy = []string{"asyncapi", "bigquery", "couchbase", "elasticsearch", "firebase", "mongodb", "mysql", "openapi", "opensearch", "postgresql", "risingwave", "timescale", "weaviate"}

// leavesOutOnlyWhatIsGone reports whether an asset a writer sends without a description has none in the source. The plugins that put a sentence in its place say so, while others also leave out a comment they could not read.
func leavesOutOnlyWhatIsGone(writer string) bool {
	return slices.Contains(madeUpBy, strings.ToLower(ParseWriter(writer).Source))
}

// describes is the description a writer gives, and the one it made up when there is no other.
func describes(role string, f ContributionFields) (said, madeUp *string) {
	switch {
	case f.Description == nil || *f.Description == "":
		return nil, nil
	case role == RoleManual || !isMadeUp(f):
		return f.Description, nil
	}
	if comment := commentIn(f); comment != nil {
		return comment, nil
	}
	return nil, f.Description
}

// ShowsMadeUp reports whether an asset shows a description made up by a source.
func ShowsMadeUp(a *Asset) bool {
	return a != nil && a.Description != nil && *a.Description != "" && isMadeUp(ContributionFields{Name: a.Name, Type: a.Type, Providers: a.Providers, Description: a.Description, Metadata: a.Metadata})
}

// HoldsCopy reports whether a sentence a source made up stands in the place of people's words.
func HoldsCopy(a *Asset) bool {
	return a != nil && a.UserDescription != nil && *a.UserDescription != "" && isCopyOfMadeUp(ContributionFields{Name: a.Name, Providers: a.Providers, Description: a.UserDescription, Metadata: a.Metadata})
}

// SaysMore reports whether an asset shows a description made up by a source while a source with these fields has a real one, as on assets last written before the two were told apart.
func SaysMore(a *Asset, role string, f ContributionFields) bool {
	said, _ := describes(role, f)
	return said != nil && ShowsMadeUp(a) && *said != *a.Description
}

// saidByServer reports whether MySQL or MariaDB itself put the comment there: a view can have none, so every one says "VIEW", or what is wrong with it.
func saidByServer(providers []string, comment string) bool {
	return (slices.Contains(providers, "MySQL") || slices.Contains(providers, "MariaDB")) &&
		(comment == "VIEW" || strings.HasPrefix(comment, "View '") && strings.Contains(comment, "' references invalid table(s)"))
}

// commentIn is what someone wrote on the asset in the source itself, which some plugins send among the metadata beside a description they made up.
func commentIn(f ContributionFields) *string {
	for _, key := range []string{"comment", "description"} {
		said, _ := f.Metadata[key].(string)
		if strings.TrimSpace(said) != "" && !saidByServer(f.Providers, said) {
			return &said
		}
	}
	return nil
}
