/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hack/monitoring/setup.sh installs a monitoring stack with settings for a
// test cluster, and its teardown deletes a namespace. The tests run the real
// script with a kubectl and a helm that answer from scripts and record how
// they were called.
//
//	FAKE_NAMESPACE   "" (not there), "owned" (made by the script), "foreign"
//	FAKE_GET_FAILS   the cluster does not answer when asked for the namespace
//	FAKE_OPERATORS   the "namespace name" lines of the operator Deployments
//
// It answers the one way of asking for the namespace that the script uses,
// and refuses every other one: kubectl itself refuses a label selector next
// to a name, which an earlier version of the script did not know.
const fakeMonitoringKubectl = `#!/usr/bin/env bash
echo "kubectl $*" >> "$FAKE_DIR/calls"
[ "$1" = "config" ] && { echo fake-context; exit 0; }
[ "$1 $2" = "--context fake-context" ] || { echo "kubectl $*" >> "$FAKE_DIR/unpinned"; exit 1; }
shift 2
case "$*" in
  "get namespace monitoring --ignore-not-found -o jsonpath="*)
    [ "$6" = "$FAKE_JSONPATH" ] || { echo "error: unexpected output format $6" >&2; exit 1; }
    [ -z "${FAKE_GET_FAILS:-}" ] || { echo "Unable to connect to the server" >&2; exit 1; }
    case "${FAKE_NAMESPACE:-}" in
      owned)   printf 'monitoring true' ;;
      foreign) printf 'monitoring ' ;;
    esac
    exit 0 ;;
  "get namespace "*)
    echo "error: name cannot be provided when a selector is specified" >&2; exit 1 ;;
  "create -f -") cat > "$FAKE_DIR/created.yaml"; exit 0 ;;
  "get deployment -A -l "*) [ -z "${FAKE_OPERATORS:-}" ] || printf '%s\n' "$FAKE_OPERATORS"; exit 0 ;;
  "port-forward "*) echo $$ > "$FAKE_DIR/port-forward.pid"; exec tail -f /dev/null ;;
esac
exit 0
`

const fakeMonitoringHelm = `#!/usr/bin/env bash
echo "helm $*" >> "$FAKE_DIR/calls"
case "$1" in repo) exit 0 ;; esac
[ "$1 $2" = "--kube-context fake-context" ] || { echo "helm $*" >> "$FAKE_DIR/unpinned"; exit 1; }
exit 0
`

// Without IMPORT_DASHBOARD=0 the script goes on to Grafana: a port-forward,
// a pause, and an import by python, which here finds nothing to talk to.
const (
	fakeSleep  = "#!/bin/sh\nexit 0\n"
	fakePython = "#!/bin/sh\ncat >/dev/null\necho 'connection refused' >&2\nexit 1\n"
	noImport   = "IMPORT_DASHBOARD=0"
)

func runMonitoringScript(t *testing.T, args []string, env ...string) scriptRun {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"kubectl": fakeMonitoringKubectl, "helm": fakeMonitoringHelm, "sleep": fakeSleep, "python3": fakePython,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs(filepath.Join(repoRoot, "hack", "monitoring", "setup.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append([]string{
		"PATH=" + dir + ":" + os.Getenv("PATH"), "FAKE_DIR=" + dir,
		// The name of the namespace and the value of the script's label.
		`FAKE_JSONPATH=jsonpath={.metadata.name}{" "}{.metadata.labels.pgpilot\.io/dev-monitoring}`,
	}, env...)
	out, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if unpinned, readErr := os.ReadFile(filepath.Join(dir, "unpinned")); readErr == nil {
		t.Errorf("the script worked on a cluster without naming the context it started with:\n%s", unpinned)
	}
	return scriptRun{out: string(out), err: err, dir: dir, calls: strings.Split(strings.TrimSpace(string(calls)), "\n")}
}

