#!/usr/bin/env bash
# Start test PostgreSQL instances and deploy PgpilotMonitor CRs.
#
# Usage:
#   hack/testdb/setup.sh          # start DBs + deploy monitors
#   hack/testdb/setup.sh teardown # stop DBs + delete monitors
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
NS="pgpilot-test"
HOST_IP="${HOST_IP:-$(ip -4 addr show enp0s8 2>/dev/null | grep -oP 'inet \K[^/]+' || hostname -I | awk '{print $1}')}"

GREEN='\033[0;32m'; YELLOW='\033[1;33m'; RED='\033[0;31m'; NC='\033[0m'
info() { echo -e "${YELLOW}[INFO]${NC} $*"; }
ok()   { echo -e "${GREEN}[OK]${NC} $*"; }
die()  { echo -e "${RED}[FAIL]${NC} $*" >&2; exit 1; }

# What docker-compose.yaml needs is in .env next to it, which docker compose
# reads by itself: the password of the superuser, made up once for each rig
# (the databases keep the one they were initialised with), and the address
# the cluster reaches this machine by. The two have names of the rig's own
# there (TESTDB_...): docker compose takes a variable of the shell before
# one of .env, and POSTGRES_PASSWORD is a name other things export.
ENV_FILE="$SCRIPT_DIR/.env"
COMPOSE=(docker compose -f "$SCRIPT_DIR/docker-compose.yaml")

# ---------------------------------------------------------------------------
teardown() {
    info "Tearing down..."
    kubectl delete namespace "$NS" --ignore-not-found --wait=false 2>/dev/null || true
    # The compose file refuses to be read without its two values; for
    # taking things down any will do.
    TESTDB_POSTGRES_PASSWORD=unused TESTDB_HOST_IP=127.0.0.2 \
        "${COMPOSE[@]}" --profile stress down -v 2>/dev/null || true
    rm -f "$ENV_FILE"
    ok "Cleanup complete"
    exit 0
}

[[ "${1:-}" == "teardown" ]] && teardown

[[ -n "$HOST_IP" ]] || die "cannot tell the address of this machine: set HOST_IP to the one the cluster reaches it by"
case "$HOST_IP" in
    127.*) die "HOST_IP=${HOST_IP} is the loopback address: pods cannot reach the databases there. Set HOST_IP to the address the cluster reaches this machine by." ;;
esac

if [[ ! -f "$ENV_FILE" ]]; then
    # Databases of a rig from before this file existed were initialised
    # with another password, and keep it.
    # (Listed into a variable first: with pipefail, a grep that stops at
    # its first match can make the command before it count as failed.)
    volumes="$(docker volume ls -q)"
    if grep -qx 'testdb_pgdata-primary' <<< "$volumes"; then
        die "the databases of an earlier setup are still there, with another superuser password: run 'hack/testdb/setup.sh teardown' once, then again"
    fi
    password="$(head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9')"
    password="${password:0:24}"
    [[ "${#password}" -ge 16 ]] || die "could not make up a password"
    ( umask 077; printf 'TESTDB_POSTGRES_PASSWORD=%s\nTESTDB_HOST_IP=%s\n' "$password" "$HOST_IP" > "$ENV_FILE" )
    info "wrote ${ENV_FILE} with a superuser password of this rig's own"
else
    # The address can change between runs; the password must not.
    password="$(sed -n 's/^TESTDB_POSTGRES_PASSWORD=//p' "$ENV_FILE")"
    [[ -n "$password" ]] || die "${ENV_FILE} has no TESTDB_POSTGRES_PASSWORD: run 'hack/testdb/setup.sh teardown' and start again"
    ( umask 077; printf 'TESTDB_POSTGRES_PASSWORD=%s\nTESTDB_HOST_IP=%s\n' "$password" "$HOST_IP" > "$ENV_FILE" )
fi

# ---------------------------------------------------------------------------
# 1. Start PostgreSQL containers
# ---------------------------------------------------------------------------
info "Starting PostgreSQL containers..."
"${COMPOSE[@]}" up -d --wait
ok "PostgreSQL primary (:15432), secondary (:15433), tertiary (:15434) are ready"

# ---------------------------------------------------------------------------
# 2. Verify connectivity (retry — init scripts may still be running)
# ---------------------------------------------------------------------------
wait_for_psql() {
    local port="$1" db="$2" label="$3"
    for _ in $(seq 1 30); do
        if PGPASSWORD=pgwatch_secret psql -h 127.0.0.1 -p "$port" -U pgwatch -d "$db" \
            -c "SELECT 1;" -t -q >/dev/null 2>&1; then
            return 0
        fi
        sleep 2
    done
    echo "[ERROR] timeout waiting for ${label} at :${port}/${db}" >&2
    return 1
}

