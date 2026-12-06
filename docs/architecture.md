# Architecture

## Overview

pgpilot-operator is a Kubernetes operator that manages [pgwatch v6](https://github.com/cybertec-postgresql/pgwatch) instances declaratively through CRDs. It does not reinvent metrics collection — pgwatch handles that. The operator handles the Kubernetes lifecycle.

## Core design decisions

1. **One PgpilotMonitor = one pgwatch pod.** Even though pgwatch can monitor many databases from a single process, a monitor is one pod for one database, for namespace isolation, small blast radius, and a simple mental model. The databases of one server are the exception a monitor can ask for: `spec.additionalDatabases` adds them to its pod, see "Several databases" below.

2. **pgwatch runs in file-based (read-only) mode.** The operator generates `sources.yaml` and, for a monitor with metric definitions of its own, `metrics.yaml`, mounts them via a ConfigMap, and passes `--sources` (and then `--metrics`). pgwatch cannot mutate its own configuration.

3. **This operator only observes.** It does not act on metrics. Future action operators (bloat, advisor, emergency) are separate projects.

## Resource flow

```
PgpilotMonitor CR
       │
       ▼
  ┌─────────────────────────────────────────┐
  │         PgpilotMonitor Controller       │
  │                                         │
  │  1. Validate credentials source         │
  │     (inline or Secret — exactly one);   │
  │     inline: generate a Secret for them  │
  │  2. Resolve PgpilotMetricLibrary refs   │
  │  3. Merge metrics (preset + libs + custom) │
  │  4. Generate ConfigMap (sources.yaml,   │
  │     metrics.yaml if needed), named      │
  │     after the SHA-256 of its content    │
  │  5. Generate Deployment (1 replica)     │
  │  6. Generate Service (Prometheus sink)  │
  │  7. Generate ServiceMonitor (optional)  │
  │  8. Once the rollout is complete:       │
  │     remove earlier ConfigMaps           │
  │  9. Update status + conditions          │
  └─────────────────────────────────────────┘
       │
       ▼
  ┌───────────────┐  ┌────────────────┐  ┌──────────┐  ┌────────────────┐
  │   ConfigMap   │  │  Deployment    │  │ Service  │  │ ServiceMonitor │
  │ sources.yaml  │  │  1 replica     │  │ :9187    │  │ (if prom-op)   │
  │ (metrics.yaml)│  │  pgwatch pod   │  │          │  │                │
  └───────────────┘  └────────────────┘  └──────────┘  └────────────────┘
```

All child resources have `OwnerReferences` pointing to the `PgpilotMonitor`, so garbage collection is automatic on deletion. The Service and the ServiceMonitor exist only while the monitor's Prometheus sink is on, the ServiceMonitor only while `spec.serviceMonitor.enabled` is not `false`.

## ConfigMap content

### sources.yaml

A list in pgwatch format, of one element for a monitor without `spec.additionalDatabases`. The `conn_str` never contains
credentials — pgwatch's pgx driver picks up `PGUSER` / `PGPASSWORD`
from the environment:

```yaml
- name: <monitor-name>
  conn_str: postgresql://<host>:<port>/<db>?sslmode=<mode>   # plus sslrootcert, sslcert and
                                    # sslkey for spec.database.tls
  kind: postgres
  preset_metrics: <preset>          # if only preset is set (no custom)
  custom_metrics:                   # if custom definitions are set, or
                                    # if preset + custom are combined
                                    # (operator expands preset into this)
    metric_name: <interval_seconds>
  is_enabled: true
  custom_tags:
    env: prod                       # spec.database.customTags
    namespace: <monitor-namespace>  # always, set by the operator
```

The name of the source is the monitor's name (`<monitor>_<name>` for an
additional database); pgwatch exports it as the `dbname` label. The `namespace` tag tells two monitors of one name in two
namespaces apart, and is the operator's: a `namespace` key in
`spec.database.customTags` does not replace it.

