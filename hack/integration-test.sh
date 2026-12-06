#!/usr/bin/env bash
# Smoke test of a running pgpilot-operator, against the cluster kubectl points
# at: a monitor of a real PostgreSQL, up to the measurements at its Service.
#
# It is the check of the e2e suite (test/e2e/monitor_test.go, `make test-e2e`),
# for an operator that is already installed, by Helm or by kustomize:
#
#   1. a PostgreSQL with the test database of hack/testdb starts in the
#      cluster,
#   2. a PgpilotMonitor of it becomes Ready,
#   3. its Service serves what pgwatch measures: the preset, and a metric of a
#      PgpilotMetricLibrary,
#   4. a metric added to the library arrives without the monitor being
#      touched,
#   5. deleting the monitor leaves nothing of it behind.
#
# It creates the namespaces e2e-database and e2e-monitors and deletes them
# when it ends, and refuses to start where one of them exists: it deletes
# what it created, and nothing else. It works on the context kubectl has when
# it starts, and stays on it if the current context changes meanwhile. The
# collector pulls its image and the database pulls postgres:16-alpine; the
# first run on a cluster takes a few minutes.
#
# Usage: hack/integration-test.sh            (or: make test-integration)
#        KEEP=1 hack/integration-test.sh     leave the namespaces for a look
#
#   OPERATOR_SELECTOR   the labels of the operator's Deployment, where an
#                       install renamed them (nameOverride of the chart)
#   SERIES_TIMEOUT, LIBRARY_TIMEOUT, GONE_TIMEOUT
#                       seconds to wait for the first measurements (180), for
#                       a changed library to arrive (300) and for the objects
#                       of a deleted monitor to go (180)
set -euo pipefail

cd "$(dirname "$0")/.."

DATABASE_NS=e2e-database
MONITOR_NS=e2e-monitors
MONITOR=orders
COLLECTOR="pgpilot-${MONITOR}"
MANIFESTS=test/e2e/testdata
OPERATOR_SELECTOR="${OPERATOR_SELECTOR:-control-plane=controller-manager,app.kubernetes.io/name=pgpilot-operator}"
SERIES_TIMEOUT="${SERIES_TIMEOUT:-180}"
LIBRARY_TIMEOUT="${LIBRARY_TIMEOUT:-300}"
GONE_TIMEOUT="${GONE_TIMEOUT:-180}"

# The namespaces this run created: the only ones it deletes.
CREATED=()

if [ -t 1 ]; then
  GREEN='\033[0;32m'; RED='\033[0;31m'; YELLOW='\033[1;33m'; NC='\033[0m'
else
  GREEN=''; RED=''; YELLOW=''; NC=''
fi
PASS=0; FAIL=0
ok()   { echo -e "${GREEN}[PASS]${NC} $*"; PASS=$((PASS+1)); }
fail() { echo -e "${RED}[FAIL]${NC} $*"; FAIL=$((FAIL+1)); }
info() { echo -e "${YELLOW}[INFO]${NC} $*"; }
die()  { echo -e "${RED}[FAIL]${NC} $*" >&2; exit 1; }

# retry <seconds> <command...>: run the command every two seconds until it
# succeeds or the time is over.
retry() {
  local deadline=$((SECONDS + $1)); shift
  until "$@"; do
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 2
  done
}

# k is kubectl on the context the run started with.
k() { kubectl --context "$CONTEXT" "$@"; }

scrape() {
  k get --request-timeout=10s \
    --raw "/api/v1/namespaces/${MONITOR_NS}/services/${COLLECTOR}:9187/proxy/metrics" 2>/dev/null
}

# has_series <name> <minimum> [dbname]: the collector serves one series of
# that name for the monitor (or for the dbname given, that of an additional
# database), with its namespace, and a value of at least the minimum.
# A sample is `name{labels} value timestamp`: the value is what follows the
# labels, not the last field.
has_series() {
  scrape | awk -v name="$1" -v min="$2" -v db="dbname=\"${3:-$MONITOR}\"" -v ns="namespace=\"${MONITOR_NS}\"" '
    index($0, name "{") == 1 && index($0, db) && index($0, ns) {
      n++
      rest = $0
      sub(/^.*\} /, "", rest)
      split(rest, field, " ")
      if (field[1] + 0 >= min) good++
    }
    END { exit !(n == 1 && good == 1) }'
}

