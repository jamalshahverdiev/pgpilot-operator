//go:build collector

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

package collector

import (
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

// What the documentation says about the sessions of a collector is counted
// here, in pg_stat_activity of a real server.

// sessionsIn returns how many sessions a role has in each of the databases.
func sessionsIn(t *testing.T, role string, databases ...string) map[string]int {
	t.Helper()
	out, err := psql("SELECT coalesce(string_agg(datname || ' ' || n, ',' ORDER BY datname), '') FROM (" +
		"SELECT datname, count(*) AS n FROM pg_stat_activity WHERE usename = '" + role + "' AND datname IN ('" +
		strings.Join(databases, "','") + "') GROUP BY datname) s")
	if err != nil {
		t.Fatalf("count the sessions: %v\n%s", err, out)
	}
	counted := map[string]int{}
	for entry := range strings.SplitSeq(out, ",") {
		var database string
		var n int
		if _, err := fmt.Sscanf(entry, "%s %d", &database, &n); err == nil {
			counted[database] = n
		}
	}
	return counted
}

// withLimit sets spec.connections.maxPerDatabase.
func withLimit(monitor *pgpilotv1.PgpilotMonitor, limit int32) *pgpilotv1.PgpilotMonitor {
	monitor.Spec.Connections = &pgpilotv1.ConnectionsSpec{MaxPerDatabase: &limit}
	return monitor
}

// severalDatabases is a monitor of a database with a preset and one more,
// both collected every few seconds, so that their sessions are never idle
// long enough for pgwatch to close them.
func severalDatabases(t *testing.T, name string) (*pgpilotv1.PgpilotMonitor, []string) {
	t.Helper()
	databases := []string{name + "_main", name + "_more"}
	for _, database := range databases {
		databaseWithTable(t, database, "t")
	}
	monitor := newMonitor(name, pgpilotv1.MetricsSpec{Preset: "exhaustive_no_python"})
	monitor.Spec.Database.Database = databases[0]
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{{
		Name: "more", Database: databases[1],
		Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats", "db_size", "db_stats")},
	}}
	return monitor, databases
}

// Each database of a monitor has a pool of its own, and
// spec.connections.maxPerDatabase is the size of each. It is passed on the
// command line and wins over the variable of the same meaning in spec.env.
func TestSessionsOfEachDatabaseStayWithinTheLimit(t *testing.T) {
	for name, c := range map[string]struct {
		limit       int32  // spec.connections.maxPerDatabase, 0: not set
		environment string // PW_MAX_PARALLEL_CONNECTIONS_PER_DB in spec.env, "": not set
		atMost      int
		// reached is a number of sessions the first database has to be seen
		// with: with its preset pgwatch holds two there most of the time.
		reached int
	}{
		"no limit: pgwatch's own four": {atMost: 4},
		// One session would be all there is by the variable.
		"a limit of two over a variable that says one": {limit: 2, environment: "1", atMost: 2, reached: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			monitor, databases := severalDatabases(t, map[bool]string{true: "limit", false: "nolimit"}[c.limit > 0])
			if c.limit > 0 {
				withLimit(monitor, c.limit)
			}
			if c.environment != "" {
				monitor.Spec.Env = []pgpilotv1.EnvVar{{Name: "PW_MAX_PARALLEL_CONNECTIONS_PER_DB", Value: c.environment}}
			}
			collector := startCollector(t, monitor, nil, defaultSecrets())
			collector.eventually("both databases", all(up(monitor.Name), up(monitor.Name+"_more")))

			most := map[string]int{}
			for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				for database, n := range sessionsIn(t, monitoringUser, databases...) {
					most[database] = max(most[database], n)
				}
			}
			t.Logf("most sessions at one time: %v", most)
			for _, database := range databases {
				if most[database] < 1 || most[database] > c.atMost {
					t.Errorf("%s had up to %d sessions, want 1 to %d", database, most[database], c.atMost)
				}
			}
			if c.reached > 0 && most[databases[0]] != c.reached {
				t.Errorf("%s had up to %d sessions, want %d: the limit of the monitor over the variable",
					databases[0], most[databases[0]], c.reached)
			}
		})
	}
}