info "Verifying pgwatch user can connect..."
wait_for_psql 15432 app_primary "primary"
PGPASSWORD=pgwatch_secret psql -h 127.0.0.1 -p 15432 -U pgwatch -d app_primary -c "SELECT count(*) FROM users;" -t -q | tr -d ' '
ok "primary: pgwatch connected, users table has data"

wait_for_psql 15433 app_secondary "secondary"
PGPASSWORD=pgwatch_secret psql -h 127.0.0.1 -p 15433 -U pgwatch -d app_secondary -c "SELECT count(*) FROM payments;" -t -q | tr -d ' '
ok "secondary: pgwatch connected, payments table has data"

wait_for_psql 15434 app_tertiary "tertiary"
PGPASSWORD=pgwatch_secret psql -h 127.0.0.1 -p 15434 -U pgwatch -d app_tertiary -c "SELECT count(*) FROM events;" -t -q | tr -d ' '
ok "tertiary: pgwatch connected, events table has data"

# ---------------------------------------------------------------------------
# 3. Create Kubernetes resources
# ---------------------------------------------------------------------------
info "Host IP for Kubernetes access: ${HOST_IP}"

info "Creating namespace ${NS}..."
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -

info "Creating credentials Secret..."
kubectl create secret generic pgwatch-creds \
  --namespace "$NS" \
  --from-literal=username=pgwatch \
  --from-literal=password=pgwatch_secret \
  --dry-run=client -o yaml | kubectl apply -f -

info "Creating PgpilotMetricLibrary..."
cat <<EOF | kubectl apply -f -
apiVersion: pgpilot.io/v1
kind: PgpilotMetricLibrary
metadata:
  name: business-metrics
  namespace: ${NS}
spec:
  metrics:
    - name: active_users
      description: "Users seen within last 5 minutes"
      interval: 30s
      sqls:
        "14": |
          SELECT (extract(epoch from now())*1e9)::int8 AS epoch_ns,
                 count(*) AS active
          FROM users
          WHERE last_seen > now() - interval '5 min'
      gauges: ["*"]
    - name: stuck_orders
      description: "Orders stuck in pending for over 10 minutes"
      interval: 60s
      sqls:
        "14": |
          SELECT (extract(epoch from now())*1e9)::int8 AS epoch_ns,
                 count(*) AS stuck,
                 coalesce(max(extract(epoch from now() - created_at))::int, 0) AS max_age_sec
          FROM orders
          WHERE status = 'pending'
            AND created_at < now() - interval '10 min'
      gauges: ["*"]
EOF

info "Creating PgpilotMetricLibrary for tertiary (analytics)..."
cat <<EOF | kubectl apply -f -
apiVersion: pgpilot.io/v1
kind: PgpilotMetricLibrary
metadata:
  name: tertiary-metrics
  namespace: ${NS}
spec:
  metrics:
    - name: events_by_type
      description: "Event counts by type in the last 5 minutes"
      interval: 30s
      sqls:
        "14": |
          SELECT (extract(epoch from now())*1e9)::int8 AS epoch_ns,
                 event_type AS tag_event_type,
                 count(*) AS count
          FROM events
          WHERE occurred_at > now() - interval '5 min'
          GROUP BY event_type
      gauges: ["*"]
    - name: pending_reports
      description: "Reports stuck in pending/running over 5 minutes"
      interval: 60s
      sqls:
        "14": |
          SELECT (extract(epoch from now())*1e9)::int8 AS epoch_ns,
                 count(*) FILTER (WHERE status = 'pending') AS pending,
                 count(*) FILTER (WHERE status = 'running') AS running,
                 coalesce(max(extract(epoch from now() - computed_at))::int, 0) AS max_age_sec
          FROM reports
          WHERE status IN ('pending', 'running')
            AND computed_at < now() - interval '5 min'
      gauges: ["*"]
EOF

info "Creating PgpilotMonitor for primary DB..."
cat <<EOF | kubectl apply -f -
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: primary-db
  namespace: ${NS}