# What a monitor generates. A ServiceMonitor as well, where the cluster has
# that kind.
GENERATED_KINDS=deployment,replicaset,pod,service,configmap
generated() {
  k get "$GENERATED_KINDS" -n "$MONITOR_NS" -l app.kubernetes.io/name=pgpilot-monitor -o name
}

# Nothing is left only when the cluster says so: a call that fails is not an
# empty list.
nothing_generated() {
  local left
  left="$(generated 2>/dev/null)" || return 1
  [ -z "$left" ]
}

diagnostics() {
  [ "${#CREATED[@]}" -gt 0 ] || return 0
  info "The monitor:"
  k get pgpilotmonitor,pgpilotmetriclibrary -n "$MONITOR_NS" -o wide 2>&1 || true
  k get pgpilotmonitor "$MONITOR" -n "$MONITOR_NS" \
    -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}' 2>&1 || true
  info "What it generated:"
  k get deployment,pod,service,configmap -n "$MONITOR_NS" -o wide 2>&1 || true
  info "Events:"
  k get events -n "$MONITOR_NS" --sort-by=.lastTimestamp 2>&1 | tail -20 || true
  info "The collector log:"
  k logs "deployment/${COLLECTOR}" -n "$MONITOR_NS" --tail=40 2>&1 || true
  info "The database:"
  k get pod -n "$DATABASE_NS" -o wide 2>&1 || true
}

# ---------------------------------------------------------------------------
# 0. What is there
# ---------------------------------------------------------------------------
command -v kubectl >/dev/null 2>&1 || die "kubectl is not installed"
CONTEXT="$(kubectl config current-context 2>/dev/null)" || die "kubectl has no current context"
info "Cluster: ${CONTEXT}"

k get crd pgpilotmonitors.pgpilot.io pgpilotmetriclibraries.pgpilot.io >/dev/null 2>&1 ||
  die "the pgpilot.io CRDs are not installed in ${CONTEXT} (or cannot be read)"

replicas="$(k get deployment -A -l "$OPERATOR_SELECTOR" \
  -o jsonpath='{range .items[*]}{.status.availableReplicas}{"\n"}{end}')" ||
  die "cannot list Deployments in ${CONTEXT} to look for the operator"
if ! printf '%s\n' "$replicas" | grep -q '^[1-9]'; then
  die "no available Deployment with the labels ${OPERATOR_SELECTOR} in ${CONTEXT}: install the operator, or set OPERATOR_SELECTOR to the labels of yours"
fi

if k get crd servicemonitors.monitoring.coreos.com >/dev/null 2>&1; then
  GENERATED_KINDS="${GENERATED_KINDS},servicemonitors.monitoring.coreos.com"
fi

# "Not there" is an empty answer; a call that fails is not an answer.
for ns in "$DATABASE_NS" "$MONITOR_NS"; do
  existing="$(k get namespace "$ns" --ignore-not-found -o name)" ||
    die "cannot tell whether the namespace ${ns} exists in ${CONTEXT}"
  if [ -n "$existing" ]; then
    die "the namespace ${ns} exists: this test creates it and deletes it, and will not touch one that is there"
  fi
done

cleanup() {
  rc=$?
  if [ "$rc" -ne 0 ] || [ "$FAIL" -gt 0 ]; then
    diagnostics
  fi
  if [ "${#CREATED[@]}" -eq 0 ]; then
    :
  elif [ -n "${KEEP:-}" ]; then
    info "KEEP is set: the namespaces ${CREATED[*]} are left as they are"
  else
    info "Cleaning up..."
    k delete namespace "${CREATED[@]}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
  fi
  echo
  echo "Passed: ${PASS}, failed: ${FAIL}"
  [ "$rc" -eq 0 ] && [ "$FAIL" -eq 0 ] || exit 1
}
trap cleanup EXIT

# ---------------------------------------------------------------------------
# 1. A database
# ---------------------------------------------------------------------------
info "Starting PostgreSQL with the test database of hack/testdb..."
for ns in "$DATABASE_NS" "$MONITOR_NS"; do
  k create namespace "$ns" >/dev/null
  CREATED+=("$ns")
done
# The collector has to run where only restricted pods are admitted.
k label --overwrite namespace "$MONITOR_NS" pod-security.kubernetes.io/enforce=restricted >/dev/null
k create configmap testdb-init -n "$DATABASE_NS" \
  --from-file=primary.sql=hack/testdb/init/primary.sql >/dev/null
