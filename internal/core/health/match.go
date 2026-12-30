package health

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// workloads are the labels that name what an alert is about, by the type of asset each names. Prometheus sets job itself, for what it scraped, so that one names nothing.
var workloads = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "cronjob": "CronJob"}

// conditionKinds are the kinds that Kubernetes says something of and the types of asset they are. The others have none.
var conditionKinds = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "cronjob": "CronJob", "pod": "Pod"}

// others name something that has no asset. The pod and service beside one of them, or beside a workload, are often those of the exporter that told of it.
var others = []string{"daemonset", "replicaset", "job_name", "node", "persistentvolumeclaim", "persistentvolume", "horizontalpodautoscaler", "poddisruptionbudget", "resourcequota"}

// dashboardAnnotation is where Grafana notes the dashboard a rule belongs to.
const dashboardAnnotation = "__dashboardUid__"

// ruleLabel is where Grafana says which rule an alert is of.
const ruleLabel = "__alert_rule_uid__"

// subject is what an alert says it is about.
type subject struct {
	kind, namespace, name, cluster string
	// dashboard is the uid of one in the alert's own Grafana.
	dashboard string
	// own is that the source is the cluster itself, so that only what its own pipeline brought into the catalog can be meant.
	own bool
}

// what is one thing a source says, whichever source it is.
type what struct {
	fingerprint, code, name, quote, since string
	about                                 subject
	// known is whether about names one thing.
	known bool
}

// said is everything a read brought.
func (r Read) said() []what {
	out := make([]what, 0, len(r.Alerts)+len(r.Conditions))
	for _, a := range r.Alerts {
		w := what{fingerprint: a.Fingerprint, code: CodeAlertFiring, name: a.Labels["alertname"], quote: a.Annotations["summary"], since: a.Since}
		if w.quote == "" {
			w.quote = a.Annotations["description"]
		}
		w.about, w.known = subjectOf(a)
		out = append(out, w)
	}
	for _, c := range r.Conditions {
		if !slices.Contains(conditionCodes, c.Code) {
			continue
		}
		w := what{fingerprint: c.Fingerprint, code: c.Code, name: c.Kind + " " + c.Name, quote: c.Reason, since: c.Since}
		if c.Message != "" {
			w.quote = c.Message
		}
		if c.Namespace != "" {
			w.name = c.Kind + " " + c.Namespace + "/" + c.Name
		}
		if kind := conditionKinds[c.Kind]; kind != "" && c.Namespace != "" && c.Name != "" {
			w.about, w.known = subject{kind: kind, namespace: c.Namespace, name: c.Name, own: true}, true
		}
		out = append(out, w)
	}
	return out
}

// subjectOf reads what an alert is about off its labels, or nothing where they name more than one thing.
func subjectOf(a Alert) (subject, bool) {
	s := subject{namespace: a.Labels["namespace"], cluster: a.Labels["cluster"]}
	named := 0
	for label, kind := range workloads {
		if name := a.Labels[label]; name != "" {
			named++
			s.kind, s.name = kind, name
		}
	}
	for _, label := range others {
		if a.Labels[label] != "" {
			named++
			if s.kind == "" {
				s.kind = "other"
			}
		}
	}
	if named == 0 {
		for _, l := range []struct{ label, kind string }{{"pod", "Pod"}, {"service", "Service"}} {
			if name := a.Labels[l.label]; name != "" {
				s.kind, s.name, named = l.kind, name, 1
				break
			}
		}
	}
	if named == 0 {
		s.dashboard = a.Annotations[dashboardAnnotation]
		return s, s.dashboard != ""
	}
	return s, named == 1 && s.name != "" && s.namespace != ""
}