func TestMonitoringScript_InstallsOnlyIntoANamespaceOfItsOwn(t *testing.T) {
	const operator = "FAKE_OPERATORS=pgpilot-system pgpilot-operator"

	t.Run("a fresh cluster", func(t *testing.T) {
		run := runMonitoringScript(t, nil, operator, noImport)
		if run.err != nil {
			t.Fatalf("the script failed: %v\n%s", run.err, run.out)
		}
		// Created with its mark, in one request: a namespace that exists
		// without the mark is one the script will not touch again.
		created, _ := os.ReadFile(filepath.Join(run.dir, "created.yaml"))
		if len(run.called("create -f -")) != 1 || !strings.Contains(string(created), "kind: Namespace\n") ||
			!strings.Contains(string(created), "  name: monitoring\n") ||
			!strings.Contains(string(created), "    pgpilot.io/dev-monitoring: \"true\"\n") {
			t.Errorf("the namespace is not created with its mark:\n%s\ncalls:\n%s", created, strings.Join(run.calls, "\n"))
		}
		if calls := run.called("label namespace"); len(calls) != 0 {
			t.Errorf("the mark is put on in a second request: %q", calls)
		}
		installed := run.called("helm", "upgrade --install kube-prometheus-stack", "--namespace monitoring")
		if len(installed) != 1 {
			t.Errorf("stack installed %q", installed)
		}
	})

	t.Run("its own namespace from an earlier run", func(t *testing.T) {
		run := runMonitoringScript(t, nil, operator, noImport, "FAKE_NAMESPACE=owned")
		if run.err != nil || len(run.called("helm", "upgrade --install")) != 1 {
			t.Errorf("the script does not upgrade its own stack: %v\n%s", run.err, run.out)
		}
		if calls := run.called("kubectl", " create "); len(calls) != 0 {
			t.Errorf("the script creates a namespace that is there: %q", calls)
		}
	})

	t.Run("a monitoring namespace that was there is not touched", func(t *testing.T) {
		run := runMonitoringScript(t, nil, operator, noImport, "FAKE_NAMESPACE=foreign")
		if run.err == nil || !strings.Contains(run.out, "was not created by this script") {
			t.Fatalf("the script goes on in a namespace that is not its own:\n%s", run.out)
		}
		expectNothingChanged(t, run)
	})

	// When the cluster cannot say whose the namespace is, nothing is done:
	// a guard that could not be evaluated is not a guard that passed.
	t.Run("a cluster that does not answer stops it", func(t *testing.T) {
		for _, args := range [][]string{nil, {"teardown"}} {
			run := runMonitoringScript(t, args, operator, noImport, "FAKE_GET_FAILS=1")
			if run.err == nil || !strings.Contains(run.out, "cannot tell whether the namespace monitoring exists") {
				t.Errorf("%v: the script goes on without knowing whose the namespace is: %v\n%s", args, run.err, run.out)
			}
			expectNothingChanged(t, run)
		}
	})
}

// expectNothingChanged fails when the script called anything that changes
// the cluster.
func expectNothingChanged(t *testing.T, run scriptRun) {
	t.Helper()
	for _, call := range run.calls {
		if strings.HasPrefix(call, "helm --kube-context") || strings.Contains(call, " label ") ||
			strings.Contains(call, " create ") || strings.Contains(call, " rollout ") ||
			strings.Contains(call, " delete ") || strings.Contains(call, " port-forward ") {
			t.Errorf("the script called %q", call)
		}
	}
}

