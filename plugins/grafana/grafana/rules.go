package grafana

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// rulerPath lists Grafana-managed alert rules, grouped by folder and rule
// group. A Viewer may read the rules in the folders it can see.
const rulerPath = "/api/ruler/grafana/api/v1/rules"

// ruleGroup is one rule group of the ruler listing.
type ruleGroup struct {
	Name  string      `json:"name"`
	Rules []rulerRule `json:"rules"`
}

// rulerRule is one rule of a rule group. Only Grafana-managed rules carry
// grafana_alert; the rest are ignored.
type rulerRule struct {
	For          string            `json:"for"`
	Labels       map[string]string `json:"labels"`
	GrafanaAlert *grafanaAlert     `json:"grafana_alert"`
}

type grafanaAlert struct {
	UID          string      `json:"uid"`
	Title        string      `json:"title"`
	NamespaceUID string      `json:"namespace_uid"`
	RuleGroup    string      `json:"rule_group"`
	NoDataState  string      `json:"no_data_state"`
	ExecErrState string      `json:"exec_err_state"`
	IsPaused     bool        `json:"is_paused"`
	Data         []ruleQuery `json:"data"`
}

// ruleQuery is one query or expression of a rule. The model has the shape
// of a panel target for the data source it runs against.
type ruleQuery struct {
	RefID         string `json:"refId"`
	DatasourceUID string `json:"datasourceUid"`
	Model         target `json:"model"`
}

// alertRules lists every Grafana-managed alert rule by folder title. A
// Grafana without unified alerting answers 404, which means no rules.
func (c *client) alertRules(ctx context.Context) (map[string][]ruleGroup, error) {
	var out map[string][]ruleGroup
	if err := c.get(ctx, rulerPath, nil, &out); err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return out, nil
}

// isExpression reports whether a rule query is one of Grafana's server-side
// expressions, such as a threshold, rather than a query of a data source.
func isExpression(uid string) bool {
	return uid == "__expr__" || uid == "-100" || uid == ""
}

// discoverAlertRules creates an AlertRule asset for each Grafana-managed
// rule and links it to the tables or data sources its queries read.
func (d *discovery) discoverAlertRules(ctx context.Context) error {
	folders, err := d.client.alertRules(ctx)
	if err != nil {
		return err
	}
	titles := make([]string, 0, len(folders))
	for folder := range folders {
		titles = append(titles, folder)
	}
	sort.Strings(titles)

	count := 0
	for _, folder := range titles {
		for _, group := range folders[folder] {
			for _, rule := range group.Rules {
				if rule.GrafanaAlert == nil || rule.GrafanaAlert.UID == "" {
					continue
				}
				d.alertRule(folder, group.Name, rule)
				count++
			}
		}
	}
	log.Debug().Int("count", count).Msg("Discovered alert rules")
	return nil
}

func (d *discovery) alertRule(folder, group string, rule rulerRule) {
	ga := rule.GrafanaAlert
	name := strings.TrimSpace(ga.Title)
	if name == "" {
		name = ga.UID
	}
	if folder != "" {
		name = folder + "/" + name
	}
	ruleMRN := d.assetMRN("AlertRule", name)
	ruleURL := d.config.Host + "/alerting/grafana/" + url.PathEscape(ga.UID) + "/view"

	metadata := map[string]any{
		"uid":            ga.UID,
		"url":            ruleURL,
		"folder":         folder,
		"folder_uid":     ga.NamespaceUID,
		"rule_group":     firstNonEmpty(ga.RuleGroup, group),
		"for":            rule.For,
		"paused":         ga.IsPaused,
		"no_data_state":  ga.NoDataState,
		"exec_err_state": ga.ExecErrState,
	}
	if len(rule.Labels) > 0 {
		metadata["labels"] = rule.Labels
	}
	metadata = cleanMetadata(metadata)

	at := len(d.assets)
	d.assets = append(d.assets, pluginsdk.Asset{
		Name:          &name,
		MRN:           &ruleMRN,
		Type:          "AlertRule",
		Providers:     []string{providerName},
		Metadata:      metadata,
		Tags:          pluginsdk.InterpolateTags(d.config.Tags, metadata),
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "Open in Grafana", URL: ruleURL}},
		Sources:       d.sources(metadata),
	})

	if !d.config.DiscoverLineage {
		return
	}
	var queries []panelQuery
	for _, q := range ga.Data {
		if isExpression(q.DatasourceUID) {
			continue
		}
		ref := &datasourceRef{UID: q.DatasourceUID}
		if q.Model.Datasource != nil {
			ref.Type = q.Model.Datasource.Type
		}
		pq := panelQuery{target: q.Model, ref: ref, ds: d.index.resolve(ref)}
		queries = append(queries, pq)
		tables := readTables(pq.datasourceType(), pq.ds, pq.target, pq.sql())
		for _, tableMRN := range tables {
			d.link(tableMRN, ruleMRN, "FEEDS")
		}
		if len(tables) == 0 {
			d.linkDatasource(pq.ds, ruleMRN)
		}
	}
	d.assets[at].PointsAt = d.ruleWatches(rule, queries)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