`PGUSER` / `PGPASSWORD` always come from a Secret (`valueFrom.secretKeyRef`),
never from a value in the pod template:
- `spec.database.credentialsSecret`, the monitor's own, or
- `pgpilot-<monitor>-credentials`, which the operator generates from inline
  `spec.database.username` / `password` and removes again when the monitor
  no longer has them.

### metrics.yaml

Present only for a monitor with metric definitions of its own, inline or
from a library, and only then is the collector started with `--metrics`. A
monitor that just names a preset has no such file: its collector resolves the
preset from the registry inside its image, the definitions that belong to the
pgwatch release it runs.

pgwatch's `--metrics <file>` flag **replaces** that registry rather than
adding to it. For a monitor that combines a preset with metrics of its own,
the file therefore has to hold everything: the operator embeds pgwatch's own
`metrics.yaml` at build time via `go:embed`, hands every built-in metric and
preset on as it is written there, and puts the monitor's definitions on top
(a definition with the name of a built-in metric replaces it).

The embedded file is the unmodified registry of one pgwatch release, the same
release whose image a monitor runs by default
(`internal/builder/pgwatchdata/VERSION`; `make update-pgwatch-registry` fetches
another one). A monitor that combines a preset with metrics of its own and
pins another `spec.image.tag` still receives this registry: the two are meant to be used
together, which is why leaving the tag unset is the recommended setting. The
names of the presets are checked against this registry for every monitor.

In `sources.yaml` such a monitor lists its preset's metrics one by one, at the
preset's intervals, next to its own. A metric of its own that replaces one of
the preset keeps the preset's interval unless its definition names one.

```yaml
metrics:
  # All pgwatch built-in metrics (when preset is used) + user custom metrics.
  metric_name:
    sqls:
      13: |
        SELECT ...
    gauges: ["*"]
    is_instance_level: false
presets:
  # All built-in presets, as the release ships them.
  exhaustive:
    description: ...
    metrics:
      db_stats: 60
      ...
```

## The collector pod

One Deployment with one replica runs pgwatch for a monitor.

- **Port and probes.** With the Prometheus sink the container has the port
  `metrics` (9187 unless `spec.sinks.prometheus.port` says otherwise) and TCP
  liveness and readiness probes of it. Without that sink nothing listens in
  the pod (pgwatch's web server is turned off, and the gRPC sink only
  connects out), so there is neither a port nor a probe. The kubelet restarts
  a collector that exits in either case; in place of a readiness probe the
  Deployment then has `minReadySeconds: 60`. pgwatch asks its gRPC receiver
  for a sign of life when it starts and exits without one: at once when the
  connection is refused or the name does not resolve, after 20 to 50 seconds
  when nothing answers at all (a NetworkPolicy or firewall that drops the
  packets). A minute outlasts that, so a collector that cannot deliver never
  counts as running, and never takes the place of one that can.
- **Several databases.** `spec.additionalDatabases` adds sources to the one
  collector of a monitor: `sources.yaml` then holds the database of
  `spec.database` under the name of the monitor, and each additional one
  under `<monitor>_<name>`, with the same server, certificates and
  credentials. pgwatch gives every source a connection pool and a worker of
  its own. The collector has one metric registry for all of them, so where
  the monitor is handed a `metrics.yaml` it holds pgwatch's built-in
  definitions as well; and it is started with
  `--instance-level-cache-max-seconds=0`, because the cache pgwatch keeps
  for metrics of the whole server does not tell the databases of a server
  apart.
