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
	"strings"
	"testing"
)

// hack/integration-test.sh is run by people against clusters that matter to
// them. The tests below run the real script with a kubectl that answers from
// a script of its own and records how it was called: what the script does to
// a cluster, and what it makes of the answers, is checked without one.

// fakeKubectl answers as a cluster with the operator would, with the
// exceptions the environment asks for:
//
//	FAKE_EXISTING        namespaces that are already there
//	FAKE_NS_GET_FAILS    asking for a namespace fails
//	FAKE_CREATE_FAILS    the namespace that cannot be created
//	FAKE_NO_OPERATOR     no Deployment of the operator is found
//	FAKE_SERVICEMONITORS the cluster has the ServiceMonitor kind
//	FAKE_LIST_FAILS      listing what the monitor generated fails
//	FAKE_LEFTOVER        an object that stays after the monitor is deleted
//	FAKE_METRICS         the file a scrape returns
const fakeKubectl = `#!/usr/bin/env bash
echo "$*" >> "$FAKE_DIR/calls"
[ "$1" = "config" ] && { echo fake-context; exit 0; }
# Everything else has to say which cluster it is for.
[ "$1 $2" = "--context fake-context" ] || { echo "no --context: $*" >> "$FAKE_DIR/unpinned"; exit 1; }
shift 2
case "$*" in
  "get crd pgpilotmonitors.pgpilot.io pgpilotmetriclibraries.pgpilot.io") exit 0 ;;
  "get crd servicemonitors.monitoring.coreos.com") [ -n "${FAKE_SERVICEMONITORS:-}" ]; exit $? ;;
  "get deployment -A -l "*) [ -n "${FAKE_NO_OPERATOR:-}" ] || echo 1; exit 0 ;;
  "get namespace "*)
    [ -z "${FAKE_NS_GET_FAILS:-}" ] || { echo "Unable to connect to the server" >&2; exit 1; }
    case " ${FAKE_EXISTING:-} " in *" $3 "*) echo "namespace/$3" ;; esac
    exit 0 ;;
  "create namespace "*) [ "$3" != "${FAKE_CREATE_FAILS:-}" ]; exit $? ;;
  "get --request-timeout=10s --raw "*) cat "$FAKE_METRICS"; exit 0 ;;
  *"jsonpath={.status.podName}"*) echo pgpilot-orders-abc; exit 0 ;;
  *"jsonpath={.status.phase}"*) echo Running; exit 0 ;;
  "delete pgpilotmonitor "*) touch "$FAKE_DIR/deleted"; exit 0 ;;
  "get deployment,replicaset,pod,service,configmap"*" -o name")
    [ -z "${FAKE_LIST_FAILS:-}" ] || { echo "the server is currently unable to handle the request" >&2; exit 1; }
    if [ ! -e "$FAKE_DIR/deleted" ]; then echo deployment.apps/pgpilot-orders
    elif [ -n "${FAKE_LEFTOVER:-}" ]; then echo "$FAKE_LEFTOVER"; fi
    exit 0 ;;
esac
exit 0
`

// sampleLine is one sample as pgwatch serves it: with a timestamp.
func sampleLine(name, value string) string {
	return name + `{dbname="orders",env="e2e",namespace="e2e-monitors"} ` + value + " 1796327955879\n"
}

// additionalDatabase is what the collector serves for the additional
// database of the monitor: that it is up, and its size.
func additionalDatabase() string {
	return strings.ReplaceAll(sampleLine("pgwatch_instance_up", "1")+sampleLine("pgwatch_db_size_size_b", "7654321"),
		`dbname="orders"`, `dbname="orders_maintenance"`)
}

// healthyMetrics is in every scrape: something of the collector's own, and
// the series of the additional database, which the cases about the series
// of the monitor leave as they are.
var healthyMetrics = "# HELP go_goroutines Number of goroutines.\ngo_goroutines 12\n" + additionalDatabase()

type scriptRun struct {
	out   string
	err   error
	calls []string
	dir   string
}

