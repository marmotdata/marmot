package datahub

import (
	"sort"
	"strings"
)

// The GraphQL operations the plugin sends, written against DataHub's published schema (datahub-graphql-core/src/main/resources/entity.graphql and search.graphql). Each has its own operation name so a request can be told apart without reading the query. All of them are queries.

const (
	opDatasets      = "marmotDatasets"
	opContainers    = "marmotContainers"
	opDashboards    = "marmotDashboards"
	opCharts        = "marmotCharts"
	opDataFlows     = "marmotDataFlows"
	opDataJobs      = "marmotDataJobs"
	opMLModels      = "marmotMLModels"
	opGlossaryNodes = "marmotGlossaryNodes"
	opGlossaryTerms = "marmotGlossaryTerms"
	opDomains       = "marmotDomains"
	opLineage       = "marmotLineage"
	opEntity        = "marmotEntity"
)

// lineagePage is how many upstream relationships one request asks for per entity; an entity with more is read on in pages by opLineage.
const lineagePage = 500

// fragments are the shared selections; withFragments appends the ones a query uses, since GraphQL rejects a document with a fragment it never spreads.
var fragments = map[string]string{
	"marmotOwnership": `fragment marmotOwnership on Ownership {
  owners {
    owner {
      __typename
      ... on CorpUser { urn username properties { displayName fullName email } }
      ... on CorpGroup { urn name properties { displayName email } }
    }
  }
}`,
	"marmotTags":     `fragment marmotTags on GlobalTags { tags { tag { urn properties { name } } } }`,
	"marmotTerms":    `fragment marmotTerms on GlossaryTerms { terms { term { urn properties { name } } } }`,
	"marmotDomain":   `fragment marmotDomain on DomainAssociation { domain { urn properties { name } } }`,
	"marmotParents":  `fragment marmotParents on ParentContainersResult { containers { urn properties { name } } }`,
	"marmotUpstream": `fragment marmotUpstream on EntityLineageResult { total relationships { type entity { urn type } } }`,
}

func withFragments(query string) string {
	names := make([]string, 0, len(fragments))
	for name := range fragments {
		if strings.Contains(query, "..."+name+" ") || strings.Contains(query, "..."+name+"}") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		query += fragments[name] + "\n"
	}
	return query
}

var datasetQuery = withFragments(`query marmotDatasets($input: ScrollAcrossEntitiesInput!, $withLineage: Boolean!, $lineageCount: Int!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on Dataset {
          platform { name }
          dataPlatformInstance { instanceId }
          properties { name qualifiedName description externalUrl customProperties { key value } }
          editableProperties { description }
          subTypes { typeNames }
          status { removed }
          container { urn }
          parentContainers { ...marmotParents }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
          schemaMetadata {
            primaryKeys
            fields {
              fieldPath nativeDataType type nullable description isPartOfKey
              tags { ...marmotTags }
              glossaryTerms { ...marmotTerms }
            }
          }
          editableSchemaMetadata {
            editableSchemaFieldInfo { fieldPath description tags { ...marmotTags } glossaryTerms { ...marmotTerms } }
          }
          siblings {
            isPrimary
            siblings {
              urn
              ... on Dataset { dataPlatformInstance { instanceId } subTypes { typeNames } properties { name customProperties { key value } } }
            }
          }
          fineGrainedLineages @include(if: $withLineage) { upstreams { urn path } downstreams { urn path } transformOperation }
          upstream: lineage(input: {direction: UPSTREAM, start: 0, count: $lineageCount}) @include(if: $withLineage) { ...marmotUpstream }
        }
      }
    }
  }
}
`)

var containerQuery = withFragments(`query marmotContainers($input: ScrollAcrossEntitiesInput!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on Container {
          platform { name }
          dataPlatformInstance { instanceId }
          properties { name qualifiedName description externalUrl customProperties { key value } }
          editableProperties { description }
          subTypes { typeNames }
          status { removed }
          container { urn }
          parentContainers { ...marmotParents }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
        }
      }
    }
  }
}
`)

var dashboardQuery = withFragments(`query marmotDashboards($input: ScrollAcrossEntitiesInput!, $withLineage: Boolean!, $lineageCount: Int!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on Dashboard {
          tool
          dashboardId
          platform { name }
          dataPlatformInstance { instanceId }
          properties { name description externalUrl customProperties { key value } }
          editableProperties { description }
          subTypes { typeNames }
          status { removed }
          container { urn }
          parentContainers { ...marmotParents }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
          charts: relationships(input: {types: ["Contains"], direction: OUTGOING}) { relationships { entity { urn } } }
          upstream: lineage(input: {direction: UPSTREAM, start: 0, count: $lineageCount}) @include(if: $withLineage) { ...marmotUpstream }
        }
      }
    }
  }
}
`)

