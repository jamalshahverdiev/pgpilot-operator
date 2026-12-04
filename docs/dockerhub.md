# pgpilot-operator

Kubernetes operator for declarative PostgreSQL monitoring with [pgwatch](https://github.com/cybertec-postgresql/pgwatch).

A `PgpilotMonitor` names a database. The operator runs one pgwatch collector
for it, in the namespace of the monitor, and keeps the collector's
configuration, its Service and, where prometheus-operator is installed, its
ServiceMonitor in line with the resource. A `PgpilotMetricLibrary` holds SQL
metrics of your own for the monitors of a namespace to share. Any PostgreSQL
from version 14 that the cluster can reach will do, managed services (RDS,
Aurora, Cloud SQL, ...) included.

Source, documentation, issues and release notes:
[github.com/jamalshahverdiev/pgpilot-operator](https://github.com/jamalshahverdiev/pgpilot-operator)

## What this repository holds

| What | Tags | For |
|------|------|-----|
| The operator image, for `linux/amd64` and `linux/arm64` | `vX.Y.Z`, the release | The chart and the install manifest run it |
| The Helm chart, as an OCI artifact | `X.Y.Z` without a `v`, the chart's own version | Helm installs it, see below |

Name a version: `latest` is not a release. The
[releases](https://github.com/jamalshahverdiev/pgpilot-operator/releases)
say which chart goes with which image and what changed. Tags that are not of
one of the two forms are development builds.

## Install

With Helm:

```bash
helm install pgpilot-operator oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator \
  --version 0.2.0 \
  --namespace pgpilot-system --create-namespace
```

Or with the manifest of a release, which holds the CRDs, the roles and the
operator:

```bash
kubectl apply -f https://github.com/jamalshahverdiev/pgpilot-operator/releases/latest/download/install.yaml
```

Kubernetes 1.28 or newer.

## A first monitor

The monitor, its Secret and the collector live in one namespace:

```bash
kubectl create namespace my-team

kubectl create secret generic my-db-creds \
  --namespace my-team \
  --from-literal=username=pgwatch \
  --from-literal=password=changeme
```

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
```

```bash
kubectl get pgpilotmonitors -n my-team
kubectl get pods -n my-team -l pgpilot.io/monitor=my-db
```

The collector serves what pgwatch measures on port 9187 of the Service
`pgpilot-my-db`, for Prometheus or vmagent to scrape.

## Documentation

- [Quickstart](https://github.com/jamalshahverdiev/pgpilot-operator/blob/main/docs/quickstart.md), with a local PostgreSQL
- [CRD reference](https://github.com/jamalshahverdiev/pgpilot-operator/blob/main/docs/crd-reference.md)
- [Observability](https://github.com/jamalshahverdiev/pgpilot-operator/blob/main/docs/observability.md): Prometheus, vmagent, ServiceMonitor, a Grafana dashboard
- [Security and trust model](https://github.com/jamalshahverdiev/pgpilot-operator/blob/main/docs/security.md): what permission to write a monitor amounts to, and what the operator itself may do
- [Troubleshooting](https://github.com/jamalshahverdiev/pgpilot-operator/blob/main/docs/troubleshooting.md)
- [Upgrading from v1.0.x](https://github.com/jamalshahverdiev/pgpilot-operator/blob/main/docs/upgrading.md): read it before moving an install of v1.0.x to a newer release

## License

Apache License 2.0. The operator embeds the metric definitions of pgwatch,
which are distributed under the BSD 3-Clause License, Copyright (c) 2022
CYBERTEC PostgreSQL International GmbH; both licences are in the image under
`/licenses`.