// runIntegrationScript runs hack/integration-test.sh against the fake
// kubectl, with what a scrape returns and the exceptions of env.
func runIntegrationScript(t *testing.T, metrics string, env ...string) scriptRun {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(fakeKubectl), 0o755); err != nil {
		t.Fatal(err)
	}
	metricsFile := filepath.Join(dir, "metrics")
	if err := os.WriteFile(metricsFile, []byte(metrics), 0o600); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join(repoRoot, "hack", "integration-test.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script)
	cmd.Env = append([]string{
		"PATH=" + dir + ":" + os.Getenv("PATH"),
		"FAKE_DIR=" + dir, "FAKE_METRICS=" + metricsFile,
		// No waiting for what the fake cluster will never do.
		"SERIES_TIMEOUT=0", "LIBRARY_TIMEOUT=0", "GONE_TIMEOUT=0",
	}, env...)
	out, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if unpinned, readErr := os.ReadFile(filepath.Join(dir, "unpinned")); readErr == nil {
		t.Errorf("the script called kubectl without the context it started with:\n%s", unpinned)
	}
	return scriptRun{
		out: string(out), err: err, dir: dir,
		calls: strings.Split(strings.TrimSpace(string(calls)), "\n"),
	}
}

// called returns the kubectl calls that contain every one of the words.
func (r scriptRun) called(words ...string) []string {
	var out []string
	for _, call := range r.calls {
		all := true
		for _, word := range words {
			all = all && strings.Contains(call, word)
		}
		if all {
			out = append(out, call)
		}
	}
	return out
}

func allSeries() string {
	return healthyMetrics + sampleLine("pgwatch_instance_up", "1") +
		sampleLine("pgwatch_e2e_orders_total", "100000") + sampleLine("pgwatch_e2e_users_total", "10000")
}

func TestIntegrationScript_PassesAgainstAHealthyOperator(t *testing.T) {
	run := runIntegrationScript(t, allSeries())
	if run.err != nil {
		t.Fatalf("the script failed: %v\n%s", run.err, run.out)
	}
	if !strings.Contains(run.out, "Passed: 9, failed: 0") {
		t.Errorf("the script did not pass its nine checks:\n%s", run.out)
	}
	// Every manifest of the e2e suite is applied, by kubectl.
	for _, manifest := range []string{"database.yaml", "library.yaml", "monitor.yaml", "library-with-users.yaml"} {
		if len(run.called("apply", "test/e2e/testdata/"+manifest)) == 0 {
			t.Errorf("test/e2e/testdata/%s is not applied; kubectl calls:\n%s", manifest, strings.Join(run.calls, "\n"))
		}
	}
	// The library with the second metric comes after the first one was seen.
	first, second := -1, -1
	for i, call := range run.calls {
		if strings.Contains(call, "library.yaml") {
			first = i
		}
		if strings.Contains(call, "library-with-users.yaml") {
			second = i
		}
	}
	if first < 0 || second < first {
		t.Errorf("the library is not changed after it was created (calls %d and %d)", first, second)
	}
	for _, want := range [][]string{
		{"label", "namespace e2e-monitors", "pod-security.kubernetes.io/enforce=restricted"},
		{"create configmap testdb-init", "hack/testdb/init/primary.sql"},
		{"wait pgpilotmonitor/orders", "--for=condition=Ready"},
		{"delete pgpilotmonitor orders", "-n e2e-monitors"},
		{"get secret orders-credentials"},
	} {
		if len(run.called(want...)) == 0 {
			t.Errorf("no kubectl call with %q; calls:\n%s", want, strings.Join(run.calls, "\n"))
		}
	}
	// It takes away the two namespaces it made, and only at the end.
	deletes := run.called("delete namespace")
	if len(deletes) != 1 || !strings.Contains(deletes[0], "delete namespace e2e-database e2e-monitors ") {
		t.Errorf("namespace deletions: %q, want one of the two it created", deletes)
	}
	if last := run.calls[len(run.calls)-1]; !strings.Contains(last, "delete namespace") {
		t.Errorf("the last call is %q, not the cleanup", last)
	}
}

