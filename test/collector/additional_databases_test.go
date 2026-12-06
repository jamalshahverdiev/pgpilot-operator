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
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

// psqlIn runs a statement in one database of the PostgreSQL container.
func psqlIn(database, sql string) (string, error) {
	return docker("exec", "--env", "PGPASSWORD=superuser-of-the-test", postgresBox,
		"psql", "--host", "127.0.0.1", "--username", "postgres", "--dbname", database, "--no-psqlrc",
		"--tuples-only", "--no-align", "--set", "ON_ERROR_STOP=1", "--command", sql)
}

// databaseWithTable creates a database that holds one table, which no other
// database has: where its statistics turn up is where they were read.
func databaseWithTable(t *testing.T, database, table string) {
	t.Helper()
	if out, err := psql("CREATE DATABASE " + database); err != nil {
		t.Fatalf("create database %s: %v\n%s", database, err, out)
	}
	if out, err := psqlIn(database, fmt.Sprintf(
		"CREATE TABLE %[1]s (id int PRIMARY KEY); INSERT INTO %[1]s SELECT generate_series(1, 100)", table)); err != nil {
		t.Fatalf("create table %s in %s: %v\n%s", table, database, err, out)
	}
}

// often lists built-in metrics at an interval a test can wait for.
func often(names ...string) []pgpilotv1.BuiltinMetric {
	metrics := make([]pgpilotv1.BuiltinMetric, 0, len(names))
	for _, name := range names {
		metrics = append(metrics,
			pgpilotv1.BuiltinMetric{Name: name, Interval: metav1.Duration{Duration: 5 * time.Second}})
	}
	return metrics
}

// tablesOf returns the tables whose statistics the collector exports under a
// dbname.
func tablesOf(got samples, dbname string) []string {
	found := got.find("pgwatch_table_stats_table_size_b", map[string]string{"dbname": dbname})
	tables := make([]string, 0, len(found))
	for _, found := range found {
		tables = append(tables, found.labels["table_name"])
	}
	slices.Sort(tables)
	return tables
}

