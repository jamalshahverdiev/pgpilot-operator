#!/usr/bin/env bash
# Deploy kube-prometheus-stack into the `monitoring` namespace and import
# the pgpilot starter dashboard into Grafana.
#
# THIS IS A DEV-ONLY HELPER. kube-prometheus-stack is NOT part of
# pgpilot-operator. The operator exposes metrics via Prometheus/gRPC
# sinks and auto-generates a ServiceMonitor when prometheus-operator's
# CRDs are present. How the user scrapes those metrics is their choice.
#
# It works on the cluster of the current kubectl context, and only in a
# namespace it created itself: it marks the namespace `monitoring` with a
# label when it creates it, refuses to install into one without that label
# (a monitoring stack that was there before), and its teardown deletes
# nothing else.
#
# Usage:
#   hack/monitoring/setup.sh           # install + import dashboard
#   hack/monitoring/setup.sh teardown  # helm uninstall + delete namespace
#
#   OPERATOR_SELECTOR   the labels of the operator's Deployment, where an
#                       install renamed them (nameOverride of the chart)
#   IMPORT_DASHBOARD=0  install the stack and restart the operator only

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
NS="monitoring"
RELEASE="kube-prometheus-stack"
# The label that says the namespace is this script's own.
OWNED_LABEL="pgpilot.io/dev-monitoring"
OPERATOR_SELECTOR="${OPERATOR_SELECTOR:-control-plane=controller-manager,app.kubernetes.io/name=pgpilot-operator}"

GREEN='\033[0;32m'; YELLOW='\033[1;33m'; RED='\033[0;31m'; NC='\033[0m'
info() { echo -e "${YELLOW}[INFO]${NC} $*"; }
ok()   { echo -e "${GREEN}[OK]${NC} $*"; }
die()  { echo -e "${RED}[FAIL]${NC} $*" >&2; exit 1; }

CONTEXT="$(kubectl config current-context 2>/dev/null)" || die "kubectl has no current context"
# kubectl and helm on the context the run started with.
k() { kubectl --context "$CONTEXT" "$@"; }
h() { helm --kube-context "$CONTEXT" "$@"; }
info "cluster: ${CONTEXT}"

# namespace_state sets STATE to "absent", "owned" (created by this script) or
# "foreign" (there before it), and stops the script when the cluster cannot
# say. One read: the name of the namespace and the value of the label. (It
# sets a variable instead of printing, because a function that is called in
# $(...) cannot stop the script, and kubectl takes no label selector next to
# a name.)
namespace_state() {
    local found
    found="$(k get namespace "$NS" --ignore-not-found \
        -o "jsonpath={.metadata.name}{\" \"}{.metadata.labels.${OWNED_LABEL//./\\.}}")" ||
        die "cannot tell whether the namespace ${NS} exists in ${CONTEXT}"
    case "$found" in
        "")         STATE=absent ;;
        "$NS true") STATE=owned ;;
        *)          STATE=foreign ;;
    esac
}

teardown() {
    namespace_state
    case "$STATE" in
        absent)  ok "nothing to tear down: there is no namespace ${NS} in ${CONTEXT}" ;;
        foreign) die "the namespace ${NS} in ${CONTEXT} was not created by this script: it is left alone" ;;
        owned)
            info "uninstalling ${RELEASE} from ${NS}..."
            h uninstall "$RELEASE" -n "$NS" 2>/dev/null || true
            k delete namespace "$NS" --ignore-not-found --wait=false
            ok "teardown complete"
            ;;
        *) die "unexpected state of the namespace ${NS}: ${STATE}" ;;
    esac
    exit 0
}

[[ "${1:-}" == "teardown" ]] && teardown

namespace_state
case "$STATE" in
    foreign)
        die "the namespace ${NS} exists in ${CONTEXT} and was not created by this script: it would replace the monitoring stack that is there. Use another cluster." ;;
    absent)
        # With its label, in one request: a namespace that was created and
        # not yet marked would be nobody's.
        info "creating namespace ${NS}..."
        printf 'apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: "true"\n' \
            "$NS" "$OWNED_LABEL" | k create -f - >/dev/null
        ;;
    owned) info "the namespace ${NS} is this script's own, from an earlier run" ;;
    *) die "unexpected state of the namespace ${NS}: ${STATE}" ;;
