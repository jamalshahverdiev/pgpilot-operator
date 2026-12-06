# Security and trust model

What permission to write a `PgpilotMonitor` amounts to, what a collector
exposes, and what the operator itself may do. Read this before you hand the
right to create monitors to someone who may not create Deployments or read
Secrets in the same namespace.

## Who has to trust whom

pgpilot-operator turns a `PgpilotMonitor` into a Deployment that runs pgwatch
with credentials from a Secret. The operator does that with its own
permissions, not with those of whoever wrote the monitor. Whatever a monitor
can ask for, its author gets, whether or not their own RBAC would allow it.

Every namespaced object the operator reads or writes for a monitor is in the
monitor's namespace: its Secrets, its ConfigMaps, its metric libraries, and
the objects generated for it. The operator keeps objects apart by namespace;
it keeps nothing apart between the people who share one.

The pod is scheduled with those of every namespace, though: a
`priorityClassName` can preempt pods of other namespaces, a required
`podAntiAffinity` term with a `namespaceSelector` can keep pods of other
namespaces off the nodes the collector runs on, and a pod label can make the
collector a peer that a NetworkPolicy of another namespace lets in. Limit the
first two with a ResourceQuota (the `PriorityClass` and
`CrossNamespacePodAffinity` scopes) or an admission policy.

**Grant `create`, `update` and `patch` on `pgpilotmonitors` to those you would
let create Deployments and read Secrets in that namespace, and to nobody
else.** The roles that come with the operator, bound to nobody, are that
powerful where they grant write access:

| Install | Write monitors and libraries | Read them |
|---------|------------------------------|-----------|
| Helm (`rbac.helperRoles.create`), where `<full name>` is the name of the release if that contains `pgpilot-operator`, and `<release name>-pgpilot-operator` otherwise | `<full name>-edit` | `<full name>-view` |
| kustomize, each as `pgpilot-operator-<name>` | `pgpilotmonitor-editor-role`, `pgpilotmonitor-admin-role`, `pgpilotmetriclibrary-editor-role`, `pgpilotmetriclibrary-admin-role` | `pgpilotmonitor-viewer-role`, `pgpilotmetriclibrary-viewer-role` |

