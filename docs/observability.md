# Observability

pgpilot-operator creates pgwatch pods that expose Prometheus-compatible metrics. This guide covers how to scrape them.

## Prometheus annotation-based discovery

The simplest approach. Add annotations to the pgwatch pod via `spec.podMetadata`:

```yaml
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: my-db
  namespace: my-team
spec:
  # ...
  podMetadata:
    annotations:
      prometheus.io/scrape: "true"
      prometheus.io/port: "9187"
      prometheus.io/path: "/metrics"
```

Works out of the box with vmagent, Prometheus with `kubernetes_sd_configs`, and any scraper that uses annotation-based target discovery.

Every series of a monitored database carries two labels that say whose it is:
`dbname`, the name of the monitor, and `namespace`, the namespace it is in.
For a database under `spec.additionalDatabases` the `dbname` is
`<monitor>_<name>`, the name of the monitor and the name of the entry; a
selector for everything one monitor collects is `dbname=~"<monitor>(_.+)?"`.
pgwatch sets both, so they are there however the pod is scraped. (Its own
`pgwatch_exporter_*` series carry neither. A metric of yours with a
`tag_namespace` column has that column's value in `namespace` instead.)

One series is an exception. Whenever pgwatch's check of the database fails
(it checks every two minutes), it writes
`pgwatch_instance_up{dbname="<monitor>"} 0` with the `dbname` alone, without
the namespace and without the monitor's `customTags` (for an additional
database the `dbname` is `<monitor>_<name>`, and the same holds). Before
the first connection that is the only series of the database. After a
connection is lost it alternates with the fully labelled `0` that the
`instance_up` metric of the preset writes, so one outage can show as two
series; with the presets for managed services, which have no `instance_up`,
it is the only one. An alert on `pgwatch_instance_up == 0` therefore cannot
rely on those labels: take the namespace from the target (the generated
ServiceMonitor puts it there, and so does the scrape configuration below) or
alert per `dbname`.

If your scrape configuration puts a `namespace` label on the target itself,
Prometheus keeps the scraped one as `exported_namespace`. Where it only
repeats the target's namespace it can be removed; this rule does that and
leaves a `tag_namespace` value alone:

```yaml
metric_relabel_configs:
  - source_labels: [exported_namespace]
    regex: my-team               # the namespace of the monitors
    target_label: exported_namespace
    replacement: ""
```

A rule covers one namespace (Prometheus cannot compare two labels); for
monitors in several namespaces under one scrape job, write one per namespace.
The generated ServiceMonitor carries the rule for its own.

## vmagent relabeling example

If you use VictoriaMetrics vmagent with a `VMAgent` CR or scrape config, or a
Prometheus with a scrape configuration of your own:

```yaml
scrape_configs:
  - job_name: pgpilot-monitors
    # Keep the times pgwatch gives its samples (see "Sample timestamps"
    # below). The default of Prometheus; vmagent ignores them unless told.
    honor_timestamps: true
    kubernetes_sd_configs:
      - role: pod
    relabel_configs:
      # Only the collectors of the operator, and of them the ones that ask
      # to be scraped.
      - source_labels: [__meta_kubernetes_pod_label_app_kubernetes_io_name]
        action: keep
        regex: pgpilot-monitor
      - source_labels: [__meta_kubernetes_pod_annotation_prometheus_io_scrape]
        action: keep
        regex: "true"
      # The address of the pod with the port of the annotation: one rule
      # for an IPv4 address, one for an IPv6 address, which needs brackets.
      - source_labels: [__meta_kubernetes_pod_annotation_prometheus_io_port, __meta_kubernetes_pod_ip]
        action: replace
        target_label: __address__
        regex: (\d+);((([0-9]+?)(\.|$)){4})
        replacement: $2:$1
      - source_labels: [__meta_kubernetes_pod_annotation_prometheus_io_port, __meta_kubernetes_pod_ip]
        action: replace
        target_label: __address__
        regex: (\d+);(([A-Fa-f0-9]{1,4}::?){1,7}[A-Fa-f0-9]{1,4})
        replacement: "[$2]:$1"
      - source_labels: [__meta_kubernetes_pod_annotation_prometheus_io_path]
        action: replace
        target_label: __metrics_path__
        regex: (.+)
      - source_labels: [__meta_kubernetes_pod_label_pgpilot_io_monitor]
        target_label: monitor
      # The namespace of the monitor on the target itself: the one label
      # that is there when the collector cannot connect (see above).
      - source_labels: [__meta_kubernetes_namespace]
        target_label: namespace
```