var chartQuery = withFragments(`query marmotCharts($input: ScrollAcrossEntitiesInput!, $withLineage: Boolean!, $lineageCount: Int!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on Chart {
          tool
          chartId
          platform { name }
          dataPlatformInstance { instanceId }
          properties { name description externalUrl type customProperties { key value } }
          editableProperties { description }
          subTypes { typeNames }
          status { removed }
          container { urn }
          parentContainers { ...marmotParents }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
          upstream: lineage(input: {direction: UPSTREAM, start: 0, count: $lineageCount}) @include(if: $withLineage) { ...marmotUpstream }
        }
      }
    }
  }
}
`)

var dataFlowQuery = withFragments(`query marmotDataFlows($input: ScrollAcrossEntitiesInput!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on DataFlow {
          orchestrator
          flowId
          cluster
          platform { name }
          dataPlatformInstance { instanceId }
          properties { name description project externalUrl customProperties { key value } }
          editableProperties { description }
          subTypes { typeNames }
          status { removed }
          container { urn }
          parentContainers { ...marmotParents }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
        }
      }
    }
  }
}
`)

var dataJobQuery = withFragments(`query marmotDataJobs($input: ScrollAcrossEntitiesInput!, $withLineage: Boolean!, $lineageCount: Int!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on DataJob {
          jobId
          dataFlow { urn orchestrator flowId cluster }
          dataPlatformInstance { instanceId }
          properties { name description externalUrl customProperties { key value } }
          editableProperties { description }
          subTypes { typeNames }
          status { removed }
          container { urn }
          parentContainers { ...marmotParents }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
          inputOutput @include(if: $withLineage) { fineGrainedLineages { upstreams { urn path } downstreams { urn path } transformOperation } }
          upstream: lineage(input: {direction: UPSTREAM, start: 0, count: $lineageCount}) @include(if: $withLineage) { ...marmotUpstream }
        }
      }
    }
  }
}
`)

var mlModelQuery = withFragments(`query marmotMLModels($input: ScrollAcrossEntitiesInput!, $withLineage: Boolean!, $lineageCount: Int!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on MLModel {
          name
          origin
          platform { name }
          dataPlatformInstance { instanceId }
          properties { name description type version externalUrl customProperties { key value } }
          editableProperties { description }
          status { removed }
          ownership { ...marmotOwnership }
          tags { ...marmotTags }
          glossaryTerms { ...marmotTerms }
          domain { ...marmotDomain }
          upstream: lineage(input: {direction: UPSTREAM, start: 0, count: $lineageCount}) @include(if: $withLineage) { ...marmotUpstream }
        }
      }
    }
  }
}
`)

var glossaryNodeQuery = withFragments(`query marmotGlossaryNodes($input: ScrollAcrossEntitiesInput!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on GlossaryNode {
          properties { name description }
          parentNodes { nodes { urn properties { name } } }
          ownership { ...marmotOwnership }
        }
      }
    }
  }
}
`)

var glossaryTermQuery = withFragments(`query marmotGlossaryTerms($input: ScrollAcrossEntitiesInput!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on GlossaryTerm {
          hierarchicalName
          properties { name description termSource sourceRef sourceUrl }
          parentNodes { nodes { urn properties { name } } }
          status { removed }
          ownership { ...marmotOwnership }
          domain { ...marmotDomain }
          relatedTerms: relationships(input: {types: ["IsA", "HasA", "IsRelatedTo"], direction: OUTGOING, start: 0, count: 1000}) { total relationships { entity { urn } } }
        }
      }
    }
  }
}
`)

var domainQuery = withFragments(`query marmotDomains($input: ScrollAcrossEntitiesInput!) {
  scrollAcrossEntities(input: $input) {
    nextScrollId
    total
    searchResults {
      entity {
        urn
        ... on Domain { id properties { name description } }
      }
    }
  }
}
`)

// lineageQuery reads one further page of an entity's upstream relationships, for an entity with more than lineagePage of them.
var lineageQuery = withFragments(`query marmotLineage($urn: String!, $start: Int!, $count: Int!) {
  entity(urn: $urn) {
    urn
    ... on Dataset { upstream: lineage(input: {direction: UPSTREAM, start: $start, count: $count}) { ...marmotUpstream } }
    ... on Dashboard { upstream: lineage(input: {direction: UPSTREAM, start: $start, count: $count}) { ...marmotUpstream } }
    ... on Chart { upstream: lineage(input: {direction: UPSTREAM, start: $start, count: $count}) { ...marmotUpstream } }
    ... on DataJob { upstream: lineage(input: {direction: UPSTREAM, start: $start, count: $count}) { ...marmotUpstream } }
    ... on MLModel { upstream: lineage(input: {direction: UPSTREAM, start: $start, count: $count}) { ...marmotUpstream } }
  }
}
`)

