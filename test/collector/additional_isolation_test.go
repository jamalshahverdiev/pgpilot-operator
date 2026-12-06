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
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

// The databases of a monitor share a pod, and nothing else that a failure of
// one could reach the others through: these tests take one database away, or
// break what is asked of it, and look at the others.

// within polls like eventually, for as long as it is given: pgwatch looks
// at its sources again every two minutes.
func (c *collector) within(limit time.Duration, what string, check func(samples) error) samples {
	c.t.Helper()
	deadline := time.Now().Add(limit)
	var last error
	for {
		if !c.running() {
			c.t.Fatalf("%s: the collector exited", what)
		}
		got, err := c.scrape()
		if err == nil {
			if err = check(got); err == nil {
				return got
			}
		}
		last = err
		if time.Now().After(deadline) {
			c.t.Fatalf("%s: not within %s: %v", what, limit, last)
		}
		time.Sleep(2 * time.Second)
	}
}

// instanceUp returns the samples of pgwatch_instance_up of a dbname.
func instanceUp(got samples, dbname string) samples {
	return got.find("pgwatch_instance_up", map[string]string{"dbname": dbname})
}

// A database the role may not connect to: when the collector starts, and
// when it has been collecting. The other databases are collected throughout,
// the one that is refused says so in the one series pgwatch writes for a
// database it cannot reach, and it is collected again, without anyone
// touching the monitor, once the role is let in.
func TestADatabaseThatRefusesTheRole(t *testing.T) {
	t.Parallel()
	databaseWithTable(t, "refused_ok", "t1")
	databaseWithTable(t, "refused_no", "t2")
	run := func(statement string) {
		t.Helper()
		if out, err := psql(statement); err != nil {
			t.Fatalf("%s: %v\n%s", statement, err, out)
		}
	}
	run("REVOKE CONNECT ON DATABASE refused_no FROM PUBLIC")

	monitor := newMonitor("refused", pgpilotv1.MetricsSpec{Preset: "basic"})
	for _, name := range []string{"ok", "no"} {
		monitor.Spec.AdditionalDatabases = append(monitor.Spec.AdditionalDatabases, pgpilotv1.AdditionalDatabase{
			Name: name, Database: "refused_" + name,
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats")},
		})
	}
	c := startCollector(t, monitor, nil, defaultSecrets())

	others := all(up("refused"), up("refused_ok"), func(got samples) error {
		if tables := tablesOf(got, "refused_ok"); !slices.Equal(tables, []string{"t1"}) {
			return fmt.Errorf("table statistics of refused_ok: %v", tables)
		}
		return nil
	})
	// down is how a database pgwatch cannot connect to shows: a 0 with its
	// dbname and nothing else, neither the namespace nor the tags.
	down := func(got samples) error {
		found := instanceUp(got, "refused_no")
		if len(found) != 1 || found[0].value != 0 ||
			!reflect.DeepEqual(found[0].labels, map[string]string{"dbname": "refused_no"}) {
			return fmt.Errorf("pgwatch_instance_up of the database that refuses the role: %+v", found)
		}
		if series := seriesOf(got, "refused_no"); !slices.Equal(series, []string{"pgwatch_instance_up"}) {
			return fmt.Errorf("series of a database that was never reached: %v", series)
		}
		return nil
	}
	collected := func(got samples) error {
		found := instanceUp(got, "refused_no")
		if len(found) != 1 || found[0].value != 1 || found[0].labels["namespace"] != monitor.Namespace {
			return fmt.Errorf("pgwatch_instance_up of the database: %+v", found)
		}
		if tables := tablesOf(got, "refused_no"); !slices.Equal(tables, []string{"t2"}) {
			return fmt.Errorf("its table statistics: %v", tables)
		}
		return nil
	}

	c.eventually("the other databases, next to one that refuses the role at the start", all(others, down))
	if log := c.logs(); !strings.Contains(log, `permission denied for database "refused_no"`) {
		t.Errorf("the log of the collector does not say which database refused it:\n%.2000s", log)
	}

	run("GRANT CONNECT ON DATABASE refused_no TO PUBLIC")
	c.within(4*time.Minute, "the database, once the role may connect", all(others, collected))

	// And while it is being collected. A session that is open stays open,
	// so they are closed as a failover or a restart of the server would.
	run("REVOKE CONNECT ON DATABASE refused_no FROM PUBLIC")
	run("SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity " +
		"WHERE datname = 'refused_no' AND usename = '" + monitoringUser + "'")
	refusedAt := time.Now()
	c.within(4*time.Minute, "a 0 for the database that began to refuse the role", func(got samples) error {
		for _, found := range instanceUp(got, "refused_no") {
			if found.value == 0 {
				return nil
			}
		}
		return fmt.Errorf("no 0 among %+v", instanceUp(got, "refused_no"))
	})
	// The others were collected after that, and still are.
	c.eventually("the other databases, collected since", all(others, func(got samples) error {
		for _, dbname := range []string{"refused", "refused_ok"} {
			if at := instanceUp(got, dbname)[0].at; at < refusedAt.UnixMilli() {
				return fmt.Errorf("%s was last seen up %s before the other database refused the role",
					dbname, refusedAt.Sub(time.UnixMilli(at)).Round(time.Second))
			}
		}
		return nil
	}))
}

