# CRD Reference

## PgpilotMonitor

**API Version:** `pgpilot.io/v1`
**Short Name:** `pm`
**Scope:** Namespaced

One PgpilotMonitor creates one pgwatch pod that monitors a PostgreSQL
database, and where [`spec.additionalDatabases`](#specadditionaldatabases)
lists them, more databases of the same server.

A monitor decides what runs in its namespace and which Secrets that reads:
[security.md](security.md) says what permission to write one amounts to.

Keep `metadata.name` to at most 55 characters and without dots: the generated
Deployment and Service are named `pgpilot-<name>`, and a Service
name has to be a DNS label of at most 63 characters. A longer or dotted name
is accepted by the API server, but the Service cannot be created for it.

### spec.database

Credentials can be provided in two ways — exactly one is required:
**inline** (`username` + `password`, dev/test only: they are part of the
PgpilotMonitor, readable by everyone who may read it and stored in etcd as
it is) or **Secret-based** (`credentialsSecret`, recommended for production).
Inline credentials reach the collector through a Secret the operator generates
for them, `pgpilot-<monitor>-credentials`; they are not in its pod template.
An operator installed without the right to write Secrets
(`credentials.inline=false` in the chart) does not roll such a monitor out:
it reports `InlineCredentialsDisabled`.

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `host` | string | yes | | PostgreSQL host: DNS name, IPv4 or IPv6 address (brackets optional). The port goes into `port`, not here; max 253 chars |
| `port` | int32 | no | `5432` | PostgreSQL port (1-65535) |
| `database` | string | yes | | Logical database name (max 63 chars) |
| `sslmode` | enum | no | `disable` | `disable`, `allow`, `prefer`, `require`, `verify-ca`, `verify-full`. Whether the connection uses TLS, and how the server is checked: not at all up to `require`; against a certificate authority with `verify-ca`; against it and the host name with `verify-full`. The authority is the one of `tls.caSecretRef`, without it the public ones of the pgwatch image |
| `username` | string | no* | | Inline DB username (dev/test only) |
| `password` | string | no* | | Inline DB password (dev/test only) |
| `credentialsSecret` | object | no* | | Reference to a Secret (see below) |
| `tls` | object | no | | Certificates for the connection (see below) |
| `customTags` | map[string]string | no | | Additional labels added to every measurement. Keys must not be empty, start with `__` or be `dbname` (pgwatch sets it to the monitor name). The operator adds `namespace`, the namespace of the monitor; a `namespace` key set here is replaced by it. Prefer plain label names: on the Prometheus sink any character outside `[a-zA-Z0-9_]` is exported as `_`. Max 32 entries |

*Exactly one of (`username`+`password`) or `credentialsSecret` must be set.

### spec.database.credentialsSecret

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `name` | string | yes | | Secret name in the same namespace (a valid object name: lower-case letters, digits, `-`, `.`; max 253 chars) |
| `usernameKey` | string | no | `username` | Key inside the Secret for the database username (letters, digits, `-`, `_`, `.`) |
| `passwordKey` | string | no | `password` | Key inside the Secret for the database password (letters, digits, `-`, `_`, `.`). The key must exist; its value may be empty |

### spec.database.tls

The Secrets, in the monitor's namespace, that hold the certificates for the
connection to the database. The collector pod mounts them read-only. The
operator checks that each exists, has its keys and holds what pgwatch can
load, reports what is wrong as `SecretNotFound`, `SecretKeyMissing` or
`InvalidCertificate`, and replaces the pod when one of them changes: see
[Renewing a certificate](troubleshooting.md#renewing-a-certificate).

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `caSecretRef.name` | string | yes | | Secret with the certificate authority the server's certificate has to be signed by: one or more PEM certificates. Needs `sslmode` `require`, `verify-ca` or `verify-full`; with `require` it makes the collector check the server as `verify-ca` does. The API server refuses it with any other `sslmode`, which would leave the server unchecked whatever is named here |
| `caSecretRef.key` | string | no | `ca.crt` | Key inside that Secret (letters, digits, `-`, `_`, `.`) |
| `clientCertSecretRef.name` | string | yes | | Secret with a client certificate and its private key, for a server that asks for one (`pg_hba.conf` method `cert`, or `clientcert=verify-full`). A Secret of type `kubernetes.io/tls`, as cert-manager writes it, has the default keys. Refused with `sslmode: disable`: a connection without TLS presents no certificate |
| `clientCertSecretRef.certKey` | string | no | `tls.crt` | Key of the certificate, PEM, with its chain if it has one |
| `clientCertSecretRef.keyKey` | string | no | `tls.key` | Key of the private key: PEM, without a passphrase, and the first PEM block of the value. May be the same key as `certKey`, for a Secret that holds both in one value: the private key first, then the certificate |

`caSecretRef` and `clientCertSecretRef` are each optional, and `name` is
required in the one that is set. None of them can name
`pgpilot-<monitor>-credentials`, the Secret the operator generates for
inline credentials (`GeneratedSecretReferenced`).

What the server makes of a client certificate is its own configuration:

- with the `pg_hba.conf` method `cert` the certificate is the login. Its
  common name has to be the database user, or be mapped to it by the server
  (`map=`), and no password is asked for. The monitor still needs a
  `username`, that user, and a `password` key, whose value is not used;
- with `clientcert=verify-full` on another method (`scram-sha-256`, ...) the
  certificate is asked for in addition: the common name has to match, and
  the password has to be the right one as well.

```yaml
spec:
  database:
    host: users-db.team-users.svc.cluster.local
    database: users
    sslmode: verify-full
    credentialsSecret:
      name: users-db-monitor-creds
    tls:
      caSecretRef:
        name: users-db-ca
      clientCertSecretRef:
        name: users-db-monitor-cert
```

### spec.metrics

At least one of `preset`, `fromLibraries` or `custom` must be set.

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `preset` | string | no* | | pgwatch built-in preset, see [presets](#presets). Starts with a lower-case letter, then lower-case letters, digits and `_`; max 63 chars |
| `fromLibraries` | []LibraryRef | no* | | References to PgpilotMetricLibrary CRs in the same namespace (`name`, max 253 chars). Each library at most once; max 32 |
| `custom` | []MetricDefinition | no* | | Inline custom metrics (prefer libraries for shared metrics). Names must be unique; max 256 |

### spec.additionalDatabases

More databases of the server of `spec.database`, read by the same collector
pod: one monitor, one Deployment, one ConfigMap, several databases. At most 8.
[several-databases.md](several-databases.md) is the guide: when it fits, what
to collect where, and how to move from a monitor for each database.

```yaml
spec:
  database:
    host: pg1.db.svc
    database: postgres
    credentialsSecret: {name: pgwatch-creds}
  metrics:
    preset: exhaustive          # belongs to spec.database
  additionalDatabases:
    - name: app-a               # series carry dbname="<monitor>_app-a"
      database: application_a
      metrics:
        builtin:
          - {name: table_stats, interval: 5m}
          - {name: index_stats, interval: 15m}
        fromLibraries:
          - name: relation-extras  # a PgpilotMetricLibrary of the namespace
      customTags: {app: a}
    - name: app-b
      database: application_b
      metrics:
        builtin:
          - {name: table_stats, interval: 10m}
```

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `name` | string | yes | | Tells the databases of the monitor apart, and is part of the `dbname` label of the series: `<monitor>_<name>`. Lower-case letters, digits, `-` and `_`, starting and ending with a letter or digit; max 63 chars; each name once. Changing it starts new series |
| `database` | string | yes | | Name of the database on the server of `spec.database`. At most 63 bytes, the longest name PostgreSQL has. Each database once, and not the one of `spec.database` |
| `metrics.builtin` | []BuiltinMetric | no* | | Metrics of pgwatch by name, each name once; max 64 |
| `metrics.builtin[].name` | string | yes | | Name of a metric in pgwatch's registry, such as `table_stats`. A lower-case identifier, max 63 chars |
| `metrics.builtin[].interval` | duration | yes | | How often it is collected, such as `5m`. At least `1s` |
| `metrics.fromLibraries` | []LibraryRef | no* | | PgpilotMetricLibrary objects of the namespace (`name`, max 253 chars), whose metrics are collected from this database. Each library once; max 32 |
| `customTags` | map[string]string | no | | Labels of the series of this database, on top of `spec.database.customTags`; where both have a key, the value given here is used. The same keys are refused as there. Max 32 |

\* At least one of `metrics.builtin` and `metrics.fromLibraries` must be set.

**What is shared.** Host, port, `sslmode`, certificates and credentials are
those of `spec.database`, and cannot differ. A database on another server, or
one that is read as another role, is another monitor. The role has to be
allowed to connect to each database (`CONNECT`, and a line in `pg_hba.conf`
that matches it).

**What is collected where.** `spec.metrics` belongs to `spec.database`, and
that is the place for what describes the whole server: WAL, replication,
checkpoints, the settings. An additional database lists what differs from one
database to the next, such as the statistics of tables and indexes. It has no
preset, because every preset of pgwatch holds metrics of the whole server,
which would be collected and exported once more for each database. Such a
metric is collected where it is listed all the same. For those pgwatch's
registry marks as metrics of the instance (`wal`, `bgwriter`, `replication`,
`archiver`, ...) the operator says so in a `ServerLevelMetric` event; the
registry does not mark all of them (`checkpointer`, `settings`, `wal_stats`
are not), so the event is a hint and no complete check.

Some metrics of pgwatch are stored under one name: the `reco_*` metrics as
`recommendations`, `table_stats_approx` as `table_stats`, `db_size_approx` as
`db_size`, `stat_statements_no_query_text` as `stat_statements`. On the
Prometheus sink two of them, listed for one database, replace each other at
every collection, and only one is exported; the operator says so in a
`SharedStorageName` event. List one of them. (A gRPC receiver gets them all.)

The names under `builtin` are checked against the registry of the pgwatch
release the operator is built for. One it does not have, and one that belongs
to a connection pooler (`pgbouncer_stats`, ...), is reported as
[`InvalidMetric`](troubleshooting.md#invalidmetric). pgwatch collects a
metric only from PostgreSQL versions it has a statement for and says nothing
where it has none; `autovacuum_scores`, for one, exists from PostgreSQL 19.

**Libraries.** Every metric of a library listed under `fromLibraries` is
collected from that database, at the interval its definition gives, or every
minute where it gives none. A library can be listed for `spec.database`
(under `spec.metrics`), for additional databases, or for both; it is
collected from the databases that list it and from no other. Listing a metric
of the library under `builtin` as well sets how often this database collects
it, where the definition names no interval: that is how one library is
collected at different intervals from different databases.

**One definition for a name.** The collector has one definition for a metric
name, for all its databases. A monitor in which a name would be one statement
for one database and another for the next is reported as `InvalidMetric`: two
libraries that define a name differently, listed for two databases; a
definition under the name of a built-in metric that another database lists,
or that the preset of `spec.metrics` holds; a definition of `instance_up`,
which the operator collects from every additional database. The same
definition for several databases is fine, at whatever intervals.

**Series.** The series of an additional database carry
`dbname="<monitor>_<name>"` and the `namespace` of the monitor. The name of a
monitor has no underscore, so such a `dbname` is never that of another
monitor. The operator has `instance_up` collected from every additional
database, every minute unless the entry lists it with an interval of its own:
`pgwatch_instance_up{dbname="<monitor>_<name>"}` says whether that database
can be reached. While pgwatch cannot connect to a database, the `0` it writes
carries the `dbname` alone, without the namespace and the tags, as it does
for the database of the monitor: see
[observability.md](observability.md#prometheus-annotation-based-discovery).

**Connections.** Every database is a connection pool of its own in the
collector, of at most as many sessions as
[`spec.connections.maxPerDatabase`](#specconnections) says, 4 where it says
nothing. A monitor with two additional databases can therefore hold up to 12
sessions of its role, and 24 while its pod is being replaced, unless
[`spec.rollout.strategy`](#specrollout) is `Recreate`. What a collector
really holds, and what a role with a `CONNECTION LIMIT` means for it, is
under [spec.connections](#specconnections).

**Time limits.** Each database is collected in a loop of its own, with the
[time limit](#query-time) of its own intervals. The `instance_up` the
operator adds counts among them: unless the entry lists `instance_up` with a
longer interval, the metrics of an additional database that are due together
share a limit of 60 seconds, whatever their intervals. A slow statement in
one database does not hold back the others.

**Changes.** Adding, changing or removing a database replaces the collector
pod, and with it the collection from all of them. The order of the list does
not matter.

### spec.sinks

At least one sink must be enabled; pgwatch does not start without one. When
`prometheus` is left out it is enabled with the defaults below, so `sinks: {}`
gives a Prometheus endpoint on port 9187. To use the gRPC sink alone, set
`prometheus.enabled: false` explicitly.

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `prometheus.enabled` | bool | no | `true` | Enable Prometheus /metrics endpoint. With `false` the monitor has no Service and no ServiceMonitor, and its pod has no port and no probes: nothing listens in it. Such a pod counts as available once it has run for a minute, which is longer than pgwatch waits for a receiver that does not answer |
| `prometheus.port` | int32 | no | `9187` | Port for /metrics (1-65535) |
| `grpc.enabled` | bool | no | `false` | Enable gRPC sink |
| `grpc.endpoint` | string | when enabled | | gRPC receiver host:port, no whitespace, max 512 chars. pgwatch takes credentials for the receiver from the address (`user:password@host:port`); written there they are readable in the monitor and in the arguments of the pod, see [security.md](security.md#who-can-read-what-a-monitor-holds) |
| `grpc.tls.caSecretRef` | string | no | | Name of a Secret in the monitor's namespace with, under the key `ca.crt`, the certificate authority the receiver's certificate has to be signed by. Naming it is what turns TLS on: the collector then refuses a receiver that authority did not sign for, or whose certificate is not for the host in `endpoint`. Without it the connection is plaintext, and a receiver that only speaks TLS makes the collector exit at once. The Secret is checked and followed like those of `spec.database.tls`. The API server takes any value here, because the field was stored before it had a meaning; one that is not the name of a Secret is reported as `SecretNotFound`. An `sslrootca` parameter in `endpoint`, the way to name an authority before this field worked, gives way to the Secret |

#### Presets

The presets of pgwatch 6.2.0 that a monitor can use: `minimal`, `basic`,
`standard`, `exhaustive`, `exhaustive_no_python`, `full`, `debug`,
`recommendations`, and for managed services `rds`, `aurora`, `azure`, `gce` and
`aiven`. [observability.md](observability.md#choosing-a-preset) describes them.

The list is that of the pgwatch release the operator is built for, also for a
monitor whose `spec.image` names another release. A monitor that only names a
preset runs on the definitions inside its image; a preset that this list has
and an older image lacks collects nothing there.

A name that is not a preset is not rejected when the object is created (the
list belongs to the pgwatch release, not to the API). The operator reports it
instead: the monitor gets `Ready=False` and `ConfigGenerated=False` with reason
`InvalidPreset`, a message that lists the usable names, and a warning event;
no collector is created for it, and a collector that already runs keeps its
last valid configuration. The same happens for the presets pgwatch ships for
other kinds of sources, which collect nothing from a PostgreSQL database:
`patroni` (for its Prometheus-scraping sources), `pgbouncer` and `pgpool`. A
name with other characters than the pattern above allows, such as
`postgres-exporter-basic`, is refused by the API server itself.

### spec.resources

Standard Kubernetes `ResourceRequirements` (`requests`, `limits`) of the
pgwatch container, handed on as they are. The operator sets nothing of its own
when the field is left empty: what a `LimitRange` of the namespace gives a
container without requests then applies, and without one the pod is
`BestEffort`, the first to be evicted when its node runs short of memory. In a
namespace with a `ResourceQuota` on CPU or memory a pod without requests and
limits cannot be created at all; the monitor then reports `PodCreateFailed`
with the API server's message. Setting at least requests is recommended:

```yaml
spec:
  resources:
    requests:
      cpu: 50m
      memory: 64Mi
    limits:
      memory: 256Mi
```

How much memory a collector needs grows with the number of tables, indexes and
statements the preset reports on; watch it before settling on a limit.

`claims`, the third field of `ResourceRequirements`, cannot be used: it refers
to resource claims of the pod, and the collector pod has none. A monitor that
sets it reports `ApplyRejected`; on a cluster where resource claims are not
turned on, as on Kubernetes 1.28 and 1.30, the API server drops the field
without a word instead.

### spec.image

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `repository` | string | no | `cybertecpostgresql/pgwatch` | pgwatch image repository |
| `tag` | string | no | `6.2.0` | Image tag. Leave unset to run the pgwatch release the operator is built for |
| `pullPolicy` | enum | no | `IfNotPresent` | `Always`, `IfNotPresent`, `Never`. Set on the pgwatch container as it is; the default also holds for the tag `latest`, which Kubernetes would otherwise pull at every start |
| `pullSecrets` | []object | no | | Secrets in the monitor's namespace with credentials for the image's registry, each as `- name: <secret>` (type `kubernetes.io/dockerconfigjson`). At most 8, each once. The kubelet reads them; the operator does not, and does not check that they exist: a missing one shows as `ImagePullBackOff` when the image cannot be pulled without it |

An operator started with a list of allowed repositories
(`collector.allowedImageRepositories` in the chart) runs only images of
those and of its default repository. A monitor that names another reports
`ImageNotAllowed` and nothing is rolled out for it; a collector that names
such an image is removed. See [troubleshooting](troubleshooting.md#imagenotallowed).

The defaults of `repository` and `tag` are applied by the operator when it
builds the collector pod; they are not written into the object. A monitor that
leaves them unset therefore moves to the newer pgwatch release when the
operator is upgraded, and one that sets them stays where it is. (Monitors
created under operator v1.0.2 or older had `tag: "5.1.0"` written into them;
see [troubleshooting](troubleshooting.md#collector-still-runs-an-old-pgwatch-after-an-operator-upgrade).) Setting a tag
is only needed to hold a monitor back. A monitor that only names a preset then
runs on the metric definitions of that release; one that combines a preset
with metrics of its own is handed the definitions of the operator's default
release whatever its tag (see [architecture.md](architecture.md#metricsyaml)).

### spec.serviceMonitor

How the ServiceMonitor of the monitor is generated. It has one only where the
cluster serves the ServiceMonitor API of the prometheus-operator and the
monitor's Prometheus sink is on; see
[observability.md](observability.md#servicemonitor-prometheus-operator).

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `enabled` | bool | no | `true` | Whether a ServiceMonitor is generated. `false` removes the one the monitor has |
| `interval` | duration | no | `30s` | How often Prometheus scrapes the collector, as a Go duration (`15s`, `1m`); 1s to 5m. Prometheus returns a series for five minutes after its last sample, so a longer interval would leave gaps in every series |
| `scrapeTimeout` | duration | no | `10s` | How long Prometheus waits for an answer; 1s to 5m and not longer than `interval`. Unset, it is 10s, or the interval where that is shorter |
| `labels` | map[string]string | no | | Labels of the ServiceMonitor, on top of those of `spec.serviceMetadata.labels`, which it also carries. Valid label keys and values, not under `pgpilot.io/`; max 32 |

### spec.scheduling

Where the collector pod may run. The fields are those of a pod and are passed
on as they are. What only a pod is refused for, a toleration with an operator
that does not exist for example, is reported when the collector is rolled
out: `ApplyRejected` with the API server's words, or `PodCreateFailed` for
what is only found when the pod is made (a priority class that does not
exist). A pod that no node can take shows as `Unschedulable`.

The fields are those of the Kubernetes version the operator is built with.
One that the cluster's version does not have yet (`matchLabelKeys` in a pod
affinity term before 1.29, `valueFrom.fileKeyRef` in `spec.env` before 1.34)
is accepted in the monitor and refused with the Deployment: `ApplyRejected`,
"field not declared in schema".

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `nodeSelector` | map[string]string | no | | The pod runs only on nodes with all of these labels. At most 32 entries; values have to be label values |
| `tolerations` | []Toleration | no | | Taints the pod tolerates. At most 32 |
| `affinity` | Affinity | no | | Node affinity, pod affinity and pod anti-affinity |
| `topologySpreadConstraints` | []TopologySpreadConstraint | no | | Spread over zones or nodes. A collector is one pod, so a constraint is of use with a `labelSelector` that takes in the collectors of the other monitors of the namespace as well, such as `app.kubernetes.io/managed-by: pgpilot-operator`; a constraint does not count pods of other namespaces (a pod anti-affinity term with a `namespaceSelector` does). At most 8, and as in a pod one for each pair of `topologyKey` and `whenUnsatisfiable` |
| `priorityClassName` | string | no | | PriorityClass of the pod |

```yaml
spec:
  scheduling:
    nodeSelector:
      pool: monitoring
    tolerations:
      - key: dedicated
        operator: Equal
        value: monitoring
        effect: NoSchedule
```

### spec.serviceAccountName

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `serviceAccountName` | string | no | `default` | ServiceAccount of the collector pod, in the monitor's namespace. The collector never talks to the Kubernetes API, and the kubelet mounts no token of the account into its pod. The account matters for what is bound to it: image pull secrets, a security context constraint on OpenShift, and an identity of a cloud provider. One that does not exist shows as `PodCreateFailed` |

Whoever may write a PgpilotMonitor can run a container, of an image of their
choosing, as any ServiceAccount of the namespace. That the kubelet mounts no
token does not take the account's cloud identity away: EKS and Azure
workload identity add a token of their own to the pod of an account that is
set up for them, and GKE hands the identity out without one. Give the
permission to write monitors to those you would let create pods.

### spec.env

Environment variables of the pgwatch container, after `PGUSER` and
`PGPASSWORD`, which the operator sets. At most 64, each name once.

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `name` | string | yes | | Letters, digits and `_`, not starting with a digit; max 128 chars |
| `value` | string | no | | The value, max 4096 chars. `$(NAME)` refers to a variable that comes before it, as in any pod |
| `valueFrom` | EnvVarSource | no | | Take the value from a Secret, a ConfigMap or a field of the pod instead. Not together with `value` |

What they are for, and what not:

- settings of the PostgreSQL driver that the connection string does not
  carry: `PGOPTIONS` (`-c statement_timeout=30s`), `PGCONNECT_TIMEOUT`,
  `PGTZ`. What the connection string says wins: `PGHOST`, `PGPORT`,
  `PGDATABASE` and `PGSSLMODE` change nothing. Neither does `PGAPPNAME`:
  pgwatch names its sessions itself;
- settings of pgwatch that have no field of their own, such as
  `PW_MIN_DB_SIZE_MB` or `PW_MAX_PARALLEL_CONNECTIONS_PER_DB`. They hold for
  every database of the collector: `PW_MIN_DB_SIZE_MB` also leaves out an
  additional database that is smaller. An option the
  operator passes on the command line wins over its variable
  (`PW_INSTANCE_LEVEL_CACHE_MAX_SECONDS` for a monitor with additional
  databases, where the operator turns that cache off), and the
  options of the sinks the operator does not use (`PW_BATCHING_DELAY`,
  `PW_RETENTION`, ...) change nothing;
- a proxy for the gRPC sink (`HTTPS_PROXY`, `NO_PROXY`).

`PGUSER`, `PGPASSWORD`, `PW_SOURCES`, `PW_METRICS`, `PW_SINK` and
`PW_WEBDISABLE` are refused: they are the credentials, and where pgwatch
finds its configuration and sends what it collects, which is the operator's
to say.

A Secret or ConfigMap that `valueFrom` names is read by the pod once, when it
starts. The operator does not look at it: one that is missing keeps the pod
from starting (`CreateContainerConfigError`), and one that changes does not
replace the pod. A Secret named here is readable by whoever may write the
monitor, as the credentials Secret is.

```yaml
spec:
  env:
    - name: PGOPTIONS
      value: "-c statement_timeout=30s"
```

### spec.connections

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `maxPerDatabase` | int32 | no | | The most sessions the collector holds in one database at a time, 2 to 16. Not set: pgwatch's own 4. One number for every database of the monitor |

pgwatch gives each database of a monitor a connection pool of its own, and
this is the size of each. It has no limit for a single database, and none for
the collector as a whole. The operator passes the number on the command line,
where it wins over `PW_MAX_PARALLEL_CONNECTIONS_PER_DB` in `spec.env`.
Changing it replaces the collector pod.

**How many sessions a collector holds.** Counted in `pg_stat_activity` with
pgwatch 6.2.0:

- A database holds one session while it is collected. pgwatch closes a
  session that was idle for 15 seconds, so a database whose metrics all have
  intervals of a minute or more has no session in between, and one that
  collects something every few seconds keeps its one.
- The database of `spec.database` with the preset `exhaustive_no_python` held
  two for most of the time, and never more, with the limit at 4 as with 2.

The number to plan with is the ceiling: it is what pgwatch may open, and a
`CONNECTION LIMIT` counts what is open at the worst moment.

| | at most |
|---|---|
| one collector | databases × `maxPerDatabase` |
| while its pod is replaced by a rolling update | twice that |
| on the server | the sum over all monitors that read it |

A monitor of three databases: 12 sessions, 24 during a rolling update; with
`maxPerDatabase: 2`, 6 and 12; with `spec.rollout.strategy: Recreate` there
is no second collector to count.

**A role with a `CONNECTION LIMIT`.** The server refuses the session that
would exceed it; it does not make one collector wait for the other. Seen with
a limit that one collector fits into and two do not: the new pod of a rolling
update is refused (`too many connections for role` in its log) and reports
each of its databases as `pgwatch_instance_up 0`, while the old pod goes on
collecting. The new pod counts as available all the same, because it stays
up, so the old one is removed, and the new one collects when pgwatch next
looks at its databases: two minutes later in the test. Give the role room for
two collectors, or use `Recreate`, where the gap is the start of one pod.

**Why not 1.** With one session, pgwatch has none left to look whether a
database is there while a statement runs in it. It waits ten seconds for one,
gives up, and reports the database as down: with a statement of 50 seconds
every minute, more than half of the scrapes showed a database that was only
busy as `pgwatch_instance_up 0`. With two this did not happen once. The
variable in `spec.env` still takes a 1.

### spec.rollout

How the collector pod is replaced when the monitor, a metric library it
lists, a Secret it reads or the operator itself changes.

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `strategy` | string | no | | `RollingUpdate` or `Recreate`. Empty: the operator does not set the strategy of the Deployment, which is a rolling update unless something else changed it |

- **`RollingUpdate`** starts the new pod first and stops the old one once
  the new one is available. For that moment two collectors are connected to
  the database, and a gRPC receiver gets every measurement twice. A change
  whose pod cannot start (an image that cannot be pulled, a quota that is
  used up) leaves the collector that runs in place.
- **`Recreate`** stops the old pod first. A replacement then never has two
  collectors connected, at the price of a gap in the measurements at every
  one, and of no collector at all while a change cannot start: the monitor
  reports `RolloutInProgress`, "with the Recreate strategy the pod of the
  previous spec is stopped first, and no collector runs until then". Choose
  it where the monitoring role has a `CONNECTION LIMIT` that two collectors
  do not fit into, or where a quota has room for one pod.

`Recreate` is no limit on connections. A pod on a node that cannot be
reached is replaced outside any rollout and may still hold its sessions, a
pod that is slow to stop holds them until it is gone, and a role's
`CONNECTION LIMIT` refuses a connection: it does not make one collector wait
for another.

Changing the strategy replaces no pod. The operator sets it with an apply of
its own (field manager `pgpilot-operator-rollout`), apart from the one that
writes the Deployment. With the field empty it gives back what it set and
leaves a strategy alone that was patched onto the Deployment by hand.

### spec.podMetadata / spec.serviceMetadata

| Field | Type | Description |
|-------|------|-------------|
| `labels` | map[string]string | Merged onto generated Pod or Service. Must be valid Kubernetes label keys and values; max 32. |
| `annotations` | map[string]string | Merged onto generated Pod or Service. Keys must be valid Kubernetes annotation keys; max 64. |

The labels and annotations the operator sets itself (`app.kubernetes.io/name`,
`app.kubernetes.io/instance`, `app.kubernetes.io/managed-by`,
`app.kubernetes.io/component`, `pgpilot.io/monitor`, `pgpilot.io/config-hash`,
`pgpilot.io/credentials-version`)
always win over an entry with the same key. Keys under `pgpilot.io/` are
reserved for the operator and are rejected. Other `app.kubernetes.io/*` keys,
such as `app.kubernetes.io/part-of`, are yours to set.

### status

| Field | Type | Description |
|-------|------|-------------|
| `ready` | bool | True when the pgwatch pod of the current spec is running and available, i.e. the rollout has completed. False while a changed spec is rolled out or cannot be, even though the pod of the previous spec keeps collecting. Always says what the `Ready` condition says, and is always present |
| `podName` | string | Name of a pgwatch pod that runs now: a ready one if there is one, otherwise the newest. Empty when none runs |
| `observedGeneration` | int64 | The `.metadata.generation` the status describes. Written on every reconcile, also when the spec could not be applied; the `Ready` condition tells which |
| `lastReconciled` | timestamp | When the operator last changed the status. Not a heartbeat: a reconcile that finds nothing new writes nothing |
| `configHash` | string | SHA-256 of the rendered `sources.yaml` + `metrics.yaml`. A change of it means the collector pod is replaced. The reverse does not hold: a changed image, metrics port (`spec.sinks.prometheus.port`), resources, credentials Secret or pod metadata replaces the pod under the same hash, so it is not a counter of rollouts; for those, watch the `Ready` condition and `podName`. Its first ten characters end the name of the ConfigMap that holds this configuration, `pgpilot-<name>-config-<hash>` |
| `databases` | int32 | Number of databases the collector of the rendered configuration reads: that of `spec.database` and the additional ones. It says what is collected, not whether a database can be reached |
| `conditions` | []Condition | `Ready` (its reason says what is in the way, see [troubleshooting](troubleshooting.md#monitor-stuck-in-readyfalse)), `ConfigGenerated` (`Unknown` when the reconcile did not get as far as rendering the configuration), `CredentialsAvailable` (credentials are configured and, for a Secret, both keys have a value; not a connectivity check), `ServiceMonitorApplied` (only on monitors that are to have a ServiceMonitor: the operator found the prometheus-operator API when it started and the Prometheus sink is on) |

A monitor's name has to fit the objects generated from it: at most 55
characters, lower-case letters, digits and `-`, ending with a letter or digit.
The Service is called `pgpilot-<name>`, and a Service name is a DNS label. A
monitor with another name is accepted by the API (the rule cannot be enforced
there without making existing objects undeletable) and reported with
`Ready=False`, reason `InvalidName`; nothing is generated for it.

### Printer columns

```
$ kubectl get pm
NAME    READY   AGE
my-db   true    5m

$ kubectl get pm -o wide
NAME    READY   POD                HOST              DB       DATABASES   AGE
my-db   true    pgpilot-my-db-...  pg.example.com   myapp    1           5m
```

`DB` is the database of `spec.database`; `DATABASES` counts it and the
[additional ones](#specadditionaldatabases).

---

## PgpilotMetricLibrary

**API Version:** `pgpilot.io/v1`
**Short Name:** `pml`
**Scope:** Namespaced

A reusable collection of pgwatch-compatible SQL metric definitions.

### spec.metrics[]

Between 1 and 256 entries; metric names must be unique within the library.

| Field | Type | Required | Default | Description |
|-------|------|----------|---------|-------------|
| `name` | string | yes | | Metric name. Pattern: `^[a-z_][a-z0-9_]*$`, max 63 chars |
| `description` | string | no | | Human-readable hint |
| `interval` | duration | no | `60s` | Collection period as a Go duration (e.g. `30s`, `5m`); at least `1s`, used in whole seconds. A metric that replaces one of the monitor's preset by name and names no interval keeps the preset's |
| `sqls` | map[string]string | yes | | Minimum PostgreSQL major version -> SQL (see below). 1 to 32 entries; statements must not be empty |
| `gauges` | []string | no | | Columns treated as gauges. `["*"]` = all columns |
| `statementTimeoutSeconds` | int32 | no | `0` | **Deprecated, ignored.** pgwatch has no configurable per-metric timeout (see [query time](#query-time)); set `statement_timeout` on the monitoring role instead |
| `masterOnly` | bool | no | `false` | Collect only on primary instances. Cannot be combined with `standbyOnly` |
| `standbyOnly` | bool | no | `false` | Collect only on standby instances. Cannot be combined with `masterOnly` |
| `isInstanceLevel` | bool | no | `false` | Instance-wide metric (not database-scoped) |

#### sqls keys

A key is the lowest PostgreSQL major version a statement is meant for, written
as a plain integer in quotes: `"14"`, `"17"`. For a given server pgwatch runs
the statement with the highest key that is not above the server's version, so
`"14"` also covers 15, 16 and so on until a higher key is defined. `"0"` covers
every version. A server older than the lowest key gets no data for the metric.

Keys are major versions (`"17"`), not `server_version_num` values (`170000`),
and at most three digits. There is no wildcard key: `"*"`, `"14.2"`, `"v14"` and
`"014"` are rejected.

```yaml
sqls:
  "0":  SELECT ...   # every version below 17
  "17": SELECT ...   # 17 and newer
```

#### Result columns

A column becomes a series `pgwatch_<metric>_<column>` when its type is
`integer`, `bigint`, `real`, `double precision` or `boolean` (exported as 0 or
1). Columns named `tag_<x>` become the label `<x>` instead. Every other type is
dropped without a log line - text, timestamps, and also `numeric`, `smallint`
and `oid`, which is what `avg()`, `round(x, 2)` and `sum()` of a `bigint`
return: cast such results, e.g. `round(avg(x), 2)::float8 AS avg_x`.

Return the measurement time as `(extract(epoch from now()) * 1e9)::int8 AS
epoch_ns`, as pgwatch's own metrics do; without the column pgwatch stamps the
row with its own clock when it fetches it. Either way the Prometheus sink
serves a metric for ten minutes after that timestamp and then drops it until
the next collection, so a metric with an `interval` above ten minutes has gaps
in Prometheus; query it with `last_over_time(...)` over a range longer than
the interval.

#### Query time

pgwatch 6 collects all metrics of a database in one loop over a single
connection: the metrics that are due at the same moment are sent to the server
together. (A monitor is one database unless it has
[additional databases](#specadditionaldatabases), each of which has a loop
and a connection of its own.) Two consequences for custom metrics:

- The metrics of one batch share one time limit: 30 seconds, or the greatest
  common divisor of all the intervals of that database if that is longer (30
  or 60 seconds with most presets). What has not finished by then is cancelled, on
  the server as well, and tried again alone; the limit is then the metric's
  own `interval`, at least 30 seconds. A query slower than the first limit
  therefore runs twice at every collection. One slower than the second never
  produces data; with pgwatch 5 it did, late.
- While a slow query runs, the other metrics of the same database wait,
  `pgwatch_instance_up` included. A long `interval` does not isolate a slow
  metric, it only makes the wait rarer.

Keep metric queries fast, give the monitoring role a `statement_timeout` (and a
`lock_timeout` if the queries can wait on locks), and put a query that is
heavy by nature into a PgpilotMonitor of its own: there it is the only metric
of its batch, the single limit is its own interval, and it can only delay
itself.

### status

| Field | Type | Description |
|-------|------|-------------|
| `observedGeneration` | int64 | Last reconciled `.metadata.generation` |
| `metricCount` | int32 | Number of metric definitions in the library |
| `conditions` | []Condition | `Valid` — `True` when every definition can be used. `False` with reason `InvalidMetric` when a definition stored before a validation rule existed breaks it (the message names the metric and what is wrong; monitors that use the library report `InvalidMetric` too), or with reason `Empty`. The SQL itself is not checked. On Kubernetes before 1.33 the status of a library that breaks a rule cannot be written, and keeps what an earlier release left there (`True`) |

### Printer columns

```
$ kubectl get pml
NAME               METRICS   AGE
business-metrics   2         5m
```

---

## MetricDefinition (shared type)

Used in both `PgpilotMonitor.spec.metrics.custom[]` and `PgpilotMetricLibrary.spec.metrics[]`. Fields are identical to the PgpilotMetricLibrary `spec.metrics[]` table above.