spec:
  database:
    host: "${HOST_IP}"
    port: 15432
    database: app_primary
    sslmode: disable
    credentialsSecret:
      name: pgwatch-creds
    customTags:
      env: test
      instance: primary
  metrics:
    # Production-like combination: pgwatch's exhaustive preset for all standard
    # monitoring + a library of shared business metrics + an inline custom one.
    # The exhaustive preset works here because the init SQL creates a stand-in for the
    # helper its cpu_load metric needs; against a database of your own use
    # exhaustive_no_python (see docs/observability.md, "Choosing a preset").
    # The operator merges our metrics with pgwatch's embedded built-in registry
    # so the preset resolves correctly alongside custom definitions.
    preset: exhaustive
    fromLibraries:
      - name: business-metrics
    custom:
      - name: primary_row_count
        description: "Total number of rows in users table"
        interval: 60s
        sqls:
          "14": |
            SELECT (extract(epoch from now())*1e9)::int8 AS epoch_ns,
                   count(*) AS rows
            FROM users
        gauges: ["*"]
  sinks:
    prometheus:
      enabled: true
      port: 9187
  podMetadata:
    labels:
      team: test
    annotations:
      prometheus.io/scrape: "true"
      prometheus.io/port: "9187"
      prometheus.io/path: "/metrics"
EOF

info "Creating PgpilotMonitor for secondary DB..."
cat <<EOF | kubectl apply -f -
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: secondary-db
  namespace: ${NS}
spec:
  database:
    host: "${HOST_IP}"
    port: 15433
    database: app_secondary
    sslmode: disable
    credentialsSecret:
      name: pgwatch-creds
    customTags:
      env: test
      instance: secondary
  metrics:
    preset: exhaustive
  sinks:
    prometheus:
      enabled: true
      port: 9187
  podMetadata:
    labels:
      team: test
    annotations:
      prometheus.io/scrape: "true"
      prometheus.io/port: "9187"
      prometheus.io/path: "/metrics"
EOF

info "Creating PgpilotMonitor for tertiary DB..."
cat <<EOF | kubectl apply -f -
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: tertiary-db
  namespace: ${NS}
spec:
  database:
    host: "${HOST_IP}"
    port: 15434
    database: app_tertiary
    sslmode: disable
    credentialsSecret:
      name: pgwatch-creds
    customTags:
      env: test
      instance: tertiary
  metrics:
    preset: exhaustive
    fromLibraries:
      - name: tertiary-metrics
    custom:
      - name: tertiary_tenant_count
        description: "Total active tenants (inline custom metric)"
        interval: 60s
        sqls:
          "14": |
            SELECT (extract(epoch from now())*1e9)::int8 AS epoch_ns,
                   count(*) AS tenants
            FROM tenants
        gauges: ["*"]
  sinks:
    prometheus:
      enabled: true
      port: 9187
  podMetadata:
    labels:
      team: test
    annotations:
      prometheus.io/scrape: "true"
      prometheus.io/port: "9187"
      prometheus.io/path: "/metrics"
EOF

# ---------------------------------------------------------------------------
# 4. Wait for monitors
# ---------------------------------------------------------------------------
# On the monitors, not on their Deployments: the monitors exist as soon as
# they are applied, the Deployments only once the operator has made them, and
# `kubectl wait` gives up at once on an object that is not there. The first
# run also pulls the pgwatch image.
info "Waiting for the monitors to be Ready..."
kubectl wait pgpilotmonitor/primary-db pgpilotmonitor/secondary-db pgpilotmonitor/tertiary-db \
  -n "$NS" --for=condition=Ready --timeout=5m

echo ""
ok "Test environment ready!"
echo ""
echo "  Namespace:     ${NS}"
echo "  Primary DB:    ${HOST_IP}:15432/app_primary"
echo "  Secondary DB:  ${HOST_IP}:15433/app_secondary"
echo "  Tertiary DB:   ${HOST_IP}:15434/app_tertiary"
echo ""
kubectl get pm -n "$NS"
echo ""
echo "Useful commands:"
echo "  kubectl logs -n ${NS} -l pgpilot.io/monitor=primary-db -f"
echo "  kubectl logs -n ${NS} -l pgpilot.io/monitor=secondary-db -f"
echo "  kubectl logs -n ${NS} -l pgpilot.io/monitor=tertiary-db -f"
echo "  kubectl port-forward -n ${NS} svc/pgpilot-primary-db 9187:9187"
echo "  curl -s http://localhost:9187/metrics | grep '^pgwatch_' | head"
echo ""
echo "  hack/testdb/setup.sh teardown   # to clean up"
