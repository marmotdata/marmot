---
title: Monitoring and metrics
description: See how your catalog is used on the Insights page and scrape Marmot's Prometheus metrics.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Monitoring and metrics

Marmot shows how your catalog is used on the **Insights** page, and can expose Prometheus metrics for your own monitoring.

## Catalog insights

Open **Insights** and choose **Catalog**. It shows asset views, searches, stale assets and how many assets have an owner, then the most viewed assets, top searches, searches that found nothing, top owners, asset types and top data providers. The time range applies to the whole page.

The catalog view of Insights:

<ThemedImg
  lightSrc="/img/metrics-ui-light.png"
  darkSrc="/img/metrics-ui-dark.png"
  alt="The Insights page on its Catalog view, with asset views, searches, stale assets and owned assets, then the most viewed assets, top searches, top owners, asset types and top data providers"
/>

**Searches that found nothing** is the list worth watching: each entry is something people looked for and the catalog couldn't answer. Seeing the catalog view needs the `metrics:view` permission. See [users, roles and access](Configure/access-control.md).

The **Data queries** view sits beside it for people who can query data or read the query log.

## Prometheus

Turn on the metrics listener in `config.yaml`. It serves `/metrics` on its own port, without authentication, so keep that port off the public internet and let Prometheus scrape each Marmot instance:

```yaml
metrics:
  enabled: true
  port: 9090
```

Or with environment variables:

```bash
MARMOT_METRICS_ENABLED=true
MARMOT_METRICS_PORT=9090
```

### With the Helm chart

The chart can create a `ServiceMonitor` for the Prometheus Operator:

```yaml
config:
  metrics:
    enabled: true
    port: 9090

monitoring:
  serviceMonitor:
    enabled: true
    interval: 30s
```

### Profiling with pprof

To find out where a running Marmot spends its time, turn on Go's [pprof](https://pkg.go.dev/net/http/pprof) profiles. They are off by default and are only served on the metrics port, never on Marmot's main port, so metrics must be enabled too:

```yaml
metrics:
  enabled: true
  port: 9090
  pprof:
    enabled: true
    mutex_profile_fraction: 10
    block_profile_rate: 10000
```

Or with environment variables:

```bash
MARMOT_METRICS_ENABLED=true
MARMOT_METRICS_PPROF_ENABLED=true
```

| Key | Description | Default |
| --- | --- | --- |
| `metrics.pprof.enabled` | Serve `/debug/pprof/` on the metrics port | `false` |
| `metrics.pprof.mutex_profile_fraction` | While pprof is on, sample one in this many mutex contention events (`0` turns mutex profiling off) | `10` |
| `metrics.pprof.block_profile_rate` | While pprof is on, sample blocking events at one per this many nanoseconds blocked (`0` turns block profiling off) | `10000` |

Then capture profiles with `go tool pprof`, for example a 30 second CPU profile and the current heap:

```bash
go tool pprof -top http://localhost:9090/debug/pprof/profile?seconds=30
go tool pprof -top http://localhost:9090/debug/pprof/heap
```

The mutex and block profiles are at `/debug/pprof/mutex` and `/debug/pprof/block`. Profiling adds some overhead, and the profiles reveal the command line and code paths of the server, so turn pprof on only while you need it and keep the metrics port private.

## Next steps

- [Configuration reference](Configure/index.md): every metrics setting, including which providers and asset types count towards schema coverage.
- [Helm and Kubernetes](Deploy/Helm.md): deploy Marmot with the chart.