// seriesOf returns the names of the series under a dbname, without those
// pgwatch exports about itself.
func seriesOf(got samples, dbname string) []string {
	seen := map[string]bool{}
	for _, one := range got {
		if one.labels["dbname"] == dbname {
			seen[one.name] = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// One collector, three databases of one server. What is read through each
// connection is exported under the name of that database and no other: the
// statistics of a table are found only where the table is, the metrics of
// the whole server only under the database of the monitor, and each
// database says for itself that it can be reached.
func TestAdditionalDatabases(t *testing.T) {
	t.Parallel()
	databaseWithTable(t, "several_a", "only_in_a")
	databaseWithTable(t, "several_b", "only_in_b")

	monitor := newMonitor("several", pgpilotv1.MetricsSpec{Preset: "basic"})
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		{
			Name: "b", Database: "several_b",
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats")},
		},
		{
			Name: "a", Database: "several_a", CustomTags: map[string]string{"app": "a", "env": "of-a"},
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats")},
		},
	}
	c := startCollector(t, monitor, nil, defaultSecrets())

	got := c.eventually("samples of three databases", all(
		up("several"), up("several_a"), up("several_b"),
		present(monitor, "pgwatch_db_stats_numbackends", "pgwatch_wal_xlog_location_b"),
		func(got samples) error {
			for dbname, table := range map[string]string{"several_a": "only_in_a", "several_b": "only_in_b"} {
				if tables := tablesOf(got, dbname); !slices.Equal(tables, []string{table}) {
					return fmt.Errorf("table statistics under dbname %s are of %v, want those of %s alone", dbname, tables, table)
				}
			}
			return nil
		},
	))

	if tables := tablesOf(got, "several"); len(tables) != 0 {
		t.Errorf("the database of the monitor exports table statistics it was not asked for: %v", tables)
	}
	// An additional database collects what it lists, and instance_up: none
	// of the preset of spec.metrics, whose metrics of the whole server
	// would be there once more for each database.
	for _, dbname := range []string{"several_a", "several_b"} {
		for _, name := range seriesOf(got, dbname) {
			if name != "pgwatch_instance_up" && !strings.HasPrefix(name, "pgwatch_table_stats_") {
				t.Errorf("series %s under dbname %s was not asked for", name, dbname)
			}
		}
	}
	// The tags of spec.database, the database's own over them, and the
	// namespace of the monitor.
	want := map[string]string{"dbname": "several_a", "env": "of-a", "app": "a", "namespace": monitor.Namespace}
	if len(got.find("pgwatch_table_stats_table_size_b", want)) != 1 {
		t.Errorf("no table statistics with the labels %v; there are: %+v", want,
			got.find("pgwatch_table_stats_table_size_b", map[string]string{"dbname": "several_a"}))
	}
	want = map[string]string{"dbname": "several_b", "env": "collector-test", "namespace": monitor.Namespace}
	if found := got.find("pgwatch_table_stats_table_size_b", want); len(found) != 1 || found[0].labels["app"] != "" {
		t.Errorf("the table statistics of several_b do not carry the tags of spec.database alone: %+v", found)
	}
	c.expectCleanLog()
}

// A monitor with definitions of its own is handed a metrics file, which
// takes the place of the registry inside the image. The built-in metrics of
// the additional databases, and the instance_up the operator gives them,
// have to be in that file: pgwatch skips a name without a definition and
// says nothing.
func TestAdditionalDatabasesNextToMetricsOfTheMonitorsOwn(t *testing.T) {
	t.Parallel()
	databaseWithTable(t, "own_a", "only_in_own_a")

	monitor := newMonitor("own", pgpilotv1.MetricsSpec{
		Custom: []pgpilotv1.MetricDefinition{{
			Name:     "queue_depth",
			Interval: &metav1.Duration{Duration: 5 * time.Second},
			SQLs:     map[string]string{"14": "SELECT (extract(epoch from now()) * 1e9)::int8 AS epoch_ns, 42::int8 AS depth"},
			Gauges:   []string{"*"},
		}},
	})
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{{
		Name: "a", Database: "own_a",
		Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("table_stats")},
	}}
	c := startCollector(t, monitor, nil, defaultSecrets())

	got := c.eventually("built-in metrics next to the monitor's own", all(
		up("own_a"),
		present(monitor, "pgwatch_queue_depth_depth"),
		func(got samples) error {
			if tables := tablesOf(got, "own_a"); !slices.Equal(tables, []string{"only_in_own_a"}) {
				return fmt.Errorf("table statistics under dbname own_a are of %v", tables)
			}
			return nil
		},
	))
	if found := got.find("pgwatch_queue_depth_depth", map[string]string{"dbname": "own_a"}); len(found) != 0 {
		t.Errorf("the metric of spec.metrics is collected from the additional database as well: %+v", found)
	}
	c.expectCleanLog()
}

// pgwatch marks datfrozenxid as a metric of the instance, and keeps such
// metrics, collected more often than every thirty seconds, in a cache
// between the sources of one server. The statement reads current_database():
// with the cache, the age of one database is exported for the other. The
// operator turns the cache off for a collector of several databases.
func TestAdditionalDatabasesEachReadTheirOwnFrozenXID(t *testing.T) {
	t.Parallel()
	databaseWithTable(t, "frozen_old", "t")
	// Transactions pass, and then only one of the two databases is frozen:
	// its age falls far behind the other's.
	const passed = 2000
	if out, err := psqlIn("frozen_old", fmt.Sprintf(`DO $$ BEGIN FOR i IN 1..%d LOOP
		BEGIN INSERT INTO t VALUES (1000 + i); EXCEPTION WHEN OTHERS THEN NULL; END; END LOOP; END $$`, passed)); err != nil {
		t.Fatalf("let transactions pass: %v\n%s", err, out)
	}
	databaseWithTable(t, "frozen_new", "t")
	if out, err := psqlIn("frozen_new", "VACUUM (FREEZE)"); err != nil {
		t.Fatalf("freeze: %v\n%s", err, out)
	}
	ages := func() (int, int) {
		t.Helper()
		out, err := psql("SELECT string_agg(age(datfrozenxid)::text, ' ' ORDER BY datname) FROM pg_database " +
			"WHERE datname IN ('frozen_new', 'frozen_old')")
		var young, old int
		if _, scanErr := fmt.Sscanf(out, "%d %d", &young, &old); err != nil || scanErr != nil {
			t.Fatalf("read the ages: %v %v\n%s", err, scanErr, out)
		}
		return young, old
	}
	if young, old := ages(); old-young < passed/2 {
		t.Fatalf("the two databases are not apart: ages %d and %d", young, old)
	}

	monitor := newMonitor("frozen", pgpilotv1.MetricsSpec{Preset: "basic"})
	for _, name := range []string{"new", "old"} {
		monitor.Spec.AdditionalDatabases = append(monitor.Spec.AdditionalDatabases, pgpilotv1.AdditionalDatabase{
			Name: name, Database: "frozen_" + name,
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: often("datfrozenxid")},
		})
	}
	if args := builder.BuildDeployment(monitor, builder.MergedMetrics{Preset: "basic"},
		builder.PodTemplateVersions{}).Spec.Template.Spec.Containers[0].Args; !slices.Contains(args,
		"--instance-level-cache-max-seconds=0") {
		t.Fatalf("the collector is started without the flag this test is about: %v", args)
	}
	c := startCollector(t, monitor, nil, defaultSecrets())

	age := func(got samples, dbname string) (float64, error) {
		found := got.find("pgwatch_datfrozenxid_datfrozenxid_age", map[string]string{"dbname": dbname})
		if len(found) != 1 {
			return 0, fmt.Errorf("%d samples of the age under dbname %s", len(found), dbname)
		}
		return found[0].value, nil
	}
	apart := func(got samples) error {
		young, err := age(got, "frozen_new")
		if err != nil {
			return err
		}
		old, err := age(got, "frozen_old")
		if err != nil {
			return err
		}
		if old-young < passed/2 {
			return fmt.Errorf("frozen_new is exported with the age %v and frozen_old with %v: one was read for the other",
				young, old)
		}
		return nil
	}
	c.eventually("the age of each database under its own name", apart)
	// And at every look after that, for longer than the cache keeps a
	// value. With the cache each database is right only in the moment both
	// are read at once, and exports what the other one read from then on.
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		got, err := c.scrape()
		if err != nil {
			t.Fatal(err)
		}
		if err := apart(got); err != nil {
			t.Fatal(err)
		}
	}
	c.expectCleanLog()
}