esac

info "adding/updating helm repo prometheus-community..."
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts 2>/dev/null || true
helm repo update prometheus-community >/dev/null

info "installing ${RELEASE}... (can take several minutes on first run)"
h upgrade --install "$RELEASE" prometheus-community/kube-prometheus-stack \
    --namespace "$NS" \
    --set prometheus.prometheusSpec.serviceMonitorSelectorNilUsesHelmValues=false \
    --set 'prometheus.prometheusSpec.serviceMonitorNamespaceSelector=' \
    --set 'prometheus.prometheusSpec.serviceMonitorSelector=' \
    --set grafana.adminPassword=admin \
    --set alertmanager.enabled=false \
    --set prometheus.prometheusSpec.retention=2d \
    --wait --timeout 10m

ok "${RELEASE} installed"

# The operator looks for the ServiceMonitor kind once, when it starts. One
# that ran before the stack was installed has to start again, or it creates
# no ServiceMonitor and the dashboard stays empty. Found by its labels, which
# the Helm chart and the kustomize manifests share; their names differ.
info "restarting pgpilot-operator so that it finds the ServiceMonitor kind..."
operators="$(k get deployment -A -l "$OPERATOR_SELECTOR" \
    -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{.metadata.name}{"\n"}{end}')" ||
    die "cannot list Deployments in ${CONTEXT} to look for the operator"
if [[ -z "$operators" ]]; then
    die "no Deployment with the labels ${OPERATOR_SELECTOR} in ${CONTEXT}: install the operator (or set OPERATOR_SELECTOR to the labels of yours) and run this again. Until it has restarted it creates no ServiceMonitors."
fi
while read -r operator_ns operator_name; do
    k rollout restart "deployment/${operator_name}" -n "$operator_ns" >/dev/null
    k rollout status "deployment/${operator_name}" -n "$operator_ns" --timeout=3m >/dev/null ||
        die "the operator ${operator_ns}/${operator_name} did not come back after its restart"
    ok "restarted ${operator_ns}/${operator_name}"
done <<< "$operators"

if [[ "${IMPORT_DASHBOARD:-1}" == "0" ]]; then
    ok "IMPORT_DASHBOARD=0: the stack is installed, the dashboard is not imported"
    exit 0
fi

# kubectl itself, not the function k: $! then is the process that listens,
# and the trap below ends it.
info "starting temporary port-forward to Grafana for dashboard import..."
kubectl --context "$CONTEXT" port-forward -n "$NS" "svc/${RELEASE}-grafana" 13000:80 >/dev/null 2>&1 &
PF_PID=$!
trap 'kill $PF_PID 2>/dev/null || true' EXIT
sleep 5

info "importing starter dashboard..."
python3 - <<PYEOF
import json, urllib.request, base64
with open("${REPO_ROOT}/examples/grafana/pgpilot-overview.json") as f:
    dash = json.load(f)
def fix(o):
    if isinstance(o, dict):
        if o.get("uid") == "\${DS_PROMETHEUS}":
            o.update({"type": "prometheus", "uid": "prometheus"})
        for v in o.values(): fix(v)
    elif isinstance(o, list):
        for v in o: fix(v)
fix(dash)
req = urllib.request.Request(
    "http://localhost:13000/api/dashboards/db",
    data=json.dumps({"dashboard": dash, "overwrite": True, "folderId": 0}).encode(),
    headers={
        "Content-Type": "application/json",
        "Authorization": "Basic " + base64.b64encode(b"admin:admin").decode(),
    },
)
with urllib.request.urlopen(req) as resp:
    print("  dashboard:", json.load(resp).get("url", "(unknown)"))
PYEOF

ok "dashboard imported"
echo ""
echo "  Grafana:    http://localhost:13000  (admin/admin) — port-forward already running"
echo "  Dashboard:  http://localhost:13000/d/pgpilot-overview/pgpilot-operator-overview"
echo "  Prometheus: kubectl port-forward -n ${NS} svc/${RELEASE}-prometheus 9090:9090"
echo ""
echo "  Teardown:   hack/monitoring/setup.sh teardown"

# leave port-forward running
trap - EXIT
wait $PF_PID
