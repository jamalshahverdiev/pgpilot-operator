# pgpilot-operator - Development Guide

What a contributor, or a coding agent, has to know before changing this
repository: where things are, what is generated, what has to be kept in step
by hand, and how a change is checked.

pgpilot-operator turns a `PgpilotMonitor` into one pgwatch collector: a
ConfigMap with pgwatch's configuration, a Deployment, a Service and, where the
cluster has prometheus-operator, a ServiceMonitor. A `PgpilotMetricLibrary`
holds metric definitions for the monitors of its namespace. There are no
webhooks: what the API refuses, it refuses by the validation rules of the CRDs.

## Layout

```
cmd/main.go                        flags, manager setup (cmd/main_test.go)
api/v1/*_types.go                  the two CRDs: fields, validation markers, CEL rules
api/v1/zz_generated.deepcopy.go    generated (make generate)
internal/builder/                  renders the objects of a monitor; no cluster access
internal/builder/pgwatchdata/      pgwatch's metric registry of one release, embedded
internal/controller/               reconcilers, status, migrations for objects of older releases
config/crd/bases/                  generated CRDs (make manifests)
config/rbac/role.yaml              generated from the +kubebuilder:rbac markers
config/default, config/manager,    kustomize install (make deploy, make build-installer)
  config/certmanager, config/prometheus
config/samples/                    examples; they name no namespace
charts/pgpilot-operator/           the Helm chart, written by hand
charts/pgpilot-operator/files/crds copy of config/crd/bases (make manifests keeps it)
docs/                              user documentation
examples/grafana/                  starter dashboard
hack/testdb, hack/monitoring       a test rig for developers: databases, Prometheus and Grafana
hack/integration-test.sh           smoke test of an installed operator (make test-integration)
hack/release.sh                    writes and checks the version of a release (make release-prepare, release-check)
hack/dockerhub-description.sh      writes docs/dockerhub.md to the page of the repository on Docker Hub
.github/workflows/                 checks for pull requests and main; release.yml publishes for a pushed tag,
                                   dockerhub-description.yml writes the Docker Hub page when started by hand
test/build                         tests of the Makefile, the workflows, the docs and the scripts
test/chart                         tests of the Helm chart (render with helm)
test/collector                     the generated configuration against a real pgwatch and PostgreSQL
test/e2e                           the operator in a Kind cluster, installed by kustomize and by Helm
```

## Never edit by hand

- `config/crd/bases/*.yaml`, `config/rbac/role.yaml` - `make manifests`
- `charts/pgpilot-operator/files/crds/*.yaml` - `make manifests` copies them
  (`make sync-chart-crds`)
- `api/v1/zz_generated.deepcopy.go` - `make generate`
- `internal/builder/pgwatchdata/*` - `make update-pgwatch-registry`
- `PROJECT` - written by the kubebuilder CLI

Do not delete `// +kubebuilder:scaffold:*` comments, and keep the commented
`[WEBHOOK]` / `[CERTMANAGER]` sections of `config/default/kustomization.yaml`:
the kubebuilder CLI looks for them.

`dist/` is build output (`make build-installer`) and is not committed.

## Kept in step by hand

The tests named here fail when one side is forgotten.