// A metric library listed for additional databases is collected from each of
// them, through its own connection, and from no database that does not list
// it. A column that is NULL and a statement that returns no row are no
// failure of the database: the other series of the metric, and the other
// metrics, are there.
func TestAdditionalDatabasesCollectTheirLibraries(t *testing.T) {
	t.Parallel()
	databaseWithTable(t, "libs_a", "t")
	databaseWithTable(t, "libs_b", "t")
	if out, err := psqlIn("libs_b", "DELETE FROM t WHERE id > 7"); err != nil {
		t.Fatalf("empty the table of libs_b: %v\n%s", err, out)
	}
	// The metric of the library reads the table, which pg_monitor may not.
	for _, database := range []string{"libs_a", "libs_b"} {
		if out, err := psqlIn(database, "GRANT SELECT ON t TO "+monitoringUser); err != nil {
			t.Fatalf("grant in %s: %v\n%s", database, err, out)
		}
	}

	const epoch = "SELECT (extract(epoch from now()) * 1e9)::int8 AS epoch_ns, "
	metric := func(name, columns string) pgpilotv1.MetricDefinition {
		return pgpilotv1.MetricDefinition{
			Name: name, Interval: &metav1.Duration{Duration: 5 * time.Second},
			SQLs: map[string]string{"14": epoch + columns}, Gauges: []string{"*"},
		}
	}
	library := pgpilotv1.PgpilotMetricLibrary{}
	library.Name, library.Namespace = "relations", "collector-test"
	library.Spec.Metrics = []pgpilotv1.MetricDefinition{
		metric("rows_in_t", "(SELECT count(*) FROM t)::int8 AS rows"),
		metric("with_null", "NULL::int8 AS never_set, 1::int8 AS always_set"),
		metric("no_rows", "1::int8 AS value WHERE false"),
	}

	monitor := newMonitor("libs", pgpilotv1.MetricsSpec{Preset: "basic"})
	for _, name := range []string{"a", "b"} {
		monitor.Spec.AdditionalDatabases = append(monitor.Spec.AdditionalDatabases, pgpilotv1.AdditionalDatabase{
			Name: name, Database: "libs_" + name,
			Metrics: pgpilotv1.AdditionalDatabaseMetrics{FromLibraries: []pgpilotv1.LibraryRef{{Name: "relations"}}},
		})
	}
	c := startCollector(t, monitor, []pgpilotv1.PgpilotMetricLibrary{library}, defaultSecrets())

	rows := func(got samples, dbname string, want float64) error {
		found := got.find("pgwatch_rows_in_t_rows", map[string]string{"dbname": dbname})
		if len(found) != 1 || found[0].value != want {
			return fmt.Errorf("pgwatch_rows_in_t_rows under dbname %s is %+v, want %v", dbname, found, want)
		}
		return nil
	}
	got := c.eventually("the metrics of a library from each database that lists it", all(
		up("libs"), up("libs_a"), up("libs_b"),
		func(got samples) error { return rows(got, "libs_a", 100) },
		func(got samples) error { return rows(got, "libs_b", 7) },
		func(got samples) error {
			for _, dbname := range []string{"libs_a", "libs_b"} {
				if len(got.find("pgwatch_with_null_always_set", map[string]string{"dbname": dbname})) != 1 {
					return fmt.Errorf("no pgwatch_with_null_always_set under dbname %s", dbname)
				}
			}
			return nil
		},
	))

	if found := got.find("pgwatch_rows_in_t_rows", map[string]string{"dbname": "libs"}); len(found) != 0 {
		t.Errorf("the database of the monitor, which does not list the library, exports its metric: %+v", found)
	}
	for _, name := range got.names("pgwatch_") {
		if strings.HasPrefix(name, "pgwatch_with_null_never_set") || strings.HasPrefix(name, "pgwatch_no_rows") {
			t.Errorf("series %s: a NULL or no row at all was exported as a value: %+v", name, got.find(name, nil))
		}
	}
	// Each additional database collects the library and instance_up, and
	// nothing of the preset of spec.metrics.
	for _, dbname := range []string{"libs_a", "libs_b"} {
		for _, name := range seriesOf(got, dbname) {
			if name != "pgwatch_instance_up" && !strings.HasPrefix(name, "pgwatch_rows_in_t_") &&
				!strings.HasPrefix(name, "pgwatch_with_null_") {
				t.Errorf("series %s under dbname %s was not asked for", name, dbname)
			}
		}
	}
	c.expectCleanLog()
}