// A statement that fails in one database, of a metric that works in the
// other. The database is still up, its other metrics are collected, and the
// other database is not touched.
//
// What the failing metric exported last stays: pgwatch's Prometheus sink
// keeps the last measurements of a metric and hands them out with the time
// they were taken at, for ten minutes. A series that looks alive and whose
// samples carry an old time is how a metric that stopped working shows.
func TestAStatementThatFailsInOneDatabase(t *testing.T) {
	t.Parallel()
	for _, database := range []string{"stale_ok", "stale_bad"} {
		databaseWithTable(t, database, "t")
		if out, err := psqlIn(database, "GRANT SELECT ON t TO "+monitoringUser); err != nil {
			t.Fatalf("grant in %s: %v\n%s", database, err, out)
		}
	}
	library := pgpilotv1.PgpilotMetricLibrary{}
	library.Name, library.Namespace = "ratio", "collector-test"
	library.Spec.Metrics = []pgpilotv1.MetricDefinition{{
		Name: "ratio", Interval: &metav1.Duration{Duration: 5 * time.Second}, Gauges: []string{"*"},
		// Fails by a division by zero where the table is empty.
		SQLs: map[string]string{"14": "SELECT (extract(epoch from now()) * 1e9)::int8 AS epoch_ns, " +
			"(100 / (SELECT count(*) FROM t))::int8 AS per_row"},
	}}
	monitor := newMonitor("stale", pgpilotv1.MetricsSpec{Preset: "basic"})
	for _, name := range []string{"ok", "bad"} {
		monitor.Spec.AdditionalDatabases = append(monitor.Spec.AdditionalDatabases, pgpilotv1.AdditionalDatabase{
			Name: name, Database: "stale_" + name,
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{
				Builtin:       often(builder.InstanceUpMetric),
				FromLibraries: []pgpilotv1.LibraryRef{{Name: "ratio"}},
			},
		})
	}
	c := startCollector(t, monitor, []pgpilotv1.PgpilotMetricLibrary{library}, defaultSecrets())

	ratio := func(got samples, dbname string) (sample, error) {
		found := got.find("pgwatch_ratio_per_row", map[string]string{"dbname": dbname})
		if len(found) != 1 {
			return sample{}, fmt.Errorf("%d samples of the ratio under dbname %s", len(found), dbname)
		}
		return found[0], nil
	}
	c.eventually("the metric from both databases", func(got samples) error {
		for _, dbname := range []string{"stale_ok", "stale_bad"} {
			if found, err := ratio(got, dbname); err != nil || found.value != 1 {
				return fmt.Errorf("%s: %+v, %v", dbname, found, err)
			}
		}
		return nil
	})

	if out, err := psqlIn("stale_bad", "DELETE FROM t"); err != nil {
		t.Fatalf("empty the table: %v\n%s", err, out)
	}
	brokenAt := time.Now()
	c.eventually("the failure in the log", func(samples) error {
		if !strings.Contains(c.logs(), "division by zero") {
			return fmt.Errorf("pgwatch has not run into the statement yet")
		}
		return nil
	})
	time.Sleep(15 * time.Second)

	got, err := c.scrape()
	if err != nil {
		t.Fatal(err)
	}
	after := brokenAt.Add(10 * time.Second).UnixMilli()
	// The database is up, and says so now.
	for _, dbname := range []string{"stale_ok", "stale_bad"} {
		if found := instanceUp(got, dbname); len(found) != 1 || found[0].value != 1 || found[0].at < after {
			t.Errorf("pgwatch_instance_up of %s: %+v, want a 1 from after the statement began to fail", dbname, found)
		}
	}
	// The other database is collected as before.
	if found, err := ratio(got, "stale_ok"); err != nil || found.value != 1 || found.at < after {
		t.Errorf("the metric of the database it works in: %+v, %v", found, err)
	}
	// And the one it fails in exports what it had, with the time it had it.
	found, err := ratio(got, "stale_bad")
	if err != nil || found.value != 1 || found.at > brokenAt.UnixMilli() {
		t.Errorf("the metric of the database it fails in: %+v, %v; want the last value from before %d",
			found, err, brokenAt.UnixMilli())
	}

	// How long it stays is pgwatch's: ten minutes. Looked at on request,
	// the wait is longer than everything else here together.
	if os.Getenv("COLLECTOR_TEST_LONG") == "" {
		t.Log("the end of the stale series was not waited for: set COLLECTOR_TEST_LONG=1")
		return
	}
	c.within(12*time.Minute, "the end of the series of the metric that fails", func(got samples) error {
		if found, err := ratio(got, "stale_bad"); err == nil {
			return fmt.Errorf("still exported %s after the failure: %+v", time.Since(brokenAt).Round(time.Second), found)
		}
		return nil
	})
	if gone := time.Since(brokenAt); gone < 9*time.Minute {
		t.Errorf("the series ended after %s; the documentation says ten minutes", gone.Round(time.Second))
	}
}