| When you change | Also change | Held together by |
|-----------------|-------------|------------------|
| a `+kubebuilder:rbac` marker | `charts/pgpilot-operator/templates/rbac.yaml`, and "What the operator may do" in `docs/security.md` | `TestChartRBAC_MatchesGeneratedRole`, `TestSecurityDoc_SaysWhatTheOperatorRoleGrants` |
| a field of a CRD | `docs/crd-reference.md`; `docs/security.md` if it names a Secret | `TestCRDReference_NamesEveryField`, `TestSecurityDoc_NamesEveryFieldThatReadsASecret` |
| a reason of the `Ready` condition (`internal/controller/monitor_status.go`) | its row in the table of reasons of `docs/troubleshooting.md` | `TestReadyReasonsAreDocumented` |
| a flag of the operator (`cmd/main.go`) | a value of the chart and the list of the chart's own flags in `templates/deployment.yaml`, or the list of free flags in the test | `TestChart_KnowsEveryFlagOfTheOperator` |
| a value of the chart | read it in the template so that it may be missing (`dig`, `default`); add it to the cases of the upgrade test; `docs/` where it is named | `TestRender_ValuesOfThePublishedReleaseRenderAsTheDefaults`, `TestDocs_NameValuesTheChartHas` |
| the manifests under `test/e2e/testdata` | nothing: the e2e suite and `hack/integration-test.sh` both apply them | `TestIntegrationScript_IsTheCheckOfTheE2ESuite` |
| the pgwatch release | see below | builder and collector tests |
| the version of the operator or of the chart | never by hand: `make release-prepare` writes it into every place (`docs/releasing.md`) | `TestVersions_ImageTagIsConsistent`, `TestRelease_TheTreeIsConsistentWithItsChangelog` |
| a workflow | the checking workflows share rules (pinned actions, read-only token, time limits); `release.yml` and `dockerhub-description.yml` have their own | `TestWorkflows_AreLeastPrivilegeAndBounded`, `TestReleaseWorkflow_PublishesOnlyWhatWasChecked`, `TestDockerHubDescription_IsWrittenByTheReleaseAndOnRequest` |
| what the builder renders for a monitor | `internal/controller/testdata/monitors-<release>/*.rendered.yaml`, only where the change is meant (`UPDATE_PINNED_RENDERING=1`), and the upgrade notes of the changelog | the envtest spec "Monitors stored by the release before" |
| how the version of the credentials on the pod template is made | nothing: it replaces every collector | `TestCredentialsVersion_IsWhatItWas` |
| the install command or the first monitor of `README.md` | `docs/dockerhub.md`, the page of the repository on Docker Hub, which repeats them | `TestDockerHubOverview_RepeatsTheReadme` |

## After a change

```bash
make manifests generate   # after editing api/v1/*_types.go or a kubebuilder marker
make lint-fix             # formatting and lint (line length 120)
make test                 # unit tests, the envtest suite, chart and build tests (about 4 minutes)
```

Depending on what changed:

```bash
make helm-validate        # the chart rendered with its toggles, validated against the API schemas
make test-collector       # needs docker: real pgwatch and PostgreSQL, COLLECTOR_TEST_POSTGRES=postgres:18
                          # COLLECTOR_TEST_LONG=1 also waits the ten minutes pgwatch keeps a stale value
make test-e2e             # needs docker, kind and helm: creates a Kind cluster of its own and deletes it
```

`make test-e2e` uses a kubeconfig of its own (`bin/e2e-kubeconfig`) and never
reads or changes yours. `make install`, `make deploy` and
`make test-integration` work on the current kubectl context: use them on a
cluster that is meant for it.

## Rules of the code

- **Validation is in the CRD.** Field markers and CEL rules
  (`+kubebuilder:validation:XValidation`) in `api/v1`. A rule has a cost
  budget and the CRD a size limit (`TestChartCRDs_FitAClientSideApply`);
  a rule on an existing field has to hold for objects that are stored
  already, or their owners cannot change them any more. What the CRD cannot
  express is checked again in Go (`internal/builder/metric_validation.go`)
  and reported in the status.
- **`internal/builder` renders, `internal/controller` applies.** The builder
  takes a monitor and returns objects; it reads nothing from the cluster.
  The controller applies them with server-side apply (field manager
  `pgpilot-operator`), and never writes to an object a monitor does not
  control (`NameConflict`).
- **One writer of the status.** `sync()` returns an outcome, `finish()`
  writes the conditions and records an event when the reason changes. Every
  `Ready` reason is a constant with a row in the table of reasons of
  `docs/troubleshooting.md`.
- **Secrets.** The operator reads a Secret by name, never lists or watches
  Secrets, and keeps nothing of one in a status, an event or a log line.
- **The cache is limited** to objects that carry the operator's labels; do
  not read other objects through the cached client.