// Why the least a monitor can ask for is two. With one session pgwatch has
// none left to look whether the database is there while a statement runs in
// it: it waits ten seconds for one, gives up, and writes the database down
// as unreachable. The variable in spec.env still takes a 1; this is what it
// does. With two, the same statement harms nothing.
func TestOneSessionMakesABusyDatabaseLookDown(t *testing.T) {
	for _, sessions := range []string{"1", "2"} {
		t.Run(sessions, func(t *testing.T) {
			t.Parallel()
			name := "busy" + sessions
			databaseWithTable(t, name+"_main", "t")
			monitor := newMonitor(name, pgpilotv1.MetricsSpec{Custom: []pgpilotv1.MetricDefinition{{
				Name: "slow", Interval: &metav1.Duration{Duration: time.Minute}, Gauges: []string{"*"},
				SQLs: map[string]string{"14": "SELECT (extract(epoch from now()) * 1e9)::int8 AS epoch_ns, 1 AS value " +
					"FROM pg_sleep(50)"},
			}}})
			monitor.Spec.Database.Database = name + "_main"
			monitor.Spec.Env = []pgpilotv1.EnvVar{{Name: "PW_MAX_PARALLEL_CONNECTIONS_PER_DB", Value: sessions}}
			collector := startCollector(t, monitor, nil, defaultSecrets())

			// pgwatch looks at its databases every two minutes; the second
			// look is the first that meets the statement.
			down, deadline := 0, time.Now().Add(4*time.Minute)
			for ; time.Now().Before(deadline) && down == 0; time.Sleep(3 * time.Second) {
				if !collector.running() {
					t.Fatal("the collector exited")
				}
				got, err := collector.scrape()
				if err != nil {
					continue
				}
				for _, found := range got.find("pgwatch_instance_up", map[string]string{"dbname": name}) {
					if found.value == 0 {
						down++
					}
				}
			}
			switch {
			case sessions == "1" && down == 0:
				t.Error("with one session the busy database was never reported as down: " +
					"the least of spec.connections.maxPerDatabase could be 1")
			case sessions == "2" && down != 0:
				t.Error("with two sessions the busy database was reported as down: the least of " +
					"spec.connections.maxPerDatabase is too low")
			}
		})
	}
}

// A role with a CONNECTION LIMIT that one collector fits into and two do not:
// what a rolling update of such a monitor runs into. The collector that was
// there goes on; the new one is refused by the server and reports every
// database as down, until the old one is gone. With spec.rollout.strategy
// Recreate the two never meet.
func TestTwoCollectorsOfARoleWithAConnectionLimit(t *testing.T) {
	t.Parallel()
	const role, password = "limited", "limited-password-of-the-test"
	for _, statement := range []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' CONNECTION LIMIT 2", role, password),
		"GRANT pg_monitor TO " + role,
	} {
		if out, err := psql(statement); err != nil {
			t.Fatalf("%s: %v\n%s", statement, err, out)
		}
	}
	databases := []string{"climit_main", "climit_more"}
	for _, database := range databases {
		databaseWithTable(t, database, "t")
	}
	credentials := secrets{credentialsSecret: {"username": role, "password": password}}
	// One session in each database, in use every five seconds.
	collectorOf := func(name string) *collector {
		monitor := newMonitor(name, pgpilotv1.MetricsSpec{Custom: []pgpilotv1.MetricDefinition{{
			Name: "heartbeat", Interval: &metav1.Duration{Duration: 5 * time.Second}, Gauges: []string{"*"},
			SQLs: map[string]string{"14": "SELECT (extract(epoch from now()) * 1e9)::int8 AS epoch_ns, 1 AS beat"},
		}}})
		monitor.Spec.Database.Database = databases[0]
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{{
			Name: "more", Database: databases[1],
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("db_size")},
		}}
		return startCollector(t, monitor, nil, credentials)
	}
	collected := func(name string) func(samples) error {
		return func(got samples) error {
			if len(got.find("pgwatch_heartbeat_beat", map[string]string{"dbname": name})) != 1 {
				return fmt.Errorf("no heartbeat of %s", name)
			}
			return up(name + "_more")(got)
		}
	}

	first := collectorOf("climit-first")
	first.eventually("the collector that is alone", collected("climit-first"))
	if held := sessionsIn(t, role, databases...); held[databases[0]] != 1 || held[databases[1]] != 1 {
		t.Fatalf("the collector holds %v, want one session in each database: the limit of the role", held)
	}

	second := collectorOf("climit-second")
	second.eventually("the second collector, refused by the server", func(got samples) error {
		for _, dbname := range []string{"climit-second", "climit-second_more"} {
			found := got.find("pgwatch_instance_up", map[string]string{"dbname": dbname})
			if len(found) != 1 || found[0].value != 0 {
				return fmt.Errorf("pgwatch_instance_up of %s: %+v, want a 0", dbname, found)
			}
		}
		return nil
	})
	if log := second.logs(); !strings.Contains(log, "too many connections for role") {
		t.Errorf("the log of the second collector does not say why:\n%.1500s", log)
	}
	// The one that was there is not harmed.
	first.eventually("the first collector, next to the second", collected("climit-first"))
	first.expectCleanLog()

	// The old pod of a rolling update goes away once the new one counts as
	// available, which it does by staying up, whatever its databases say.
	if out, err := docker("rm", "--force", first.name); err != nil {
		t.Fatalf("remove the first collector: %v\n%s", err, out)
	}
	removed := time.Now()
	for deadline := removed.Add(4 * time.Minute); ; time.Sleep(2 * time.Second) {
		got, err := second.scrape()
		if err == nil {
			if err = collected("climit-second")(got); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the second collector did not collect within %s of the first being gone: %v",
				time.Since(removed).Round(time.Second), err)
		}
	}
	t.Logf("the second collector collected %s after the first was gone", time.Since(removed).Round(time.Second))
}