// The promise of the script: a namespace that is there is not its to use, or
// to delete. That holds when the namespace exists, when the cluster cannot
// say, and when the run breaks off between the two namespaces.
func TestIntegrationScript_DeletesOnlyWhatItCreated(t *testing.T) {
	t.Run("a namespace that exists stops it before anything is done", func(t *testing.T) {
		for _, existing := range []string{"e2e-database", "e2e-monitors"} {
			run := runIntegrationScript(t, allSeries(), "FAKE_EXISTING="+existing)
			if run.err == nil || !strings.Contains(run.out, "the namespace "+existing+" exists") {
				t.Errorf("%s exists and the script goes on:\n%s", existing, run.out)
			}
			for _, verb := range []string{"create", "apply", "delete", "label"} {
				if calls := run.called("fake-context " + verb + " "); len(calls) != 0 {
					t.Errorf("%s exists and the script calls %q", existing, calls)
				}
			}
		}
	})

	t.Run("a cluster that cannot say whether it exists stops it as well", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "FAKE_NS_GET_FAILS=1")
		if run.err == nil || !strings.Contains(run.out, "cannot tell whether the namespace e2e-database exists") {
			t.Errorf("the script takes a failed call for 'not there':\n%s", run.out)
		}
		if calls := append(run.called("fake-context create "), run.called("fake-context delete ")...); len(calls) != 0 {
			t.Errorf("the script went on to %q", calls)
		}
	})

	t.Run("when the second namespace cannot be created only the first is deleted", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "FAKE_CREATE_FAILS=e2e-monitors")
		if run.err == nil {
			t.Fatalf("the script passed without its namespace:\n%s", run.out)
		}
		deletes := run.called("delete namespace")
		if len(deletes) != 1 || !strings.Contains(deletes[0], "delete namespace e2e-database --ignore-not-found") {
			t.Errorf("namespace deletions: %q, want e2e-database alone", deletes)
		}
	})

	t.Run("when the first cannot be created nothing is deleted", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "FAKE_CREATE_FAILS=e2e-database")
		if run.err == nil {
			t.Fatalf("the script passed without its namespace:\n%s", run.out)
		}
		if deletes := run.called("delete namespace"); len(deletes) != 0 {
			t.Errorf("the script deletes %q, and created nothing", deletes)
		}
	})

	t.Run("KEEP leaves them", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "KEEP=1")
		if run.err != nil {
			t.Fatalf("the script failed: %v\n%s", run.err, run.out)
		}
		if deletes := run.called("delete namespace"); len(deletes) != 0 {
			t.Errorf("with KEEP the script deletes %q", deletes)
		}
	})
}