The chart can add its two roles to the built-in roles of Kubernetes.
`rbac.helperRoles.aggregateToEdit` lets everyone who is `admin` or `edit` in
a namespace write monitors there. Those roles can already create Deployments
and read Secrets; what they gain is what the operator does for a monitor and
they may not do themselves, which is, where prometheus-operator is
installed, a ServiceMonitor with labels of their choosing (see
[below](#what-a-collector-exposes)). `aggregateToView` lets
everyone with `view` read monitors, and `view` is the role that cannot read
Secrets: leave it off where monitors hold a password (see
[below](#who-can-read-what-a-monitor-holds)). Both are off by default.

## What the author of a monitor can do

| What | Through | Limits |
|------|---------|--------|
| Read any key of any Secret in the namespace | `spec.database.credentialsSecret` (`name`, `usernameKey`, `passwordKey`): the values become the user name and the password of the connection and are sent to the host the monitor names, which can be a server of the author's that asks for the password in the clear. `spec.database.tls.caSecretRef`, `spec.database.tls.clientCertSecretRef` and `spec.sinks.grpc.tls.caSecretRef` mount keys into the pod. `spec.env[].valueFrom.secretKeyRef` puts a key into the environment | The operator reports nothing a Secret holds in a status or an event. That does not help against an author who also chooses where the collector connects, or what it runs |
| Run a container of their choosing | `spec.image.repository`, `spec.image.tag` | `collector.allowedImageRepositories` in the chart limits the repositories of the image a monitor names; without it any image runs. It judges the Deployment the operator writes, not what admission adds to the pod: where an injector is installed, an annotation of `spec.podMetadata` can add a container with an image of its own. The pgwatch container is non-root, has a read-only root filesystem, no privilege escalation and no capabilities, and the pod as the operator renders it passes the `restricted` Pod Security Standard. Annotations can take it out of that: `container.apparmor.security.beta.kubernetes.io/pgwatch: unconfined` asks for the container to run without AppArmor, which `baseline` forbids. Enforce Pod Security on the namespace rather than rely on the operator for it, and an image policy at admission if an injector is installed |
| Run it as any ServiceAccount of the namespace | `spec.serviceAccountName` | The kubelet mounts no token. An identity that a cloud provider binds to the account (EKS and Azure workload identity, GKE) reaches the pod all the same |
| Run it on any node, at any priority | `spec.scheduling` | What the scheduler, the quotas and the cluster's admission policies enforce. Tolerations and a node selector can put the pod on nodes kept for something else; see above for what reaches other namespaces |
| Give the pod and the Service labels and annotations | `spec.podMetadata`, `spec.serviceMetadata`, `spec.serviceMonitor.labels` | Keys under `pgpilot.io/` and the operator's own labels cannot be set. A label can make the pod a backend of someone else's Service or bring it under a NetworkPolicy that selects by label; an annotation can trigger an injector (a service mesh, a secrets agent); where a controller that acts on Service annotations is installed, an annotation of `spec.serviceMetadata` can make it publish the Service beyond the cluster |
| Pull with any registry credentials of the namespace | `spec.image.pullSecrets` | |
| Run SQL in the database as the monitoring role, and publish what it returns | `spec.metrics.custom`, and through `spec.metrics.fromLibraries` | What that role may do, and nothing less: the operator checks that a statement is there, not what it says. pgwatch runs it as it is, in no read-only transaction, so it can write wherever the role may, and it can hold several statements. What it returns is published: numbers as samples and every `tag_` column as a label on `/metrics`, every column to a gRPC receiver. Give the role `pg_monitor` and nothing more, and a `CONNECTION LIMIT`. A `statement_timeout` set on the role is a default that the SQL can change for itself; a monitor can carry thousands of statements at an interval of one second |
| Run that SQL, and the built-in metrics, in every database of the server the role may connect to | `spec.additionalDatabases`: more databases of the host of `spec.database`, read as the same role with the same credentials | What the role may connect to. Nothing an author could not do with one monitor for each database and the same Secret; it is one object instead of several. Revoke `CONNECT` from the role where it has no business |
| Make the collector connect to any host and port | `spec.database.host`, `spec.database.port`, `spec.sinks.grpc.endpoint` | An egress NetworkPolicy that names its destinations, see [below](#what-a-collector-exposes) |
| Set environment variables of pgwatch | `spec.env` | `PGUSER`, `PGPASSWORD`, `PW_SOURCES`, `PW_METRICS`, `PW_SINK` and `PW_WEBDISABLE` are refused |

What an author cannot do through a monitor: use a Secret, a ConfigMap or a
metric library of another namespace; take over an object that already has
the name of a generated one (`NameConflict`); change what the operator sets
in the security context (non-root, read-only root filesystem, no privilege
escalation, no capabilities, the runtime's seccomp profile); mount a
ServiceAccount token.

### Who can read what a monitor holds

- **Inline credentials are in the object.** `spec.database.password` is
  readable by everyone who may `get` the monitor, the roles for reading
  monitors included, and is stored in etcd as it is. The
  pod does not show it: it reads the password from a Secret the operator
  generates. Use `credentialsSecret` outside of development.
- **A password for the gRPC receiver is in the object and in the pod.**
  pgwatch takes the receiver's credentials from the address
  (`user:password@host:port` in `spec.sinks.grpc.endpoint`), and the address
  is an argument of the container: readable in the monitor, the Deployment
  and the pod, by the built-in `view` role as well. There is no field that
  takes them from a Secret.
- **The SQL of a monitor is in a ConfigMap.** Its own metrics and those of
  its libraries are readable by whoever can read ConfigMaps in the
  namespace. Credentials are not in it.

## Metric libraries

A `PgpilotMetricLibrary` holds SQL that runs in the database of every monitor
of its namespace that lists it under `fromLibraries`, as that monitor's
monitoring role: in the database of `spec.database` where `spec.metrics`
lists it, and in each additional database that lists it. A change of the library reaches those databases without
anyone touching the monitors: the operator renders the configuration again
and replaces every collector that lists it. A metric of a library takes the
place of the preset's metric of the same name.

Deleting a library does not stop its SQL: the monitors report
`LibraryResolveFailed` and their collectors keep the last configuration. To
stop a statement, change the library, or take the library out of
`fromLibraries`.

Permission to write a library is permission to run SQL in those databases
and to publish what it returns on their `/metrics`. The roles for writing
monitors [above](#who-has-to-trust-whom) grant it.

## What a collector exposes

With the Prometheus sink the collector serves `/metrics` over plain HTTP on
port 9187 (`spec.sinks.prometheus.port`), without authentication, through a
ClusterIP Service. Any pod that can reach the Service can read it, from any
namespace, unless a NetworkPolicy says otherwise. A monitor with
`spec.additionalDatabases` serves all its databases there: whoever may read
the endpoint reads what every one of them exports. What it reads depends on
the metrics:

- `stat_statements`, in the presets `standard`, `exhaustive`,
  `exhaustive_no_python`, `full`, `rds`, `aurora`, `azure`, `gce`, `aiven`
  and `debug`, exports the text of the statements `pg_stat_statements`
  recorded as the label `query`. Statement texts can contain literal values;
- `replication`, in the same presets except `standard`, exports the user
  name, the application name and the client address of each replica;
- the table, index and function metrics, in the same presets as
  `stat_statements`, export the names of schemas, tables, indexes and
  functions. The `reco_` metrics of `recommendations`, `full`, `aiven` and
  `debug` export the names of the objects they have advice on, and `debug`
  also the users and tables of lock waits and the roles and objects of
  privilege changes;
- a metric of `spec.metrics.custom` or of a library exports whatever its SQL
  returns: numbers as samples, every `tag_` column as a label.

A gRPC receiver gets every column of a metric, not only the labels.

Whoever writes a monitor or a library also writes into the Prometheus that
scrapes it. The SQL decides the names of the series
(`pgwatch_<metric>_<column>`), how many there are, and their labels: a
`tag_dbname` or `tag_namespace` column replaces the `dbname` and `namespace`
labels pgwatch sets. With the generated ServiceMonitor the `namespace` label
stays that of the target and the column's value goes to
`exported_namespace`; `dbname` can still be another monitor's. A scrape
configuration of your own has to put the target's namespace on the series,
or a monitor can publish under another namespace's name. Neither pgwatch nor
the operator limits the number of series: set a sample limit in the
Prometheus that scrapes collectors of people you do not trust with it.

### The network

Limit who can reach the port, and what the collector can reach. A
NetworkPolicy for both is in
[`config/samples/networkpolicy_example.yaml`](../config/samples/networkpolicy_example.yaml):
ingress to the metrics port from the namespace of your Prometheus only, and
egress to the database, to the cluster's DNS and, with the gRPC sink, to the
receiver. The operator generates no NetworkPolicy.

The egress half is what keeps a monitor from being used to reach other
services, and from sending the credentials it names to a server of its
author's: the collector connects to whatever `spec.database.host` and the
gRPC endpoint name. An egress rule has to name its destination for that. One
that names a port alone lets the collector reach any server on that port.

The connection to the database is unencrypted with `sslmode: disable`, the
default, and can be with `allow` (the collector tries without TLS first) and
`prefer` (it falls back to plaintext when TLS is refused or fails).
`require` encrypts and checks nothing of the server, unless
`spec.database.tls.caSecretRef` is set: then it checks as `verify-ca` does.
`verify-ca` checks that the certificate is signed by that authority, or by
any public one when no Secret is named, and not whose it is; only
`verify-full` also checks that it is for `spec.database.host`. The
connection to a gRPC receiver is plaintext unless
`spec.sinks.grpc.tls.caSecretRef` is set; a password in the endpoint is sent
with every call, in the clear on a plaintext connection. See
[crd-reference.md](crd-reference.md#specdatabasetls).

## What the operator may do

The operator runs with the ClusterRole of
[`config/rbac/role.yaml`](../config/rbac/role.yaml), and a Role for leader
election in its own namespace. Where its own metrics are served over HTTPS,
the default, a second ClusterRole lets it ask the API server who is scraping
them (TokenReviews and SubjectAccessReviews). In every namespace it may:

- read and change PgpilotMonitors, inline credentials included, and read
  PgpilotMetricLibraries;
- read, create, change and delete ConfigMaps, Deployments, Services and,
  where the API exists, ServiceMonitors. Kubernetes cannot limit these verbs
  to the objects the operator made; the operator's code does, by never
  writing to an object that a monitor does not control;
- `get`, `create`, `patch` and `delete` Secrets, but not `list` or `watch`
  them. It reads the Secret a monitor names, to check that the keys are
  there and, for certificates, that they hold one; it does not copy, log or
  report the values. It writes one kind of Secret: the one it generates for
  a monitor with inline credentials, and none where it is installed without
  those three verbs ([below](#an-operator-that-writes-no-secrets));
- read Pods, to report why a collector is not running;
- record Events.

A token of the operator's ServiceAccount is therefore worth every Secret
whose name its holder can learn, and the Pods, Deployments and monitors it
can list name most of them; the power to replace or delete those Secrets;
and the power to run or change workloads in every namespace, under any
ServiceAccount of that namespace. In practice that is the cluster. Treat the
operator's namespace like `kube-system`: who can create pods there, or read
its ServiceAccount token, has the operator's rights.

The operator never connects to a database or to a receiver, and a collector
never talks to the Kubernetes API.

### An operator that writes no Secrets

`create`, `patch` and `delete` on Secrets are there for one thing: the
Secret the operator generates for a monitor that carries its username and
password in its own spec. Where no monitor is to do that, the operator can
be installed without them:

- Helm: `credentials.inline=false`.
- kustomize: the `[NO-INLINE-CREDENTIALS]` patches of
  [`config/default/kustomization.yaml`](../config/default/kustomization.yaml).

Either leaves `get` on Secrets in the operator's ClusterRole and nothing
more, and starts the operator with `--inline-credentials=false`. The
operator then creates, changes and deletes no Secret. A monitor with inline
credentials reports `InlineCredentialsDisabled` and is not rolled out; a
collector it had before keeps running, with the Secret that was generated
for it then.

Move such monitors to a Secret of their own (`spec.database.credentialsSecret`)
before you turn inline credentials off: while the operator still may, it
removes the generated Secret once the new pod is available. The role
changes a moment before the operator pod is replaced; a monitor that still
has inline credentials then can report `ApplyFailed` first, from the
operator that is on its way out. The monitors to move:

```bash
kubectl get pgpilotmonitors -A -o json | jq -r '.items[]
  | select(.spec.database.password != null)
  | "\(.metadata.namespace)/\(.metadata.name)"'
```

A generated Secret that is still there afterwards stays until its monitor
is deleted, or until you delete it. They are called
`pgpilot-<monitor>-credentials`:

```bash
kubectl get secrets -A -l app.kubernetes.io/managed-by=pgpilot-operator
```

That lists every generated Secret, the ones in use included. One is yours
to delete when its monitor no longer has inline credentials, which is when
the first command does not print it, and is `Ready` with its new pod. The
Secret of a monitor that still has them is what its collector reads: the
pod does not start again without it, and this operator does not write it
again.

What this takes from a token of the operator's ServiceAccount is the power
to overwrite and delete Secrets, and to have a token made for a
ServiceAccount by creating a Secret for it. What it leaves is the rest of
the list above: the token still reads every Secret whose name its holder
can learn, and still runs workloads in every namespace.

Further reading: [architecture.md](architecture.md#credentials-and-what-the-operator-reads)
for how credentials reach the pod, and
[troubleshooting.md](troubleshooting.md#imagenotallowed) for the list of
allowed image repositories.