// entityQuery is the read-only tool's query: one entity's summary by URN.
var entityQuery = withFragments(`query marmotEntity($urn: String!) {
  entity(urn: $urn) {
    urn
    type
    ... on Dataset { platform { name } properties { name description externalUrl } editableProperties { description } subTypes { typeNames } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on Container { platform { name } properties { name description externalUrl } editableProperties { description } subTypes { typeNames } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on Dashboard { platform { name } properties { name description externalUrl } editableProperties { description } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on Chart { platform { name } properties { name description externalUrl } editableProperties { description } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on DataFlow { platform { name } properties { name description externalUrl } editableProperties { description } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on DataJob { properties { name description externalUrl } editableProperties { description } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on MLModel { name platform { name } properties { description externalUrl } editableProperties { description } ownership { ...marmotOwnership } tags { ...marmotTags } glossaryTerms { ...marmotTerms } domain { ...marmotDomain } }
    ... on GlossaryTerm { properties { name description } ownership { ...marmotOwnership } domain { ...marmotDomain } }
    ... on Domain { properties { name description } }
  }
}
`)

// Response shapes. Only fields the queries ask for are declared.

type nameProps struct {
	Name string `json:"name"`
}

type urnRef struct {
	URN string `json:"urn"`
}

type customProperty struct {
	Key   string  `json:"key"`
	Value *string `json:"value"`
}

type entityProperties struct {
	Name             string           `json:"name"`
	QualifiedName    string           `json:"qualifiedName"`
	Description      string           `json:"description"`
	ExternalURL      string           `json:"externalUrl"`
	Project          string           `json:"project"`
	Type             string           `json:"type"`
	Version          string           `json:"version"`
	CustomProperties []customProperty `json:"customProperties"`
}

type editableProps struct {
	Description string `json:"description"`
}

type ownership struct {
	Owners []struct {
		Owner struct {
			Typename   string `json:"__typename"`
			URN        string `json:"urn"`
			Username   string `json:"username"`
			Name       string `json:"name"`
			Properties *struct {
				DisplayName string `json:"displayName"`
				FullName    string `json:"fullName"`
				Email       string `json:"email"`
			} `json:"properties"`
		} `json:"owner"`
	} `json:"owners"`
}

type globalTags struct {
	Tags []struct {
		Tag struct {
			URN        string     `json:"urn"`
			Properties *nameProps `json:"properties"`
		} `json:"tag"`
	} `json:"tags"`
}

type glossaryTerms struct {
	Terms []struct {
		Term struct {
			URN        string     `json:"urn"`
			Properties *nameProps `json:"properties"`
		} `json:"term"`
	} `json:"terms"`
}

type domainAssociation struct {
	Domain struct {
		URN        string     `json:"urn"`
		Properties *nameProps `json:"properties"`
	} `json:"domain"`
}

type parentContainers struct {
	Containers []struct {
		URN        string     `json:"urn"`
		Properties *nameProps `json:"properties"`
	} `json:"containers"`
}

type lineageResult struct {
	Total         int `json:"total"`
	Relationships []struct {
		Type   string `json:"type"`
		Entity *struct {
			URN  string `json:"urn"`
			Type string `json:"type"`
		} `json:"entity"`
	} `json:"relationships"`
}

type schemaFieldRef struct {
	URN  string `json:"urn"`
	Path string `json:"path"`
}

type fineGrainedLineage struct {
	Upstreams          []schemaFieldRef `json:"upstreams"`
	Downstreams        []schemaFieldRef `json:"downstreams"`
	TransformOperation string           `json:"transformOperation"`
}

// common holds the fields every imported kind shares.
type common struct {
	URN      string `json:"urn"`
	Platform *struct {
		Name string `json:"name"`
	} `json:"platform"`
	DataPlatformInstance *struct {
		InstanceID string `json:"instanceId"`
	} `json:"dataPlatformInstance"`
	Properties         *entityProperties `json:"properties"`
	EditableProperties *editableProps    `json:"editableProperties"`
	SubTypes           *struct {
		TypeNames []string `json:"typeNames"`
	} `json:"subTypes"`
	Status *struct {
		Removed bool `json:"removed"`
	} `json:"status"`
	Container        *urnRef            `json:"container"`
	ParentContainers *parentContainers  `json:"parentContainers"`
	Ownership        *ownership         `json:"ownership"`
	Tags             *globalTags        `json:"tags"`
	GlossaryTerms    *glossaryTerms     `json:"glossaryTerms"`
	Domain           *domainAssociation `json:"domain"`
	Upstream         *lineageResult     `json:"upstream"`
}