- **Changes.** A changed configuration, changed credentials or a new image
  replace the pod. Unless the monitor says otherwise (`spec.rollout.strategy:
  Recreate`, which stops the old pod first and accepts a gap for it), the
  Deployment keeps Kubernetes' default strategy: the new
  pod is started first and the old one stopped when the new one is ready.
  For a moment two collectors query the database, and with the gRPC sink
  both send; with the gRPC sink alone that moment is the minute above. In return a change that cannot start (an image that cannot be
  pulled, a `ResourceQuota` without room for a second pod) leaves the
  collector that runs in place, and the monitor says why it is not ready
  (`ImagePullBackOff`, `PodCreateFailed`, `RolloutStuck`). In a namespace
  whose quota has room for exactly one collector pod, a change therefore
  waits until there is room for a second one.
- **Security.** The container runs as a non-root user with a read-only root
  filesystem, without capabilities and without privilege escalation, under
  the `RuntimeDefault` seccomp profile; the pod passes the `restricted` Pod
  Security Standard. The kubelet mounts no ServiceAccount token, whichever
  account `spec.serviceAccountName` names; what a cloud provider binds to
  that account reaches the pod all the same, see
  [crd-reference.md](crd-reference.md#specserviceaccountname).
- **User.** The pgwatch image names no user, which means root, and the pod
  refuses to run as root, so someone has to name one. Who does is a property
  of the cluster, not of a monitor, and so a setting of the operator
  (`--collector-run-as-user`, `collector.runAsUser` in the chart): 65534
  ("nobody") by default. On OpenShift the restricted security context
  constraints assign a user from the range of the namespace and refuse any
  other, 65534 included, so there the pod names none. The operator
  recognises OpenShift by the API group `security.openshift.io` when it
  starts. OpenShift does not check pods in every namespace: in `default`,
  `kube-system`, `kube-public`, `openshift`, `openshift-infra` and
  `openshift-node` nothing assigns a user and nothing refuses one, and a
  collector there keeps 65534. `none` and a user ID say it explicitly, for
  every namespace alike. The files the collector reads are readable by any
  user, and `/tmp` is writable by any, so whichever user it is given works.
  The pod sets no group and no `fsGroup`.
- **Placement.** `spec.scheduling` (node selector, tolerations, affinity,
  topology spread constraints, priority class), `spec.image.pullSecrets` and
  `spec.serviceAccountName` are the fields of the pod of the same names and
  are passed on as they are; a monitor that sets none of them has none of
  them in its pod. The ServiceAccount is the exception: it is always named,
  `default` when the monitor names none. The API server keeps a deprecated
  field of the pod in step with it and fills an account that is left out
  from there, so an account that was named once would otherwise stay after
  it was taken out of the monitor.
- **Environment.** `PGUSER` and `PGPASSWORD` from the credentials Secret,
  then the variables of `spec.env`. The names the operator sets or passes to
  pgwatch itself are refused there, see
  [crd-reference.md](crd-reference.md#specenv).
- **Scratch space.** `/tmp` is an `emptyDir`, the one writable place. The pod
  template names it in `cluster-autoscaler.kubernetes.io/safe-to-evict-local-volumes`,
  so that it does not keep the cluster autoscaler from removing a node.
- **Image.** `spec.image`, with the operator's pgwatch release for whatever
  is left unset; `spec.image.pullPolicy` is set on the container. A monitor
  names its image and the operator runs it, so permission to write a monitor
  is permission to run any image in its namespace, unless the operator was
  given a list of allowed repositories (`--allowed-image-repositories`,
  `collector.allowedImageRepositories` in the chart). With one, the image has
  to be of the operator's default repository or of a repository on the list.
  What is judged is the reference the pod would name, repository and tag
  together, read the way a container runtime reads it: a comparison of the
  `repository` field with the list could be led astray by a tag that moves
  the reference to another registry. Under a list the pod is given that
  reference in full, with its registry: containerd reads a name without one
  as Docker Hub's, CRI-O asks the registries of its configuration in turn,
  and what is pulled has to be what was judged. A monitor that asks for an
  image that is not allowed reports `ImageNotAllowed`, and nothing is rolled
  out for it. The list is also held against a collector that is not being
  replaced: where the reconcile of a monitor ends without writing its
  Deployment (the image it asks for is refused, it is held up for another
  reason, it is being deleted and held by a finalizer), the Deployment it has
  is of an earlier spec, and is removed when it names an image that is not
  allowed. Every other mistake in a monitor leaves the collector that runs
  alone, because what runs is harmless; here it is what the list is there to
  keep out. A Deployment that was just written is not judged again by what
  the API server stored: an admission policy that rewrites images, to a
  mirror say, would have the operator remove and recreate it without end.
  Pods are not judged either, for the same reason, so a pod of an earlier
  rollout that is stuck runs on until the rollout completes.
- **Resources.** `spec.resources` as it is, see
  [crd-reference.md](crd-reference.md#specresources).

## A ConfigMap for each configuration

The rendered configuration is hashed (SHA-256), and the ConfigMap that holds
it is named after the hash: `pgpilot-<monitor>-config-<first ten characters>`.
The pod template mounts that ConfigMap by name and carries the whole hash as
the annotation `pgpilot.io/config-hash`; the monitor has it as
`status.configHash`. A changed configuration is therefore another ConfigMap
and another pod template, and the Deployment replaces the pod.

A ConfigMap is never changed in place. That is the point of the names:

- pgwatch reads its files again every two minutes, and the pod of the
  previous template runs until its successor is available: for good, when
  the successor cannot start. With one ConfigMap for both, that pod was
  handed a configuration written for its successor: a `conn_str` that names
  certificate files only the new pod mounts, a `metrics.yaml` that is no
  longer there while its own arguments still point at it. Now each pod
  reads what it was started with for as long as it runs, and "what you asked
  for is not rolled out yet" never means "what runs is half of each".
- The ConfigMaps are immutable (`immutable: true`): the API server refuses
  an edit of their content, so what a name stands for cannot change under
  the pod that reads it, whoever tries.
- The ConfigMaps of earlier configurations are removed when nothing mounts
  them any more: at the first look that finds the monitor ready, that is,
  the pod of the current template is available and no other is left. A
  `ConfigMapRemoved` event says so. Until then they stay, however many
  changes a rollout that is stuck goes through, and also while the monitor
  is not ready for another reason; all of them are owned by the monitor and
  go with it.
- A change therefore needs room for a second ConfigMap until its rollout is
  complete, as it needs room for a second pod. Where a ResourceQuota on
  `configmaps` has none, the new one cannot be created, the monitor reports
  `ApplyFailed` with the API server's `exceeded quota`, and the collector
  that runs is left as it is.
- The one ConfigMap of earlier releases, `pgpilot-<monitor>-config`, is what
  the pod of such a release mounts. An upgraded operator leaves it as it is
  and removes it the same way, after the rollout.
- Only ConfigMaps that the monitor controls and that carry one of these
  names are removed. To see them:
  `kubectl get configmap -l pgpilot.io/monitor=<monitor>`. The current one
  is the one whose name ends in the first ten characters of
  `status.configHash`, which is also the one the Deployment's pod template
  mounts.

## Credentials and what the operator reads

What follows is how credentials reach the pod. What permission to write a
monitor amounts to, and what the operator's own role is worth, is in
[security.md](security.md).

A monitor's credentials are either inline or in a Secret of the same namespace.
For a Secret the operator only checks that it exists and has both keys, and
points the pod's `PGUSER` / `PGPASSWORD` at it; the values never pass through
the operator. Inline credentials it copies into a Secret of its own making,
`pgpilot-<monitor>-credentials`, owned by the monitor, so that the pod can
read them the same way and its template holds no password.

- That generated Secret is the only one the operator writes (`create`,
  `patch`, `delete`). The role cannot tie those verbs to a name: it allows
  them for every Secret of the cluster, and whoever got hold of the
  operator's ServiceAccount token could overwrite or delete any of them, or
  have a token made for any ServiceAccount. The operator's code is what
  keeps to the one Secret, by never writing to a Secret that the monitor
  does not control. One that already carries the name is left alone and
  reported as `NameConflict`.
- The generated Secret is removed when the monitor no longer has inline
  credentials and no pod reads it any more, that is, once the pod of the new
  template is available. It cannot be named as the monitor's own
  `credentialsSecret` (`GeneratedSecretReferenced`).
- Otherwise the operator may `get` a Secret by name and nothing else: no list, no watch,
  and Secrets are never cached.
- Started with `--inline-credentials=false` (`credentials.inline=false` in the
  chart, which also takes `create`, `patch` and `delete` out of the role) the
  operator writes no Secret at all. A monitor with inline credentials then
  reports `InlineCredentialsDisabled`, and a Secret generated earlier is left
  to go with its monitor. See
  [security.md](security.md#an-operator-that-writes-no-secrets).
- Because nothing watches Secrets, the one a monitor references is read again
  periodically (five minutes by default). A token derived from the Secret
  object's identity and version - not from its values - is set as the
  `pgpilot.io/credentials-version` annotation on the pod template, so a changed
  Secret replaces the pod just like a changed config does.
- ConfigMaps, Deployments, Services, Pods and ServiceMonitors are cached only
  when they carry `app.kubernetes.io/managed-by: pgpilot-operator`, which every
  generated object does. The operator's memory use therefore follows the number
  of monitors, not the size of the cluster.

## Certificates

`spec.database.tls` and `spec.sinks.grpc.tls` name Secrets with certificates:
the authority the database server is checked against, a client certificate
for the database, the authority the gRPC receiver is checked against. pgwatch
takes all three as files, so each Secret is a volume of the pod, read-only,
under a directory of its own:

| Secret | Mounted at | Passed to pgwatch as |
|--------|------------|----------------------|
| `database.tls.caSecretRef` | `/etc/pgwatch-tls/database-ca/ca.crt` | `sslrootcert` in `conn_str` |
| `database.tls.clientCertSecretRef` | `/etc/pgwatch-tls/database-client-cert/tls.crt`, `tls.key` | `sslcert`, `sslkey` in `conn_str` |
| `sinks.grpc.tls.caSecretRef` | `/etc/pgwatch-tls/grpc-ca/ca.crt` | `?sslrootca=` on the address of `--sink` |

- The files have fixed names, whatever the keys in the Secrets are called,
  and only the keys that are named are mounted: a Secret with more in it
  hands the pod nothing else. The files are readable by everyone in the
  container (mode `0444`): the files of a Secret volume belong to root, the
  collector runs as UID 65534, and the pod has no `fsGroup` that would hand
  them to it. There is one container and one process in the pod.
- Before it builds the pod the operator reads each Secret (`get`, by name,
  like a credentials Secret) and checks that the keys are there and hold what
  pgwatch can load: PEM certificates for an authority; for a client
  certificate a pair that belongs together, the key without a passphrase and
  as the first PEM block. That is a copy of what pgwatch does with the
  files, and a copy can be wrong in both directions, so the collector tests
  put every case to both, the operator's check and a real pgwatch, and fail
  where the two disagree. A kubelet would refuse a missing Secret or key by
  not starting the pod; nothing would refuse the rest before the collector
  fails over it. What is wrong is the monitor's `SecretNotFound`,
  `SecretKeyMissing` or `InvalidCertificate`, under the
  `CredentialsAvailable` condition, and nothing is changed for a collector
  that already runs. The messages are the operator's own: the errors of the
  libraries name the kinds of PEM blocks they found, and whoever may write a
  monitor can point it at any key of any Secret in the namespace.
- The kubelet updates the files of a Secret volume in a running pod, and
  pgwatch does not read them again. The identity and version of every mounted
  Secret is therefore folded into `pgpilot.io/credentials-version`, with that
  of the credentials Secret, and the Secrets are read again on the same
  five-minute schedule: a renewed certificate replaces the pod. A monitor
  with inline credentials, which is otherwise not looked at periodically, is
  once it mounts a certificate.
- Whether TLS is used at all is `sslmode`, and the API server refuses a
  monitor whose `sslmode` would leave a named certificate unused: an
  authority with anything below `require`, where pgwatch checks no server, a
  client certificate with `disable`. The default `sslmode` is `disable`, and
  a monitor that named an authority and was left on it would look protected
  and send its password in the clear.
- The operator does not check dates or chains. A certificate that has
  expired, or an authority that did not sign the server's certificate, shows
  in the collector's log and as `pgwatch_instance_up 0`.
- The paths are part of `conn_str`, and so of the ConfigMap. A pod reads the
  ConfigMap of its own configuration and no other (see [A ConfigMap for each
  configuration](#a-configmap-for-each-configuration)), so the pod of a
  template without certificates is never handed paths it does not have,
  however long the rollout that adds them takes.

## Metric merge order

When a PgpilotMonitor references a preset, libraries, and inline custom metrics:

1. **Libraries** — resolved in the order listed in `spec.metrics.fromLibraries`
2. **Inline custom** — from `spec.metrics.custom` (later wins on name collision)

The selected **preset** is then combined with the above depending on what's
present:

- **Preset only** (no custom): `preset_metrics: <name>` is set in
  sources.yaml; pgwatch resolves it from the registry inside its image
- **Custom only** (no preset): `custom_metrics: {...}` is set
- **Both preset + custom**: the operator expands the preset's metric list
  into `custom_metrics` (on a name collision an interval the definition
  names overrides the preset's; a definition without one keeps the
  preset's) and **does not** set `preset_metrics`. pgwatch's
  preset-resolution code would otherwise silently overwrite
  `custom_metrics`, losing the user's definitions.

## PgpilotMetricLibrary

A namespace-scoped CR containing reusable metric definitions. It has its own controller that validates the library and sets a `Valid` condition. When a library changes, the PgpilotMonitor controller re-enqueues all monitors in the same namespace that reference it.

## ServiceMonitor detection

At startup, the operator checks (via discovery API) whether the `monitoring.coreos.com/v1` CRD exists, and logs the answer. If yes, it creates a `ServiceMonitor` for each `PgpilotMonitor` whose Prometheus sink is on, selecting the pgwatch Service. If the CRD is absent, no ServiceMonitor is created and no error is reported. If the question cannot be answered, the operator exits and is restarted.

Should the CRD be removed while the operator runs, monitors keep being reconciled; each reports it in its `ServiceMonitorApplied` condition.

`spec.serviceMonitor` sets the scrape interval and timeout and the labels of the ServiceMonitor, and turns it off for a monitor that is scraped another way. A timeout longer than the interval is refused by the API server and, for a default timeout above a short interval, shortened by the operator: Prometheus would refuse the whole ServiceMonitor for it.

## Deletion

A PgpilotMonitor carries no finalizer. Everything generated for it lives in its namespace and is owned by it, so the Kubernetes garbage collector removes it when the monitor is deleted, whether the operator is running or not. Releases before 1.1 put `pgpilot.io/finalizer` on every monitor; the operator takes it off again when it starts. The one exception is a monitor from such a release that breaks a validation rule added since, on Kubernetes 1.28 and 1.29: the API server refuses every write to it, this one included, until its spec is corrected.

## Names

The generated objects are called `pgpilot-<monitor>` (Deployment, Service, ServiceMonitor), `pgpilot-<monitor>-config-<hash>` (ConfigMap) and `pgpilot-<monitor>-credentials` (the Secret of inline credentials). Before the operator writes one it looks whether the name is taken: in its cache, and at the API server for what the cache does not hold. An object that is there and not controlled by the monitor is not written to and not deleted; the monitor reports `NameConflict` instead. Looking and writing are two requests, so this protects what exists, not an object created under the name in the instant between them.