// A sample is "name{labels} value timestamp". The script has to read the
// value: the timestamp is always a large number.
func TestIntegrationScript_ReadsTheValueOfASample(t *testing.T) {
	for name, c := range map[string]struct {
		metrics string
		fails   []string // what the script has to report, empty: it passes
	}{
		"the collector cannot reach the database": {
			healthyMetrics + sampleLine("pgwatch_instance_up", "0") +
				sampleLine("pgwatch_e2e_orders_total", "100000") + sampleLine("pgwatch_e2e_users_total", "10000"),
			[]string{"no pgwatch_instance_up of 1"},
		},
		"the metric of the library counts nothing": {
			healthyMetrics + sampleLine("pgwatch_instance_up", "1") +
				sampleLine("pgwatch_e2e_orders_total", "0") + sampleLine("pgwatch_e2e_users_total", "10000"),
			[]string{"no pgwatch_e2e_orders_total"},
		},
		"the new metric of the library never arrives": {
			healthyMetrics + sampleLine("pgwatch_instance_up", "1") + sampleLine("pgwatch_e2e_orders_total", "100000"),
			[]string{"no pgwatch_e2e_users_total"},
		},
		"the series are another monitor's": {
			strings.ReplaceAll(allSeries(), `dbname="orders"`, `dbname="other"`),
			[]string{"no pgwatch_instance_up of 1", "no pgwatch_e2e_orders_total", "no pgwatch_e2e_users_total"},
		},
		"the series carry no namespace": {
			strings.ReplaceAll(allSeries(), `,namespace="e2e-monitors"`, ""),
			[]string{"no pgwatch_instance_up of 1"},
		},
		"two collectors answer": {
			allSeries() + sampleLine("pgwatch_instance_up", "1"),
			[]string{"no pgwatch_instance_up of 1"},
		},
		"the additional database of the monitor is not collected": {
			strings.ReplaceAll(allSeries(), additionalDatabase(), ""),
			[]string{"no series for dbname=orders_maintenance"},
		},
		"the additional database cannot be reached": {
			strings.ReplaceAll(allSeries(), additionalDatabase(),
				"pgwatch_instance_up{dbname=\"orders_maintenance\"} 0 1796327955879\n"),
			[]string{"no series for dbname=orders_maintenance"},
		},
		"values in scientific notation": {
			healthyMetrics + sampleLine("pgwatch_instance_up", "1") +
				sampleLine("pgwatch_e2e_orders_total", "1e+05") + sampleLine("pgwatch_e2e_users_total", "1.0001e+04"),
			nil,
		},
		"samples without a timestamp": {
			strings.ReplaceAll(allSeries(), " 1796327955879\n", "\n"),
			nil,
		},
		"a label value with a brace and a space in it": {
			strings.ReplaceAll(allSeries(), `env="e2e"`, `env="a} b"`),
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := runIntegrationScript(t, c.metrics)
			if len(c.fails) == 0 {
				if run.err != nil {
					t.Errorf("the script fails on good samples: %v\n%s", run.err, run.out)
				}
				return
			}
			if run.err == nil {
				t.Fatalf("the script passes:\n%s", run.out)
			}
			for _, want := range c.fails {
				if !strings.Contains(run.out, "[FAIL] "+want) {
					t.Errorf("the script does not report %q:\n%s", want, run.out)
				}
			}
			// A failed run still takes its namespaces away.
			if len(run.called("delete namespace e2e-database e2e-monitors")) != 1 {
				t.Errorf("the failed run left its namespaces: %q", run.called("delete namespace"))
			}
		})
	}
}

func TestIntegrationScript_WhatItMakesOfTheCluster(t *testing.T) {
	t.Run("no operator: nothing is created", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "FAKE_NO_OPERATOR=1")
		if run.err == nil || !strings.Contains(run.out, "OPERATOR_SELECTOR") {
			t.Errorf("without an operator the script goes on, or does not say how to name one:\n%s", run.out)
		}
		if calls := run.called("fake-context create "); len(calls) != 0 {
			t.Errorf("without an operator the script creates %q", calls)
		}
	})

	t.Run("the operator can be named by other labels", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "OPERATOR_SELECTOR=app=mine")
		if run.err != nil || len(run.called("get deployment -A -l app=mine")) != 1 {
			t.Errorf("OPERATOR_SELECTOR is not what the script looks for: %v\n%s", run.err, strings.Join(run.calls, "\n"))
		}
	})

	t.Run("an object left behind fails it", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "FAKE_LEFTOVER=configmap/pgpilot-orders-config-0123456789")
		if run.err == nil || !strings.Contains(run.out, "[FAIL] left behind: configmap/pgpilot-orders-config-0123456789") {
			t.Errorf("a ConfigMap of the deleted monitor is not reported:\n%s", run.out)
		}
	})

	t.Run("a list that cannot be read is not an empty list", func(t *testing.T) {
		run := runIntegrationScript(t, allSeries(), "FAKE_LIST_FAILS=1")
		if run.err == nil || strings.Contains(run.out, "[PASS] everything the monitor generated is gone") {
			t.Errorf("a failed call counts as 'nothing left':\n%s", run.out)
		}
	})

	t.Run("where the cluster has ServiceMonitors, one left behind is looked for", func(t *testing.T) {
		with := runIntegrationScript(t, allSeries(), "FAKE_SERVICEMONITORS=1")
		without := runIntegrationScript(t, allSeries())
		const kind = "servicemonitors.monitoring.coreos.com"
		if with.err != nil || len(with.called("get deployment,replicaset,pod,service,configmap,"+kind)) == 0 {
			t.Errorf("the ServiceMonitor of the monitor is not among what has to be gone: %v\n%s",
				with.err, strings.Join(with.calls, "\n"))
		}
		if len(without.called("configmap,"+kind)) != 0 {
			t.Error("the script asks for ServiceMonitors on a cluster that has none: the call would fail")
		}
	})
}