// The import of the dashboard goes through a port-forward the script starts
// in the background. It is on the context of the run, and it is gone when
// the script ends, also when the import fails: a kubectl left behind keeps
// the local port, and the next run cannot have it.
func TestMonitoringScript_EndsItsPortForward(t *testing.T) {
	run := runMonitoringScript(t, nil, "FAKE_OPERATORS=pgpilot-system pgpilot-operator")
	if run.err == nil {
		t.Fatalf("the import had nothing to talk to and the script reports success:\n%s", run.out)
	}
	const forward = "kubectl --context fake-context port-forward -n monitoring svc/kube-prometheus-stack-grafana"
	if forwards := run.called(forward); len(forwards) != 1 {
		t.Fatalf("port-forward calls: %q", run.called("port-forward"))
	}
	raw, err := os.ReadFile(filepath.Join(run.dir, "port-forward.pid"))
	if err != nil {
		t.Fatalf("the port-forward never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for range 30 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("the port-forward (pid %d) is still running after the script has ended", pid)
}

func TestMonitoringScript_TeardownDeletesOnlyItsOwnNamespace(t *testing.T) {
	t.Run("its own", func(t *testing.T) {
		run := runMonitoringScript(t, []string{"teardown"}, "FAKE_NAMESPACE=owned")
		if run.err != nil {
			t.Fatalf("teardown failed: %v\n%s", run.err, run.out)
		}
		if len(run.called("helm", "uninstall kube-prometheus-stack -n monitoring")) != 1 ||
			len(run.called("delete namespace monitoring")) != 1 {
			t.Errorf("teardown did not remove the stack and its namespace:\n%s", strings.Join(run.calls, "\n"))
		}
	})

	t.Run("one that was there", func(t *testing.T) {
		run := runMonitoringScript(t, []string{"teardown"}, "FAKE_NAMESPACE=foreign")
		if run.err == nil || !strings.Contains(run.out, "it is left alone") {
			t.Errorf("teardown of a namespace that is not the script's: %v\n%s", run.err, run.out)
		}
		if calls := append(run.called("uninstall"), run.called("delete")...); len(calls) != 0 {
			t.Errorf("teardown called %q", calls)
		}
	})

	t.Run("none", func(t *testing.T) {
		run := runMonitoringScript(t, []string{"teardown"})
		if run.err != nil {
			t.Errorf("teardown where nothing is installed fails: %v\n%s", run.err, run.out)
		}
		if calls := append(run.called("uninstall"), run.called("delete")...); len(calls) != 0 {
			t.Errorf("teardown called %q", calls)
		}
	})
}

// The operator looks for the ServiceMonitor kind when it starts: one that
// ran before the stack has to be restarted, whichever way it was installed,
// and a script that cannot find it has to say so.
func TestMonitoringScript_RestartsTheOperatorOfEitherInstall(t *testing.T) {
	for name, deployment := range map[string]string{
		"the Helm chart":          "pgpilot-system pgpilot-operator",
		"the kustomize manifests": "pgpilot-operator-system pgpilot-operator-controller-manager",
	} {
		run := runMonitoringScript(t, nil, noImport, "FAKE_OPERATORS="+deployment)
		namespace, operator, _ := strings.Cut(deployment, " ")
		if run.err != nil || len(run.called("rollout restart deployment/"+operator+" -n "+namespace)) != 1 ||
			len(run.called("rollout status deployment/"+operator+" -n "+namespace)) != 1 {
			t.Errorf("%s: the operator is not restarted and waited for: %v\n%s", name, run.err, strings.Join(run.calls, "\n"))
		}
	}

	run := runMonitoringScript(t, nil, noImport)
	if run.err == nil || !strings.Contains(run.out, "creates no ServiceMonitors") {
		t.Errorf("without an operator the script reports success:\n%s", run.out)
	}

	run = runMonitoringScript(t, nil, noImport, "OPERATOR_SELECTOR=app=mine", "FAKE_OPERATORS=ops mine")
	if run.err != nil || len(run.called("get deployment -A -l app=mine")) != 1 {
		t.Errorf("OPERATOR_SELECTOR is not what the script looks for: %v\n%s", run.err, strings.Join(run.calls, "\n"))
	}

	// The selector it looks for by default is on the operator of both
	// installs.
	script := readRepoFile(t, "hack/monitoring/setup.sh")
	const selector = "control-plane=controller-manager,app.kubernetes.io/name=pgpilot-operator"
	if !strings.Contains(script, `OPERATOR_SELECTOR:-`+selector+`}`) {
		t.Fatalf("the default selector of hack/monitoring/setup.sh is no longer %s", selector)
	}
	for file, labels := range map[string][]string{
		"config/manager/manager.yaml": {"control-plane: controller-manager", "app.kubernetes.io/name: pgpilot-operator"},
		"charts/pgpilot-operator/templates/deployment.yaml": {
			"control-plane: controller-manager", `include "pgpilot-operator.labels"`,
		},
	} {
		for _, label := range labels {
			if !strings.Contains(readRepoFile(t, file), label) {
				t.Errorf("%s no longer has %q, by which the scripts under hack/ find the operator", file, label)
			}
		}
	}
}