type schemaField struct {
	FieldPath      string         `json:"fieldPath"`
	NativeDataType string         `json:"nativeDataType"`
	Type           string         `json:"type"`
	Nullable       bool           `json:"nullable"`
	Description    string         `json:"description"`
	IsPartOfKey    bool           `json:"isPartOfKey"`
	Tags           *globalTags    `json:"tags"`
	GlossaryTerms  *glossaryTerms `json:"glossaryTerms"`
}

type dataset struct {
	common
	SchemaMetadata *struct {
		PrimaryKeys []string      `json:"primaryKeys"`
		Fields      []schemaField `json:"fields"`
	} `json:"schemaMetadata"`
	EditableSchemaMetadata *struct {
		EditableSchemaFieldInfo []struct {
			FieldPath     string         `json:"fieldPath"`
			Description   string         `json:"description"`
			Tags          *globalTags    `json:"tags"`
			GlossaryTerms *glossaryTerms `json:"glossaryTerms"`
		} `json:"editableSchemaFieldInfo"`
	} `json:"editableSchemaMetadata"`
	Siblings *struct {
		IsPrimary *bool `json:"isPrimary"`
		Siblings  []struct {
			URN                  string `json:"urn"`
			DataPlatformInstance *struct {
				InstanceID string `json:"instanceId"`
			} `json:"dataPlatformInstance"`
			SubTypes *struct {
				TypeNames []string `json:"typeNames"`
			} `json:"subTypes"`
			Properties *entityProperties `json:"properties"`
		} `json:"siblings"`
	} `json:"siblings"`
	FineGrainedLineages []fineGrainedLineage `json:"fineGrainedLineages"`
}

type container struct {
	common
}

type dashboard struct {
	common
	Tool        string `json:"tool"`
	DashboardID string `json:"dashboardId"`
	Charts      *struct {
		Relationships []struct {
			Entity *urnRef `json:"entity"`
		} `json:"relationships"`
	} `json:"charts"`
}

type chart struct {
	common
	Tool    string `json:"tool"`
	ChartID string `json:"chartId"`
}

type dataFlow struct {
	common
	Orchestrator string `json:"orchestrator"`
	FlowID       string `json:"flowId"`
	Cluster      string `json:"cluster"`
}

type dataJob struct {
	common
	JobID    string `json:"jobId"`
	DataFlow *struct {
		URN          string `json:"urn"`
		Orchestrator string `json:"orchestrator"`
		FlowID       string `json:"flowId"`
		Cluster      string `json:"cluster"`
	} `json:"dataFlow"`
	InputOutput *struct {
		FineGrainedLineages []fineGrainedLineage `json:"fineGrainedLineages"`
	} `json:"inputOutput"`
}

type mlModel struct {
	common
	Name   string `json:"name"`
	Origin string `json:"origin"`
}

type parentNodes struct {
	Nodes []struct {
		URN        string     `json:"urn"`
		Properties *nameProps `json:"properties"`
	} `json:"nodes"`
}

type glossaryNode struct {
	URN         string            `json:"urn"`
	Properties  *entityProperties `json:"properties"`
	ParentNodes *parentNodes      `json:"parentNodes"`
	Ownership   *ownership        `json:"ownership"`
}

type glossaryTerm struct {
	URN              string `json:"urn"`
	HierarchicalName string `json:"hierarchicalName"`
	Properties       *struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		TermSource  string `json:"termSource"`
		SourceRef   string `json:"sourceRef"`
		SourceURL   string `json:"sourceUrl"`
	} `json:"properties"`
	ParentNodes *parentNodes `json:"parentNodes"`
	Status      *struct {
		Removed bool `json:"removed"`
	} `json:"status"`
	Ownership *ownership         `json:"ownership"`
	Domain    *domainAssociation `json:"domain"`
	// RelatedTerms are the terms the GlossaryRelatedTerms aspect names, through its IsA (isRelatedTerms), HasA (hasRelatedTerms) and IsRelatedTo (relatedTerms) relationships.
	RelatedTerms *struct {
		Total         int `json:"total"`
		Relationships []struct {
			Entity *struct {
				URN string `json:"urn"`
			} `json:"entity"`
		} `json:"relationships"`
	} `json:"relatedTerms"`
}

type domain struct {
	URN        string            `json:"urn"`
	ID         string            `json:"id"`
	Properties *entityProperties `json:"properties"`
}