// A database without a table has no table statistics, and a table that was
// never vacuumed no time since its last vacuum: a statement that returns no
// row and a column that is NULL are no measurement, and no failure.
func TestADatabaseWithNothingToMeasure(t *testing.T) {
	t.Parallel()
	if out, err := psql("CREATE DATABASE no_tables"); err != nil {
		t.Fatalf("create database: %v\n%s", err, out)
	}
	databaseWithTable(t, "never_vacuumed", "t")
	if out, err := psqlIn("never_vacuumed", "ALTER TABLE t SET (autovacuum_enabled = false)"); err != nil {
		t.Fatalf("keep autovacuum away: %v\n%s", err, out)
	}
	monitor := newMonitor("nothing", pgpilotv1.MetricsSpec{Preset: "basic"})
	for _, entry := range [][2]string{{"empty", "no_tables"}, {"fresh", "never_vacuumed"}} {
		monitor.Spec.AdditionalDatabases = append(monitor.Spec.AdditionalDatabases, pgpilotv1.AdditionalDatabase{
			Name: entry[0], Database: entry[1],
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats")},
		})
	}
	c := startCollector(t, monitor, nil, defaultSecrets())

	const sinceVacuum = "pgwatch_table_stats_seconds_since_last_vacuum"
	got := c.eventually("both databases", all(up("nothing_empty"), up("nothing_fresh"), func(got samples) error {
		if tables := tablesOf(got, "nothing_fresh"); !slices.Equal(tables, []string{"t"}) {
			return fmt.Errorf("table statistics of the database with a table: %v", tables)
		}
		return nil
	}))
	if series := seriesOf(got, "nothing_empty"); !slices.Equal(series, []string{"pgwatch_instance_up"}) {
		t.Errorf("a database without tables exports %v", series)
	}
	if found := got.find(sinceVacuum, map[string]string{"dbname": "nothing_fresh"}); len(found) != 0 {
		t.Errorf("a table that was never vacuumed has a time since its last vacuum: %+v", found)
	}
	c.expectCleanLog()

	// The column is exported once it has a value.
	if out, err := psqlIn("never_vacuumed", "VACUUM t"); err != nil {
		t.Fatalf("vacuum: %v\n%s", err, out)
	}
	c.eventually("the time since the vacuum", func(got samples) error {
		if found := got.find(sinceVacuum, map[string]string{"dbname": "nothing_fresh"}); len(found) != 1 {
			return fmt.Errorf("%d samples of %s", len(found), sinceVacuum)
		}
		return nil
	})
	c.expectCleanLog()
}

// A gRPC receiver gets the measurements of every database of the monitor,
// each under the name of its source. On PostgreSQL 19 the table statistics
// carry a column with a time in it, which the envelope has no type for: the
// rest of the row must arrive all the same.
func TestGRPCSinkDeliversEveryDatabase(t *testing.T) {
	t.Parallel()
	databaseWithTable(t, "grpc_a", "only_in_grpc_a")
	sink := startReceiver(t)
	monitor := grpcOnly("grpc-several", sink.endpoint)
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{{
		Name: "a", Database: "grpc_a",
		Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats")},
	}}
	c := startCollector(t, monitor, nil, defaultSecrets())

	// The envelope names the source, the metric and the values of a row as
	// plain strings.
	delivered := func(parts ...string) bool {
	next:
		for _, message := range sink.measurements() {
			for _, part := range parts {
				if !strings.Contains(string(message), part) {
					continue next
				}
			}
			return true
		}
		return false
	}
	wanted := [][]string{
		{"grpc-several_a", "table_stats", "only_in_grpc_a"},
		{"grpc-several_a", builder.InstanceUpMetric},
		// Only the database of the monitor collects its preset.
		{"grpc-several", "db_stats"},
	}
	for deadline := time.Now().Add(firstSamples); ; time.Sleep(time.Second) {
		missing := slices.DeleteFunc(slices.Clone(wanted), func(parts []string) bool { return delivered(parts...) })
		if len(missing) == 0 {
			break
		}
		if !c.running() {
			t.Fatalf("the collector exited")
		}
		if time.Now().After(deadline) {
			t.Fatalf("no measurement with %v arrived within %s; the receiver saw %v", missing, firstSamples, sink.methods())
		}
	}
	if delivered("grpc-several_a", "db_stats") {
		t.Error("the additional database delivers the preset of spec.metrics")
	}
	c.expectCleanLog()
}
