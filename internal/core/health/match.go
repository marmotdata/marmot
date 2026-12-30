package health

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// workloads are the labels that name what an alert is about, by the type of asset each names. Prometheus sets job itself, for what it scraped, so that one names nothing.
var workloads = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "cronjob": "CronJob"}

// others name something that has no asset. The pod and service beside one of them, or beside a workload, are often those of the exporter that told of it.
var others = []string{"daemonset", "replicaset", "job_name", "node", "persistentvolumeclaim", "persistentvolume", "horizontalpodautoscaler", "poddisruptionbudget", "resourcequota"}

// dashboardAnnotation is where Grafana notes the dashboard a rule belongs to.
const dashboardAnnotation = "__dashboardUid__"

// subject is what an alert says it is about.
type subject struct {
	kind, namespace, name, cluster string
	// dashboard is the uid of one in the alert's own Grafana.
	dashboard string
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

// match says which asset each alert is about, by its place in alerts. One whose labels fit no asset exactly, or more than one, is left out.
func match(ctx context.Context, tx pgx.Tx, scheduleID string, alerts []Alert) (map[int]string, error) {
	var (
		at                                              []int
		kinds, namespaces, workloads, clusters, dashUID []string
	)
	for i, a := range alerts {
		s, ok := subjectOf(a)
		// The database takes no text with a zero byte, and would refuse every alert for the one
		if !ok || strings.ContainsRune(s.namespace+s.name+s.cluster+s.dashboard, 0) {
			continue
		}
		at = append(at, i)
		kinds, namespaces, workloads = append(kinds, s.kind), append(namespaces, s.namespace), append(workloads, s.namespace+"/"+s.name)
		clusters, dashUID = append(clusters, s.cluster), append(dashUID, s.dashboard)
	}
	out := map[int]string{}
	if len(at) == 0 {
		return out, nil
	}
	// The name has to be put together as the Kubernetes plugin does it, so an asset that only claims the namespace isn't taken for the workload. ANY($4) has each asset looked up once in what is asked for, where the join alone compares every pod with every alert
	rows, err := tx.Query(ctx, `
		WITH asked AS (SELECT * FROM unnest($1::int[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[]) AS t(n, kind, namespace, workload, cluster, dashboard)),
		found AS (
			SELECT q.n, a.id FROM (
				SELECT id, type, metadata, CASE WHEN COALESCE(metadata->>'cluster', '') = '' THEN name WHEN starts_with(name, (metadata->>'cluster') || '/') THEN substr(name, length(metadata->>'cluster') + 2) END AS workload
				FROM assets WHERE type IN ('Deployment', 'StatefulSet', 'CronJob', 'Pod', 'Service') AND 'Kubernetes' = ANY(providers) AND NOT is_stub) a
			JOIN asked q ON q.dashboard = '' AND a.type = q.kind AND a.metadata->>'namespace' = q.namespace AND a.workload = q.workload AND (q.cluster = '' OR q.cluster = a.metadata->>'cluster')
			WHERE a.workload = ANY($4)
			UNION
			SELECT q.n, a.id FROM asset_schedules s JOIN assets a ON a.id = s.asset_id JOIN asked q ON q.dashboard <> '' AND a.metadata->>'uid' = q.dashboard
			WHERE s.schedule_id = NULLIF($7, '')::uuid AND a.type = 'Dashboard' AND 'Grafana' = ANY(a.providers) AND NOT a.is_stub)
		SELECT n, MIN(id) FROM found GROUP BY n HAVING COUNT(*) = 1`, at, kinds, namespaces, workloads, clusters, dashUID, scheduleID)
	if err != nil {
		return nil, fmt.Errorf("finding what alerts are about: %w", err)
	}
	var (
		n  int
		id string
	)
	if _, err := pgx.ForEachRow(rows, []any{&n, &id}, func() error {
		out[n] = id
		return nil
	}); err != nil {
		return nil, fmt.Errorf("finding what alerts are about: %w", err)
	}
	return out, nil
}