With the last rule every other series carries pgwatch's own label as
`exported_namespace`; add the `metric_relabel_configs` rule shown above to
the job, once for each namespace of your monitors, to remove it.

Service discovery lists a pod once for each port its containers name, and
the rules above give all of them the one address of the annotation; a
collector names one port, so it is one target.

The `/metrics` endpoint has no authentication, and with the larger presets
it carries statement texts and client addresses. Limit who can reach it with
a NetworkPolicy; see [security.md](security.md#what-a-collector-exposes).
Whoever writes a monitor or a metric library also decides which series and
labels reach your Prometheus.

## ServiceMonitor (prometheus-operator)

If prometheus-operator is installed, pgpilot-operator auto-detects it and creates a `ServiceMonitor` for each `PgpilotMonitor` whose Prometheus sink is enabled (the default).

The ServiceMonitor:
- Selects the pgwatch Service by labels
- Scrapes the `metrics` port
- Uses `interval: 30s`, `scrapeTimeout: 10s`, unless `spec.serviceMonitor` says
  otherwise
- Keeps the timestamps pgwatch gives its samples, see
  [below](#sample-timestamps-and-metrics-on-long-intervals)
- Removes `exported_namespace` where it repeats the target's `namespace`
  label, which is where pgwatch's own namespace label ends up. A changed
  ServiceMonitor takes a moment to reach Prometheus: after an upgrade the
  first scrapes of a new pod can still carry the label

To verify:

```bash
kubectl get servicemonitors -n my-team
```

### The labels a Prometheus selects ServiceMonitors by

A Prometheus reads the ServiceMonitors its `serviceMonitorSelector` matches,
and most installations set one. The `kube-prometheus-stack` chart selects by
the name of its Helm release: a ServiceMonitor without `release: <that name>`
exists and is never scraped. Give the label to the ServiceMonitor:

```yaml
spec:
  serviceMonitor:
    labels:
      release: kube-prometheus-stack
```

To see what your Prometheus selects:

```bash
kubectl get prometheus -A -o jsonpath='{range .items[*]}{.metadata.name}{": "}{.spec.serviceMonitorSelector}{"\n"}{end}'
```

The labels of `spec.serviceMetadata` are on the ServiceMonitor as well as on
the Service, as they were before `spec.serviceMonitor` existed; a label given
in both places has the value of `spec.serviceMonitor.labels`.

### Scrape interval

```yaml
spec:
  serviceMonitor:
    interval: 15s
    scrapeTimeout: 10s
```

pgwatch serves what it last collected. Scraping more often than a metric is
collected returns the same sample again; it is stored once, because it
carries the time of its collection. Scraping less often misses the samples
in between. How often a metric is collected is its interval in the preset:
60 seconds at the least in `minimal`, `basic` and `standard`, 30 seconds for
a few metrics of the `exhaustive` presets and `full`, and minutes to hours
for many others.

The interval can be at most `5m`. Prometheus returns a series for five
minutes after its last sample, and the samples carry the time of their
collection: scraped less often than about every four minutes, every series
has gaps. See [Sample timestamps and metrics on long
intervals](#sample-timestamps-and-metrics-on-long-intervals).

### Without a ServiceMonitor

Where the collector is scraped another way, by the pod or Service
annotations above for example, a Prometheus (or an agent that converts
ServiceMonitors) that also selects the ServiceMonitor scrapes every series a
second time under another `job`, and every `sum()` doubles. Turn the
ServiceMonitor of such a monitor off:

```yaml
spec:
  serviceMonitor:
    enabled: false
```

The operator removes the one it had generated and records a
`ScrapeTargetRemoved` event.

## Service annotations for direct scrape

Some setups scrape Services directly (not pods). Add annotations via `spec.serviceMetadata`:

```yaml
spec:
  serviceMetadata:
    annotations:
      prometheus.io/scrape: "true"
      prometheus.io/port: "9187"
```

## Sample timestamps and metrics on long intervals

pgwatch does not run a metric's query when it is scraped. It runs it on the
metric's own interval, keeps the result, and serves it at every scrape for ten
minutes, each sample stamped with the time its query ran.

Prometheus takes those timestamps over unless told otherwise, and with it
the ServiceMonitor the operator generates, which says nothing about them.
vmagent does only with `honor_timestamps: true`, which the scrape
configuration above sets. That is what makes `rate()` over a
counter exact: a counter collected once a minute and scraped twice is still
one sample per minute, at the moment it was read.

The price is paid by metrics on long intervals. Prometheus stores a sample it
has seen before only once, and stops returning a series five minutes after
its last sample. A metric collected every ten minutes is there for five
minutes and gone for five; an alert with `for: 10m` on it never fires. In the
presets these are, among others, `table_io_stats` (10 minutes), `index_stats`
(15 minutes), `sequence_health` (1 hour) and `table_bloat_approx_summary_sql`
(2 hours). Ask for the last value over a window that covers the interval:

```promql
last_over_time(pgwatch_table_bloat_approx_summary_sql_approx_bloat_percentage[2h30m])
```

`max_over_time` does the same for a value that only matters at its worst, and
is what the example dashboard uses. In an alert, put the `*_over_time` in the
expression and keep `for:` short.

The other way is `honor_timestamps: false` in a scrape configuration of your
own (`honorTimestamps: false` in a ServiceMonitor of your own): a sample then
gets the time of the scrape, and a metric is there for as long as pgwatch
serves it, ten minutes after each collection. It is not what the operator
sets, because of what it does to counters. Read every 30 seconds, a counter
collected every 60 is a staircase, and `rate()` over a window swings by about
the share one collection has in that window: around ±11 % for `[5m]` on a
metric collected every minute, and between 0.7 and 1.0 of the true rate for
`[15m]` on one collected every five. `irate()` is of no use at all then.
Metrics collected less often than every ten minutes have gaps either way.

## Alerts for the databases of a monitor

A monitor does not report what a single database does: that is in the series
(see [troubleshooting](troubleshooting.md#one-database-of-a-monitor-is-missing-or-stale)
for what each case looks like). Three expressions cover the cases.

A database the collector cannot connect to. The `0` carries the `dbname`
alone, so do not select by `namespace` or by a tag here:

```promql
pgwatch_instance_up == 0
```

A database that no longer says anything, because its collector is gone or
the entry was taken out of the monitor. An expression can only miss what it
names, so this is one rule for each database, or for each monitor with a
regular expression that takes its additional databases along:

```promql
absent_over_time(pgwatch_instance_up{namespace="team-db", dbname=~"pg1(_.+)?"}[10m])
```

A metric that is no longer collected from a database that is up. pgwatch
serves the last result for ten minutes and then nothing, so the series ends;
take a window of the interval of the metric and those ten minutes:

```promql
absent_over_time(pgwatch_table_stats_table_size_b{namespace="team-db", dbname="pg1_app-a"}[20m])
```

`pgwatch_instance_up` is collected from every additional database, every
minute unless the entry says otherwise. For `spec.database` it is there with
the presets that hold it; those for managed services do not (see
[choosing a preset](#choosing-a-preset)).

## Custom Prometheus port

The default Prometheus port is `9187` (pgwatch default). To change it:

```yaml
spec:
  sinks:
    prometheus:
      enabled: true
      port: 8080
  podMetadata:
    annotations:
      prometheus.io/port: "8080"
```

## Example Grafana dashboard

A starter dashboard is provided at
[`examples/grafana/pgpilot-overview.json`](../examples/grafana/pgpilot-overview.json).
It has five row-groups. It selects by `namespace` and `dbname`, the two
labels every series of a monitor carries, and shows what pgwatch's metrics
add: `table_name`, `query`, `locktype`. The `dbname` variable lists every
database that reports its size or that it is up: the monitors, and the
additional databases of a monitor as `<monitor>_<name>`. A panel shows
something for an additional database where that database collects the metric
of the panel; one that lists `table_stats` alone fills the tables row and
leaves the others empty:

- **Overview** — DB size, idle-in-transaction, xmin age, deadlocks
- **Backends & Locks** — connection state over time, locks by type
- **Tables & Bloat** — seq_scan rate, dead tuples, bloat %, unused indexes
- **Query performance** — top 10 slowest queries
- **WAL & I/O** — WAL generation rate, checkpoint rate

For local development, the helper at
[`hack/monitoring/setup.sh`](../hack/monitoring/README.md) brings up
kube-prometheus-stack in a separate namespace and imports the dashboard
automatically. **That helper is dev-only — kube-prometheus-stack is not
a pgpilot-operator dependency**, it's just a convenient way to run through
the full operator → Prometheus → Grafana path during development.

## The operator's own metrics

The operator serves the metrics of its controllers (reconciles and their
errors, queue length, the Go runtime) on port 8443 of its pod. They say
nothing about your databases; they say whether the operator is working.

With the Helm chart the endpoint is behind the Service
`<full name>-metrics`, over HTTPS, and it asks the API server who is
scraping: a scraper presents a ServiceAccount token, and that account needs
the ClusterRole `<full name>-metrics-reader`, which the chart creates and
binds to nobody. `<full name>` is the name of the release if that contains
`pgpilot-operator`, as in the quickstart, and `<release name>-pgpilot-operator`
otherwise:

```bash
kubectl create clusterrolebinding prometheus-pgpilot-metrics \
  --clusterrole=pgpilot-operator-metrics-reader \
  --serviceaccount=monitoring:prometheus-k8s
```

| Value | Default | |
|-------|---------|---|
| `metrics.enabled` | `true` | Serve the metrics, and create the Service |
| `metrics.secure` | `true` | HTTPS and the check of the scraper. `false`: plain HTTP for every pod that can reach the port |
| `metrics.certSecretName` | | A Secret with the keys `tls.crt` and `tls.key` for the endpoint, for example from cert-manager; the pod does not start without them. Empty: a self-signed certificate, new at every start |
| `metrics.serviceMonitor.enabled` | `false` | A ServiceMonitor for the endpoint (needs prometheus-operator) |
| `metrics.serviceMonitor.labels` | | The labels your Prometheus selects ServiceMonitors by |
| `metrics.serviceMonitor.interval`, `scrapeTimeout` | | Empty: the defaults of your Prometheus |
| `metrics.serviceMonitor.tlsConfig` | | How the scraper checks the certificate. Empty: it accepts any, which is all a self-signed one allows. With `certSecretName`, set `serverName` to `<full name>-metrics.<namespace>.svc` and `ca` to the authority |

The kustomize install has the same pieces under other names: the Service
`pgpilot-operator-controller-manager-metrics-service`, the ClusterRole
`pgpilot-operator-metrics-reader`, and in `config/default/kustomization.yaml`
the switches `[PROMETHEUS]` for a ServiceMonitor and `[CERTMANAGER]` with
`[METRICS-WITH-CERTS]` for a certificate from cert-manager.

The operator logs JSON at info level. `log.level` (`debug`, `info`, `error`)
and `log.format` (`json`, `console`) of the chart change that; with kustomize
or `make run`, the flags `--zap-log-level`, `--zap-encoder` and `--zap-devel`.
Lines with the same message are thinned beyond 100 a second, to every
hundredth: on a large install a burst of `Reconciler error` does not show
every monitor. `log.level: "2"`, or `--zap-devel`, writes every line.

## Choosing a preset

A preset is a named list of pgwatch metrics with their collection intervals.
These are the presets of pgwatch 6.2.0, the release the operator runs by
default:

| Preset | Metrics | Collects |
|--------|--------:|----------|
| `minimal` | 2 | `instance_up` and `kpi`, one query with the key figures of the instance |
| `basic` | 4 | `instance_up`, `db_size`, `db_stats`, `wal` |
| `standard` | 11 | basic + `table_stats`, `index_stats`, `stat_statements`, `sproc_stats`, `sequence_health`, `cpu_load`, `autovacuum_scores` |
| `exhaustive` | 32 | standard + `backends`, `locks`, `bgwriter`, `checkpointer`, `replication`, `replication_slots`, `archiver`, `wal_size`, `table_io_stats`, `table_bloat_approx_summary_sql`, `stat_activity`, `settings_num` and more |
| `exhaustive_no_python` | 31 | exhaustive without `cpu_load` |
| `full` | 48 | exhaustive + the `reco_*` recommendations, `kpi`, `stat_ssl`, `logical_subscriptions` and the `psutil_*` operating-system metrics |
| `recommendations` | 8 | only the `reco_*` checks (missing or unused indexes, superusers, ...); rows appear only when there is something to report |
| `rds`, `aurora`, `azure`, `gce`, `aiven` | 22-32 | exhaustive without what the managed service does not expose |
| `debug` | 73 | everything, every 30 seconds; for development only |

Things to know before picking one:

- `cpu_load` and the `psutil_*` metrics need PL/Python helper functions in the
  monitored database, which the operator does not create. Where they are
  missing the collector logs an error for these metrics on every attempt and
  collects the rest. `exhaustive_no_python` is `exhaustive` without them and is
  the better choice unless you install the helpers yourself.
- `stat_statements` and `stat_statements_calls` need the `pg_stat_statements`
  extension in the monitored database; `reco_add_index` (presets
  `recommendations`, `full`, `aiven`) needs `pg_qualstats`. Without the
  extension the metric fails and is logged like the helper-based ones.
- The presets for managed services do not contain `instance_up`, so
  `pgwatch_instance_up` is not exported with value `1` for them. Alert on a
  series they do have going missing, for example
  `absent(pgwatch_db_stats_numbackends{dbname="<monitor>"})`.
- `autovacuum_scores`, `recovery` and `stat_lock` only have SQL for PostgreSQL
  19 and newer; on older servers they are skipped.
- Since pgwatch 6 the presets collect `settings_num` instead of `settings`:
  one series `pgwatch_settings_num_value{name="<setting>"}` per numeric server
  setting, instead of one series per setting
  (`pgwatch_settings_max_connections`, ...).
- pgwatch has more presets, for other kinds of sources: `patroni` and
  `postgres-exporter-basic` for its Prometheus-scraping sources, `pgbouncer`
  and `pgpool` for those poolers. They collect nothing from a PostgreSQL
  database and cannot be used for a monitor (see
  [presets](crd-reference.md#presets)).

The exact contents are in the registry the operator embeds,
[`internal/builder/pgwatchdata/metrics.yaml`](../internal/builder/pgwatchdata/metrics.yaml).
Built-in SQL exists for PostgreSQL 14 and newer; an older server gets
`instance_up` and little else.

### How pgwatch 6 collects

One worker per database fetches every metric that is due, over a single
connection and in one batch. A monitor therefore normally holds one session in
each database it collects, and only while it collects (pgwatch 5 held up to
four), and `pgwatch_backends_*` no
longer counts the collector's own extra sessions. The flip side: a slow or
lock-blocked metric query holds back every other metric of the same database,
see [query time](crd-reference.md#query-time).
