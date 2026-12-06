# pgpilot-operator

Kubernetes operator for declarative PostgreSQL monitoring via [pgwatch](https://github.com/cybertec-postgresql/pgwatch).

**pgpilot-operator** wraps pgwatch v6 in a Kubernetes-native operator so you can monitor any PostgreSQL database — including managed services like AWS RDS, Aurora, Cloud SQL, and Supabase — using CRDs, GitOps workflows, and standard Kubernetes tooling.

## Key Features

- **One CRD, one pgwatch pod** — each `PgpilotMonitor` creates a pgwatch collector of its own. The objects a monitor uses are those of its own namespace; writing one is as much as creating Deployments and reading Secrets there, see [security.md](docs/security.md).
- **Reusable metric libraries** — `PgpilotMetricLibrary` lets teams share custom SQL metrics across monitors.
- **Prometheus / vmagent ready** — Prometheus sink enabled by default. Custom labels and annotations on pods and services for annotation-based discovery.
- **Optional ServiceMonitor** — auto-generated when prometheus-operator CRD is detected; interval, labels and an off switch per monitor.
- **TLS with your own certificates** — a certificate authority and a client certificate for the database, an authority for the gRPC receiver, each from a Secret. Checked before a pod is made; a renewed certificate (cert-manager) replaces the collector on its own.
- **GitOps-first** — pgwatch runs in read-only file mode. The operator is the single source of truth.
- **Hardened** — non-root, read-only root filesystem, drop all capabilities. The operator reads a Secret only by name (no list, no watch) and keeps only its own objects in memory. The one Secret it writes is the one it generates for a monitor with inline credentials; for that its ClusterRole allows `create`, `patch` and `delete` on Secrets, which Kubernetes cannot limit to a name (see [architecture.md](docs/architecture.md#credentials-and-what-the-operator-reads)); `credentials.inline=false` in the chart installs it without them, for clusters where every monitor names a Secret of its own.

## Quickstart

### Prerequisites

- Kubernetes >= 1.28
- Helm >= 3.x
- A PostgreSQL database to monitor, version 14 or newer (the oldest release pgwatch's built-in metrics cover)
- A Secret with connection credentials

### Install via Helm

```bash
helm install pgpilot-operator oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator \
  --version 0.3.0 \
  --namespace pgpilot-system --create-namespace
```

### Create a namespace and a Secret

The monitor, its Secret and the collector the operator runs for it live in
one namespace:

```bash
kubectl create namespace my-team

kubectl create secret generic my-db-creds \
  --namespace my-team \
  --from-literal=username=pgwatch \
  --from-literal=password=changeme
```

### Create a PgpilotMonitor

```yaml
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: my-db
  namespace: my-team
spec:
  database:
    host: my-db.example.com
    port: 5432
    database: myapp
    sslmode: require
    credentialsSecret:
      name: my-db-creds
  metrics:
    preset: exhaustive_no_python
  sinks:
    prometheus:
      enabled: true
  podMetadata:
    annotations:
      prometheus.io/scrape: "true"
      prometheus.io/port: "9187"
```

```bash
kubectl apply -f monitor.yaml
```

Within seconds, the operator creates a pgwatch pod that starts collecting metrics.

### Verify

```bash
kubectl get pgpilotmonitors -n my-team
kubectl get pods -n my-team -l pgpilot.io/monitor=my-db
```

## Documentation

- [Quickstart](docs/quickstart.md) — step-by-step with local PostgreSQL
- [CRD Reference](docs/crd-reference.md) — every field of both CRDs
- [Architecture](docs/architecture.md) — how the operator produces pgwatch pods
- [Several databases in one monitor](docs/several-databases.md) — one collector for the databases of a server: what to collect where, connections, moving over
- [Observability](docs/observability.md) — Prometheus, vmagent, ServiceMonitor, Grafana dashboard
- [Security and trust model](docs/security.md) — what permission to write a monitor amounts to, what a collector exposes
- [Troubleshooting](docs/troubleshooting.md)
- [Upgrading from v1.0.x](docs/upgrading.md) — what to check before, and what the new operator does when it starts
- [Releasing](docs/releasing.md) — for maintainers

## Example Grafana dashboard

A starter dashboard for the metrics pgwatch produces is available at
[`examples/grafana/pgpilot-overview.json`](examples/grafana/pgpilot-overview.json).
Import it into your own Grafana, or use
[`hack/monitoring/setup.sh`](hack/monitoring/README.md) to spin up a
local Prometheus + Grafana stack for development and see it in action.

## CRDs

| Kind | Short Name | Description |
|------|-----------|-------------|
| `PgpilotMonitor` | `pm` | Declares a PostgreSQL database to monitor. Creates a pgwatch pod. |
| `PgpilotMetricLibrary` | `pml` | Reusable set of custom SQL metric definitions. |

## License

Apache License 2.0. See [LICENSE](LICENSE) for details.

The operator embeds the metric definitions of pgwatch
(`internal/builder/pgwatchdata/metrics.yaml`), which are distributed under the
BSD 3-Clause License, Copyright (c) 2022 CYBERTEC PostgreSQL International GmbH.
See [internal/builder/pgwatchdata/LICENSE](internal/builder/pgwatchdata/LICENSE);
both licences are also in the operator image under `/licenses`.