k apply -f "${MANIFESTS}/database.yaml" >/dev/null
if k rollout status deployment/postgres -n "$DATABASE_NS" --timeout=5m >/dev/null; then
  ok "PostgreSQL is ready"
else
  die "PostgreSQL did not become ready"
fi

# ---------------------------------------------------------------------------
# 2. A monitor of it becomes Ready
# ---------------------------------------------------------------------------
info "Creating the library, the Secret and the monitor..."
k apply -f "${MANIFESTS}/library.yaml" -f "${MANIFESTS}/monitor.yaml" >/dev/null
if k wait "pgpilotmonitor/${MONITOR}" -n "$MONITOR_NS" --for=condition=Ready --timeout=5m >/dev/null; then
  ok "the monitor is Ready"
else
  die "the monitor did not become Ready"
fi

pod="$(k get pgpilotmonitor "$MONITOR" -n "$MONITOR_NS" -o jsonpath='{.status.podName}')"
phase="$(k get pod "$pod" -n "$MONITOR_NS" -o jsonpath='{.status.phase}' 2>/dev/null || true)"
if [ -n "$pod" ] && [ "$phase" = "Running" ]; then
  ok "its collector pod ${pod} runs, in a namespace that admits restricted pods only"
else
  fail "the monitor names the pod '${pod}', which is '${phase}'"
fi

# ---------------------------------------------------------------------------
# 3. The measurements arrive at the Service
# ---------------------------------------------------------------------------
info "Waiting for the measurements at the Service..."
if retry "$SERIES_TIMEOUT" has_series pgwatch_instance_up 1; then
  ok "pgwatch_instance_up is 1: the collector reached the database"
else
  fail "no pgwatch_instance_up of 1 for dbname=${MONITOR}, namespace=${MONITOR_NS}"
  # What pgwatch serves for a database it could not connect to.
  served="$(scrape || true)"
  if grep -q "^pgwatch_instance_up{dbname=\"${MONITOR}\"} 0" <<< "$served"; then
    info "the collector runs and cannot connect or log in to the database: see its log below"
  fi
fi
# The test database starts with 100000 orders.
if retry "$SERIES_TIMEOUT" has_series pgwatch_e2e_orders_total 1000; then
  ok "the metric of the library is served: its SQL ran in the database"
else
  fail "no pgwatch_e2e_orders_total: the metric of the library is not collected"
fi
# The monitor lists a second database of the server, read by the same pod.
if retry "$SERIES_TIMEOUT" has_series pgwatch_instance_up 1 "${MONITOR}_maintenance" &&
  retry "$SERIES_TIMEOUT" has_series pgwatch_db_size_size_b 1 "${MONITOR}_maintenance"; then
  ok "the additional database is collected by the same collector, under dbname=${MONITOR}_maintenance"
else
  fail "no series for dbname=${MONITOR}_maintenance: the additional database of the monitor is not collected"
fi

# ---------------------------------------------------------------------------
# 4. A change of the library reaches the collector
# ---------------------------------------------------------------------------
info "Adding a metric to the library..."
k apply -f "${MANIFESTS}/library-with-users.yaml" >/dev/null
if retry "$LIBRARY_TIMEOUT" has_series pgwatch_e2e_users_total 1000; then
  ok "the new metric arrived without the monitor being touched"
else
  fail "no pgwatch_e2e_users_total: the changed library did not reach the collector"
fi

# ---------------------------------------------------------------------------
# 5. Nothing is left of a deleted monitor
# ---------------------------------------------------------------------------
info "Deleting the monitor..."
[ -n "$(generated 2>/dev/null || true)" ] ||
  fail "nothing carries the labels of a generated object: the check below would see nothing"
k delete pgpilotmonitor "$MONITOR" -n "$MONITOR_NS" --timeout=1m >/dev/null
if retry "$GONE_TIMEOUT" nothing_generated; then
  ok "everything the monitor generated is gone"
else
  fail "left behind: $(generated 2>&1 | tr '\n' ' ')"
fi
if k get secret orders-credentials -n "$MONITOR_NS" >/dev/null 2>&1; then
  ok "the credentials Secret, which is the user's, is still there"
else
  fail "the credentials Secret went with the monitor"
fi