- **Migrations** for objects that older releases left behind
  (`finalizer_release.go`, `image_migration.go`) run at start and are tested
  against stored objects of that release
  (`internal/controller/testdata/crds-v1.0.2`).
- **A stored monitor is rendered as before.** What the last release
  generated for a set of monitors is kept in
  `internal/controller/testdata/monitors-<release>`, next to the CRDs of
  that release, and the spec "Monitors stored by the release before" holds
  the tree to it. A change of the builder that changes one of those files
  replaces the collector of every such monitor at the upgrade. Where that is
  meant, write the files again (`UPDATE_PINNED_RENDERING=1 make test`), read
  their diff, and say in the changelog what an upgrade does. Two things
  cannot be accepted that way, because there is no file to write again: a
  default that changes how a stored monitor or library reads (do not add
  one; the image tag of v1.0.x took a migration to undo), and a rule that
  refuses a manifest the last release took.

## Tests

Ginkgo and Gomega for the envtest suite (`internal/controller/suite_test.go`
starts a real API server; there is no kubelet and no garbage collector),
plain `testing` elsewhere. A spec creates what it needs with `createForSpec`
in a namespace of its own, so that nothing is left for the manager of the
suite to reconcile. A change of behaviour comes with a test that fails
without it; a test of a document or a script reads the real file.

## A new pgwatch release

1. `make update-pgwatch-registry PGWATCH_VERSION=x.y.z` replaces
   `internal/builder/pgwatchdata/` (registry, licence, version, checksums).
2. Set `PgwatchVersion` in `internal/builder/pgwatch_builtin.go`. No other
   code names the version (the CRDs have no default for `spec.image.tag`),
   but the docs and the tests do.
3. `make test`: it lists every line of `docs/` that still names the old
   release (`TestPgwatch_NothingPinsAnotherRelease`), the builder tests list
   the presets by name and compare the preset tables of the docs with the
   registry, and the image the tests of `internal/builder` and
   `internal/controller` expect has to be changed with the version.
4. `make test-collector` for PostgreSQL 14, 18 and 19 (CI runs all three).
5. Read what changed for users between the two releases (series, presets,
   defaults) and write it into `CHANGELOG.md`, `docs/observability.md` and
   `docs/crd-reference.md`.
6. For monitors of several databases: a built-in metric that is gone or
   renamed is `InvalidMetric` for every monitor that lists it for an
   additional database, which the upgrade notes have to say. The table of
   metrics in `docs/several-databases.md` names metrics and their intervals;
   `perDatabaseInstanceLevel` and what the registry stores under one name
   are held by tests of `internal/builder`. `make test-collector` also
   counts the sessions of a collector and what a limit of one does: the
   numbers of `docs/crd-reference.md` under `spec.connections` are those of
   the release they were counted with.

The registry is redistributed under pgwatch's BSD-3-Clause licence, which is
in `internal/builder/pgwatchdata/LICENSE`.

## Changes and releases

Every change that a user can notice gets an entry under `## Unreleased` in
`CHANGELOG.md`, with an "Upgrade notes" part where an upgrade needs
attention. A release turns that section into the section of a version; the
steps, and what publishes the image and the chart, are in
`docs/releasing.md`. Tagging and publishing are the maintainer's to do.

## Scaffolding

The project was created with kubebuilder (layout `go.kubebuilder.io/v4`,
single group). A new kind is scaffolded with the CLI, not by copying files:

```bash
kubebuilder create api --group pgpilot --version v1 --kind <Kind>
```

## Samples

```bash
kubectl create namespace team-users
kubectl create secret generic users-db-monitor-creds -n team-users \
  --from-literal=username=pgwatch --from-literal=password='...'
kubectl apply -k config/samples -n team-users
```

## References

- Kubebuilder book: https://book.kubebuilder.io
- API conventions: https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md
- controller-runtime: https://github.com/kubernetes-sigs/controller-runtime
- pgwatch: https://github.com/cybertec-postgresql/pgwatch
