# Upgrading from v1.0.x

The release after v1.0.1 changes more than a patch release does: it moves
the collectors to pgwatch 6.2.0, replaces every collector pod once, tightens
what the API accepts, and changes what the operator's role may do. This page
is the order to do things in. Each step names the section of
[CHANGELOG.md](../CHANGELOG.md) that has the details.

Nothing here is needed for a fresh install.

## From v1.1.0 to v1.2.0

None of the steps below is needed: they are for an operator of v1.0.x.
v1.2.0 adds fields and changes nothing a monitor of v1.1.0 has.

- Upgrade the CRDs and the operator together, with Helm or with the
  manifests as described further down. A monitor can use the new fields
  (`spec.additionalDatabases`, `spec.rollout`, `spec.connections`) once the
  CRDs are those of v1.2.0.
- No collector pod is replaced. The operator writes the status of every
  monitor once, to add `status.databases`.
- Going back to v1.1.0: its operator does not know the new fields. It
  renders a monitor that has them without them, so the additional databases
  of that monitor are no longer collected, a limit of sessions is no longer
  passed, and its collector pod is replaced; nothing reports it. A rollout
  strategy that was set stays on the Deployment. See
  [several-databases.md](several-databases.md#going-back).

## Before the upgrade

Run these against the cluster while the old operator is still running. Each
finds objects that the new release treats differently. What a step tells you
to correct now is accepted by the old release as well; where the correction
needs a field that only the new CRDs have, the step says so.

### 1. Objects the new validation rules refuse

The CRDs of this release refuse some metric definitions and monitors that
earlier releases stored. On Kubernetes 1.28 and 1.29 such an object can no
longer be edited or deleted until it is corrected; on every version the
operator stops updating a monitor that uses such a definition
(`InvalidMetric`). The command under "Validation" in the changelog prints
them:

```bash
kubectl get pgpilotmonitors,pgpilotmetriclibraries -A -o json | jq -r '...'
```

(copy it from the changelog, section "Validation", "Upgrade notes"). The
usual findings are a `"*"` key in `sqls` and a monitor with no enabled sink.
The command does not look at `interval`: a value below `1s`, which earlier
releases accepted and collected every 60 seconds, is refused as well. A
monitor that left out `sinks.prometheus` gets the Prometheus sink by default
once the CRD is updated: add `prometheus: {enabled: false}` to keep a
gRPC-only monitor as it is.

### 2. Monitors with a name the operator cannot use

A name longer than 55 characters leaves no room for the names of what the
operator generates, and a name with a dot is no name for a Service. Such a
monitor keeps its pod and gets nothing new (`InvalidName`); create it again
under a name of at most 55 characters without a dot, and delete the old one:

```bash
kubectl get pgpilotmonitors -A --no-headers \
  -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name |
  awk 'length($2) > 55 || $2 ~ /\./'
```

Changelog: "Status that says what is running".

### 3. The new collector image

Every collector moves to `cybertecpostgresql/pgwatch:6.2.0`. Where the
cluster cannot pull it from Docker Hub, mirror it first: until the new pod
can start, the old one keeps collecting and the monitor reports
`ImagePullBackOff`.

To keep one monitor on 5.1.0 on purpose, annotate it before the upgrade
(otherwise a tag `5.1.0` that an earlier operator wrote into the spec is
removed):

```bash
kubectl annotate pgpilotmonitor <name> -n <namespace> pgpilot.io/keep-image-tag=true
```

Changelog: "pgwatch 6.2.0".

### 4. Dashboards and alerts

- pgwatch 6 renames series. `pgwatch_settings_<setting>` becomes
  `pgwatch_settings_num_value{name="<setting>"}`,
  `pgwatch_recommendations_duplicate_count` becomes
  `pgwatch_recommendations_affected_count`, and the session counts of
  `pgwatch_backends_*` are lower by the collector's own former sessions. The
  table is in the changelog under "pgwatch 6.2.0".
- The condition `DatabaseReachable` is now `CredentialsAvailable`. It never
  said whether the database could be reached.
- `Ready` is `False` for the length of every rollout, the one of this
  upgrade included, while the previous pod keeps collecting. Give alerts on
  it a hold time of a few minutes.
- Scraped by pod or Service annotations, every series gains the label
  `namespace` and is a new series to Prometheus: graphs go on, an alert that
  is pending starts its `for:` again. A `namespace` key in
  `spec.database.customTags` is replaced by the monitor's namespace: move
  the value to another key. `pgwatch_instance_up` of a collector that
  cannot log in still comes with `dbname` alone.

### 5. Things set on the generated objects by hand

- A ServiceAccount put on a collector's Deployment by hand or by a policy is
  replaced by `default` when the collector is rolled. The field that names
  it, `spec.serviceAccountName`, comes with the new CRDs: the old ones drop
  it. Note now which monitors need it, and set it as the first thing after
  the upgrade (see "After the upgrade"); until then the new pod runs as
  `default`.
- On OpenShift, collectors of a namespace where `nonroot-v2` was granted to
  make them start now run as a user of the namespace's range. To keep them
  as they were, set `collector.runAsUser` to `65534` in the upgrade
  (`--collector-run-as-user=65534` for an operator installed from the
  manifests). Changelog: "Where the collector pod runs, and as whom".
- The ConfigMap `pgpilot-<monitor>-config` goes away after the rollout; each
  configuration has a ConfigMap named after its hash. Find it with
  `kubectl get configmap -l pgpilot.io/monitor=<name>`.
- A ResourceQuota on `configmaps` needs room for one more for each monitor
  while its change rolls out.

### 6. Monitors with a gRPC sink and a `tls.caSecretRef`

The field was accepted and ignored; now the collector uses TLS with it. A
receiver that does not speak TLS makes the new collector exit, and the old
one goes on. The command that finds such monitors is in the changelog under
"TLS certificates".

### 7. Inline credentials written with a doubled `$`

This step is for an operator installed from the manifests. The CRDs in the
chart of v1.0.1 have no `spec.database.username` and `password`: a Helm
release of it has no monitor with inline credentials, and the command below
prints nothing.

A username or password in `spec.database` that was written with doubled `$`
to make an earlier release log in (`a$$$$b` for the password `a$$b`) arrives
as written from now on. Set it to the real value in the same change as the
upgrade. The monitor is `Ready` either way: a failed login shows only in
the log of the pod, as `pgwatch_instance_up` 0 and as every other series of
the database missing. Monitors to look at:

```bash
kubectl get pgpilotmonitors -A -o json | jq -r '.items[]
  | select(((.spec.database.username // "") + (.spec.database.password // "")) | contains("$$"))
  | "\(.metadata.namespace)/\(.metadata.name)"'
```

Changelog: "Inline credentials".

## The upgrade

Upgrade the CRDs, the operator's role and the operator image together. An
operator of this release under the old role cannot write the Secret of a
monitor with inline credentials; an older operator under the new role
cannot list Secrets and stops reconciling.

The new role lets the operator create, patch and delete Secrets, for the
one it generates from inline credentials. Where no monitor has any, as in
a release of the chart of v1.0.1, the operator can be installed without
those verbs: `credentials.inline=false` in the chart.
[security.md](security.md#an-operator-that-writes-no-secrets)
has the command that finds the monitors with inline credentials, and what
to do with them first.

### With Helm

Helm carries the values of the release into the upgrade. Look at them first:

```bash
helm get values pgpilot-operator --namespace pgpilot-system
```

Three of them matter here:

- **`image.tag`.** The chart of v1.0.1 names the image `1.0.1`, which was
  published as `v1.0.1`, so a release of it has `image.tag` set by hand.
  Carried into the upgrade it keeps the old operator, under the new role
  and the new CRDs. Helm reports success and the pod stays ready, but that
  operator has stopped reconciling: its log repeats `secrets is forbidden`,
  and a changed monitor is not acted on. The commands below take it out.
- **`installCRDs`**, see below.
- **`healthProbe.bindAddress`** is now `healthProbe.port`. A stored `:8081`
  is ignored. For another address add the port to the upgrade
  (`--set healthProbe.port=9090` for `:9090`); an address that is more than
  a port has to be emptied as well (`--set healthProbe.bindAddress=""`).
  The chart refuses to render until then.

The commands use `--reset-then-reuse-values` (Helm 3.14 or newer): the
defaults of the new chart, your stored values on top, and what the command
sets on top of those. The other ways lose something. Without a values flag
Helm keeps the stored values only while the command sets none, and drops
them all as soon as it sets one; with `--reuse-values` a value that is set
to `null` comes back. With an older Helm give the upgrade your values file
again (`-f`), without `image.tag` in it.

Then see who looks after the CRDs. The chart of v1.0.1 could be installed
two ways, and they upgrade differently:

```bash
kubectl get crd pgpilotmonitors.pgpilot.io \
  -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}'
```

**It prints the name of the release**: the CRDs are objects of the release
(it was installed with `--skip-crds`). The upgrade brings them up to date
together with the role and the operator:

```bash
helm upgrade pgpilot-operator oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator \
  --version <chart version> --namespace pgpilot-system \
  --reset-then-reuse-values --set image.tag=null
```

**It prints nothing**: the CRDs came from the `crds/` directory of the old
chart (the release was installed with `installCRDs=false`). Helm never
touches those again, and the stored `installCRDs=false` keeps them out of
the upgrade: the command above succeeds and leaves the old CRDs in place.
Either hand the CRDs to the release (Helm 3.17 or newer; without
`--take-ownership` the upgrade stops with `invalid ownership metadata`):

```bash
helm upgrade pgpilot-operator oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator \
  --version <chart version> --namespace pgpilot-system \
  --reset-then-reuse-values --set image.tag=null \
  --set installCRDs=true --take-ownership
```

or go on managing them yourself: apply the CRDs of the new chart, then
upgrade as in the first case. The CRDs are in
`charts/pgpilot-operator/files/crds/` of a checkout, and in
`pgpilot-operator/files/crds/` of a chart fetched with `helm pull --untar`:

```bash
kubectl apply --server-side --force-conflicts -f charts/pgpilot-operator/files/crds/
helm upgrade pgpilot-operator oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator \
  --version <chart version> --namespace pgpilot-system \
  --reset-then-reuse-values --set image.tag=null
```

From this release on the CRDs carry `helm.sh/resource-policy: keep`:
`helm uninstall` leaves them, and with them every monitor.

### With the manifests

```bash
kubectl apply -f install.yaml
```

with the `install.yaml` of the release, which holds the CRDs, the role and
the operator, or `make deploy IMG=...` from a checkout. An operator that
runs without leader election has to be restarted once more afterwards: its
old pod puts back the finalizer the new one takes off.

## What happens when the new operator starts

The new operator first waits for the lease of the old one. For about half a
minute after its pod is up the monitors look as before: `Ready`, with the
finalizer, the tag `5.1.0` and the old pod. Then:

- **Every collector pod is replaced once**, the new one started before the
  old one is stopped. A monitor that cannot be rolled out for a reason of
  its own keeps the pod it has and says why. A collector is replaced a
  second time where the CRDs come later than the operator (its first new
  pod is still one of pgwatch 5.1.0), and where a monitor is given its
  ServiceAccount back after the upgrade.
- The finalizer `pgpilot.io/finalizer` is taken off every monitor; monitors
  no longer wait for the operator to be deleted.
- The image tag `5.1.0` that earlier releases wrote into the spec of the
  monitors they reconciled is removed where nobody else set it. The log
  names the monitors whose tag is left alone and why.
- Inline passwords move out of the collectors' pod templates into Secrets
  the operator generates (`pgpilot-<monitor>-credentials`). The ReplicaSets
  of earlier revisions, which still hold the password, are removed once the
  new pod is available. A password that was readable there should be
  considered seen.
- The operator logs JSON at info level.

## After the upgrade

```bash
# The operator runs the image of this release ...
kubectl get deployments -A -l app.kubernetes.io/name=pgpilot-operator \
  -o custom-columns='NAMESPACE:.metadata.namespace,IMAGE:.spec.template.spec.containers[0].image'
# ... against the CRDs of this release: this prints 0.
kubectl get crd pgpilotmonitors.pgpilot.io -o yaml | grep -c 'default: 5.1.0'

# Every monitor Ready, on the new image.
kubectl get pgpilotmonitors -A -o wide
kubectl get pods -A -l app.kubernetes.io/name=pgpilot-monitor \
  -o custom-columns='NS:.metadata.namespace,POD:.metadata.name,IMAGE:.spec.containers[0].image'

# Monitors that kept a tag of their own.
kubectl get pgpilotmonitors -A \
  -o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name,REPOSITORY:.spec.image.repository,TAG:.spec.image.tag'

# No monitor still carries the finalizer.
kubectl get pgpilotmonitors -A \
  -o jsonpath='{range .items[?(@.metadata.finalizers)]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}'
```

Where the second command prints 1, the CRDs of the earlier release are still
installed. The monitors are `Ready`, but they keep the tag `5.1.0`, and
their collectors stay on pgwatch 5.1.0. For about three minutes after its
start the operator logs the error
`the installed PgpilotMonitor CRD still defaults spec.image.tag` and tries
again, and the monitors keep their finalizer for that long; then it gives up
on the tag and takes the finalizer off. Apply the CRDs as under
"With Helm"; the operator looks at the tag again only when it starts, so
restart it if the CRDs came later than those minutes.

Now give the monitors that need one their ServiceAccount back (step 5):

```bash
kubectl patch pgpilotmonitor <name> -n <namespace> --type=merge \
  -p '{"spec":{"serviceAccountName":"<account>"}}'
```

A monitor that is not `Ready` says why in its `Ready` condition;
[troubleshooting.md](troubleshooting.md) has a table of the reasons, and a
section for each that needs more than a line.
`hack/integration-test.sh` checks an installed operator end to end, with a
database of its own, in two namespaces it creates and removes.

Then decide who may write monitors: the operator runs what a monitor asks
for with its own permissions. [security.md](security.md) says what the roles
of this release hand out, and how to limit the images a monitor may name
(`collector.allowedImageRepositories`).

## Rolling back

`helm rollback` takes the role and the image back together. It is not a way
back to where you were: the earlier operator does not know what this release
added, and it has the problems this release fixed. **Keep the manifests of
your monitors before you do.** After a rollback

- the earlier operator puts its finalizer back on every monitor it
  reconciles, and it does that by writing the whole object. What it does not
  know is gone from the stored monitor after that write:
  `spec.database.tls`, `spec.scheduling`, `spec.serviceAccountName`,
  `spec.env`, `spec.serviceMonitor`, `spec.image.pullSecrets`. Going forward
  again, those monitors have to be applied again,
- every collector that the upgrade replaced is replaced again, by one of
  pgwatch 5.1.0,
- it writes `pgpilot-<monitor>-config` again and leaves the hash-named
  ConfigMaps and the generated credentials Secrets behind; they belong to
  the monitor and go with it,
- an inline password is back in the pod template of the collector, where
  the CRDs stay at the new version (0 below). Where the rollback takes the
  CRDs back (2 below), a monitor with inline credentials loses them: the
  CRDs of that chart have no such fields. It reports `NoCredentials` and
  keeps the collector it has, and its password is left in
  `pgpilot-<monitor>-credentials` alone.

What becomes of the CRDs depends on the revision you go back to. This
counts the CRDs it holds:

```bash
helm get manifest pgpilot-operator --namespace pgpilot-system --revision <revision> |
  grep -c 'kind: CustomResourceDefinition'
```

- **2**: the CRDs were objects of that revision (the first case of the Helm
  upgrade above), and the rollback takes **the CRDs back as well**. The API
  server then drops the new fields of every stored monitor, and the old CRD
  writes the tag `5.1.0` into every spec again. That old chart does not
  mark its CRDs to be kept: a `helm uninstall` of the rolled-back release
  removes the operator and deletes the CRDs. The metric libraries go at
  once. The monitors carry the finalizer again, and no operator is left to
  take it off: they stay in `Terminating` with their collectors running,
  an uninstall that waits (`--wait`) runs into its timeout, and nothing
  brings them back. Save
  them while they are listed (`kubectl get pgpilotmonitors -A -o yaml`);
  taking the finalizer off lets the deletion finish:

  ```bash
  kubectl patch pgpilotmonitor <name> -n <namespace> --type=merge \
    -p '{"metadata":{"finalizers":null}}'
  ```
- **0**: they were managed outside the release, or handed to it during the
  upgrade (`--take-ownership`), and stay at the new version. CRDs that were
  handed to the release still carry its name and are kept on an uninstall,
  although the revision that is deployed now does not hold them: to go
  forward again, use the `--take-ownership` command again.