// watched says which asset each alert is about by what its rule watches, by its place in alerts. The rule's queries say which cluster they ask, which an alert's labels don't.
func (s *Store) watched(ctx context.Context, scheduleID string, alerts []Alert) (map[int]string, error) {
	out := map[int]string{}
	if s.access.Watched == nil || scheduleID == "" {
		return out, nil
	}
	var uids []string
	for _, a := range alerts {
		if uid := a.Labels[ruleLabel]; uid != "" && !strings.ContainsRune(uid, 0) && !slices.Contains(uids, uid) {
			uids = append(uids, uid)
		}
	}
	if len(uids) == 0 {
		return out, nil
	}
	// Two rules can have one MRN and so be one asset, which only has the uid of the last
	rows, err := s.db.Query(ctx, `
		SELECT a.metadata->>'uid', a.id FROM asset_schedules s JOIN assets a ON a.id = s.asset_id
		WHERE s.schedule_id = $1::uuid AND a.type = 'AlertRule' AND 'Grafana' = ANY(a.providers) AND NOT a.is_stub AND a.metadata->>'uid' = ANY($2)`, scheduleID, uids)
	if err != nil {
		return nil, fmt.Errorf("finding the rules of alerts: %w", err)
	}
	rules, ids := map[string][]string{}, []string{}
	var uid, id string
	if _, err := pgx.ForEachRow(rows, []any{&uid, &id}, func() error {
		rules[uid], ids = append(rules[uid], id), append(ids, id)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("finding the rules of alerts: %w", err)
	}
	watch, err := s.access.Watched(ctx, ids)
	if err != nil {
		return nil, err
	}
	ids = ids[:0]
	for _, w := range watch {
		ids = append(ids, w...)
	}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err = s.db.Query(ctx, `SELECT id, type, name, COALESCE(metadata->>'namespace', ''), COALESCE(metadata->>'cluster', '') FROM assets WHERE id = ANY($1) AND NOT is_stub`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading what rules watch: %w", err)
	}
	things := map[string]thing{}
	var t thing
	if _, err := pgx.ForEachRow(rows, []any{&t.id, &t.kind, &t.name, &t.namespace, &t.cluster}, func() error {
		things[t.id] = t
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading what rules watch: %w", err)
	}
	for i, a := range alerts {
		of := rules[a.Labels[ruleLabel]]
		if len(of) != 1 {
			continue
		}
		var all []thing
		for _, id := range watch[of[0]] {
			if t, ok := things[id]; ok {
				all = append(all, t)
			}
		}
		if id := theOne(a, all); id != "" {
			out[i] = id
		}
	}
	return out, nil
}

// thing is something in a cluster that a rule watches.
type thing struct{ id, kind, name, namespace, cluster string }

// theOne is the one thing of those its rule watches that an alert is about: the workload, or the namespace where the rule names no workload. Labels that name another namespace, cluster or workload rule a thing out.
func theOne(a Alert, all []thing) string {
	var workloads, namespaces []thing
	for _, t := range all {
		short := t.name[strings.LastIndexByte(t.name, '/')+1:]
		if ns := a.Labels["namespace"]; ns != "" && ns != t.namespace {
			continue
		}
		if c := a.Labels["cluster"]; c != "" && t.cluster != "" && c != t.cluster {
			continue
		}
		if name := a.Labels[strings.ToLower(t.kind)]; t.kind != "Namespace" && name != "" && name != short {
			continue
		}
		if t.kind == "Namespace" {
			namespaces = append(namespaces, t)
		} else {
			workloads = append(workloads, t)
		}
	}
	switch {
	case len(workloads) == 1 && !slices.ContainsFunc(namespaces, func(n thing) bool { return n.namespace != workloads[0].namespace }):
		return workloads[0].id
	case len(workloads) == 0 && len(namespaces) == 1:
		return namespaces[0].id
	}
	return ""
}

// match says which asset each thing said is about, by its place in said: the one it names exactly, or else, for an alert, the one its rule watches, or else the dashboard its rule belongs to. One that fits none or more than one is left out. The places in watched are those in said, which has the alerts first.
func match(ctx context.Context, tx pgx.Tx, scheduleID string, said []what, watched map[int]string) (map[int]string, error) {
	var (
		at                                              []int
		kinds, namespaces, workloads, clusters, dashUID []string
		own                                             []bool
	)
	for i, w := range said {
		s := w.about
		// The database takes no text with a zero byte, and would refuse everything said for the one
		if !w.known || strings.ContainsRune(s.namespace+s.name+s.cluster+s.dashboard, 0) || s.dashboard != "" && watched[i] != "" {
			continue
		}
		at = append(at, i)
		kinds, namespaces, workloads = append(kinds, s.kind), append(namespaces, s.namespace), append(workloads, s.namespace+"/"+s.name)
		clusters, dashUID, own = append(clusters, s.cluster), append(dashUID, s.dashboard), append(own, s.own)
	}
	out := maps.Clone(watched)
	if len(at) == 0 {
		return out, nil
	}
	// The name has to be put together as the Kubernetes plugin does it, so an asset that only claims the namespace isn't taken for the workload. ANY($4) has each asset looked up once in what is asked for, where the join alone compares every pod with every alert
	rows, err := tx.Query(ctx, `
		WITH asked AS (SELECT * FROM unnest($1::int[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $8::boolean[]) AS t(n, kind, namespace, workload, cluster, dashboard, own)),
		found AS (
			SELECT q.n, a.id FROM (
				SELECT id, type, metadata, CASE WHEN COALESCE(metadata->>'cluster', '') = '' THEN name WHEN starts_with(name, (metadata->>'cluster') || '/') THEN substr(name, length(metadata->>'cluster') + 2) END AS workload
				FROM assets WHERE type IN ('Deployment', 'StatefulSet', 'CronJob', 'Pod', 'Service') AND 'Kubernetes' = ANY(providers) AND NOT is_stub) a
			JOIN asked q ON q.dashboard = '' AND a.type = q.kind AND a.metadata->>'namespace' = q.namespace AND a.workload = q.workload AND (q.cluster = '' OR q.cluster = a.metadata->>'cluster')
				AND (NOT q.own OR EXISTS (SELECT 1 FROM asset_schedules s WHERE s.asset_id = a.id AND s.schedule_id = NULLIF($7, '')::uuid))
			WHERE a.workload = ANY($4)
			UNION
			SELECT q.n, a.id FROM asset_schedules s JOIN assets a ON a.id = s.asset_id JOIN asked q ON q.dashboard <> '' AND a.metadata->>'uid' = q.dashboard
			WHERE s.schedule_id = NULLIF($7, '')::uuid AND a.type = 'Dashboard' AND 'Grafana' = ANY(a.providers) AND NOT a.is_stub)
		SELECT n, MIN(id) FROM found GROUP BY n HAVING COUNT(*) = 1`, at, kinds, namespaces, workloads, clusters, dashUID, scheduleID, own)
	if err != nil {
		return nil, fmt.Errorf("finding what is meant: %w", err)
	}
	var (
		n  int
		id string
	)
	if _, err := pgx.ForEachRow(rows, []any{&n, &id}, func() error {
		out[n] = id
		return nil
	}); err != nil {
		return nil, fmt.Errorf("finding what is meant: %w", err)
	}
	return out, nil
}
