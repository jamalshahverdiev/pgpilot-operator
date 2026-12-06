package builder

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	yamlv3 "gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

func builtin(name string, interval time.Duration) pgpilotv1.BuiltinMetric {
	return pgpilotv1.BuiltinMetric{Name: name, Interval: metav1.Duration{Duration: interval}}
}

func additional(name, database string, metrics ...pgpilotv1.BuiltinMetric) pgpilotv1.AdditionalDatabase {
	return pgpilotv1.AdditionalDatabase{
		Name: name, Database: database,
		Metrics: pgpilotv1.AdditionalDatabaseMetrics{Builtin: metrics},
	}
}

// withDatabases is the test monitor with two more databases, listed against
// the order of their names.
func withDatabases(monitor *pgpilotv1.PgpilotMonitor) *pgpilotv1.PgpilotMonitor {
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		additional("app-b", "application_b", builtin("table_stats", 10*time.Minute)),
		additional("app-a", "application_a",
			builtin("table_stats", 5*time.Minute), builtin("index_stats", 15*time.Minute)),
	}
	return monitor
}

// rawSources parses sources.yaml without the builder's own type: the keys
// are read as they are written.
func rawSources(t *testing.T, monitor *pgpilotv1.PgpilotMonitor, merged MergedMetrics) []map[string]any {
	t.Helper()
	config, _, err := BuildConfigMap(monitor, merged)
	if err != nil {
		t.Fatalf("BuildConfigMap: %v", err)
	}
	var sources []map[string]any
	if err := yaml.Unmarshal([]byte(config.Data[SourcesKey]), &sources); err != nil {
		t.Fatalf("sources.yaml is not a list of sources: %v\n%s", err, config.Data[SourcesKey])
	}
	return sources
}

func TestSourceName(t *testing.T) {
	if got := SourceName("pg1", "app-a"); got != "pg1_app-a" {
		t.Errorf("SourceName = %q, want pg1_app-a", got)
	}
}

func TestAdditionalDatabases_EachIsASourceOfItsOwn(t *testing.T) {
	monitor := withDatabases(tlsMonitor())
	monitor.Spec.Database.CustomTags = map[string]string{"env": "test", "tier": "gold"}
	monitor.Spec.AdditionalDatabases[1].CustomTags = map[string]string{"app": "a", "tier": "silver"}
	sources := rawSources(t, monitor, MergedMetrics{Preset: "exhaustive"})

	if len(sources) != 3 {
		t.Fatalf("%d sources, want the database of the monitor and two more:\n%v", len(sources), sources)
	}
	primary := rawSource(t, tlsMonitor(), MergedMetrics{Preset: "exhaustive"})
	primary["custom_tags"] = map[string]any{"env": "test", "tier": "gold", "namespace": testMonitorNS}
	if !reflect.DeepEqual(sources[0], primary) {
		t.Errorf("the source of spec.database is\n%v\nand without additional databases it is\n%v", sources[0], primary)
	}
	connStr, _ := primary["conn_str"].(string)
	if strings.Count(connStr, "/mydb?") != 1 {
		t.Fatalf("the connection string of the test monitor is %q", connStr)
	}

	want := []map[string]any{
		{
			"name":           testMonitorName + "_app-a",
			"conn_str":       strings.Replace(connStr, "/mydb?", "/application_a?", 1),
			"kind":           "postgres",
			"is_enabled":     true,
			"custom_metrics": map[string]any{"table_stats": 300.0, "index_stats": 900.0, "instance_up": 60.0},
			"custom_tags": map[string]any{
				"env": "test", "tier": "silver", "app": "a", "namespace": testMonitorNS,
			},
		},
		{
			"name":           testMonitorName + "_app-b",
			"conn_str":       strings.Replace(connStr, "/mydb?", "/application_b?", 1),
			"kind":           "postgres",
			"is_enabled":     true,
			"custom_metrics": map[string]any{"table_stats": 600.0, "instance_up": 60.0},
			"custom_tags":    map[string]any{"env": "test", "tier": "gold", "namespace": testMonitorNS},
		},
	}
	// In the order of their names, with every key: a preset_metrics on one
	// of them would bring the metrics of the whole server along.
	for i, source := range sources[1:] {
		if !reflect.DeepEqual(source, want[i]) {
			t.Errorf("additional source %d is\n%v\nwant\n%v", i, source, want[i])
		}
	}
}

func TestAdditionalDatabases_TheNamespaceTagIsTheOperators(t *testing.T) {
	monitor := withDatabases(newTestMonitor())
	monitor.Spec.AdditionalDatabases[0].CustomTags = map[string]string{NamespaceTag: "somewhere-else"}
	for _, source := range rawSources(t, monitor, MergedMetrics{Preset: "basic"}) {
		tags, _ := source["custom_tags"].(map[string]any)
		if tags[NamespaceTag] != testMonitorNS {
			t.Errorf("source %v carries the namespace %v, want %s", source["name"], tags[NamespaceTag], testMonitorNS)
		}
	}
}

func TestAdditionalDatabases_InstanceUp(t *testing.T) {
	monitor := newTestMonitor()
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		additional("own", "one", builtin("table_stats", time.Minute), builtin(InstanceUpMetric, 15*time.Second)),
		additional("given", "two", builtin("table_stats", 1500*time.Millisecond)),
	}
	sources := rawSources(t, monitor, MergedMetrics{Preset: "basic"})
	given, _ := sources[1]["custom_metrics"].(map[string]any)
	own, _ := sources[2]["custom_metrics"].(map[string]any)
	if want := map[string]any{"table_stats": 1.0, "instance_up": 60.0}; !reflect.DeepEqual(given, want) {
		t.Errorf("a database that does not list instance_up collects %v, want %v", given, want)
	}
	if want := map[string]any{"table_stats": 60.0, "instance_up": 15.0}; !reflect.DeepEqual(own, want) {
		t.Errorf("a database that lists instance_up collects %v, want it at its own interval: %v", own, want)
	}
	// The name is one of the registry, and not one pgwatch shares between
	// the databases of a server.
	registry, err := loadBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if _, known := registry.metrics[InstanceUpMetric]; !known || registry.instanceLevel[InstanceUpMetric] {
		t.Errorf("the registry of pgwatch %s has no %s to collect for each database", PgwatchVersion, InstanceUpMetric)
	}
}

func TestAdditionalDatabases_ADatabaseNameIsEscaped(t *testing.T) {
	monitor := newTestMonitor()
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		additional("odd", "sales #1?", builtin("table_stats", time.Minute)),
	}
	connStr, _ := rawSources(t, monitor, MergedMetrics{Preset: "basic"})[1]["conn_str"].(string)
	if want := "postgresql://pg.example.com:5432/sales%20%231%3F?sslmode=require"; connStr != want {
		t.Errorf("conn_str = %q, want %q", connStr, want)
	}
}

// Moving an entry in the list is not a change of the collector: the hash of
// the configuration names the ConfigMap and is on the pod template.
func TestAdditionalDatabases_TheirOrderChangesNothing(t *testing.T) {
	merged := MergedMetrics{Preset: "exhaustive"}
	listed := withDatabases(newTestMonitor())
	reversed := withDatabases(newTestMonitor())
	slices.Reverse(reversed.Spec.AdditionalDatabases)
	slices.Reverse(reversed.Spec.AdditionalDatabases[0].Metrics.Builtin)

	one, hashOfOne, err := BuildConfigMap(listed, merged)
	if err != nil {
		t.Fatal(err)
	}
	other, hashOfOther, err := BuildConfigMap(reversed, merged)
	if err != nil {
		t.Fatal(err)
	}
	if hashOfOne != hashOfOther || !maps.Equal(one.Data, other.Data) {
		t.Errorf("the order of the additional databases changes the configuration:\n%s\n%s",
			one.Data[SourcesKey], other.Data[SourcesKey])
	}
	if listed.Spec.AdditionalDatabases[0].Name != "app-b" {
		t.Error("rendering sorted the list of the monitor itself")
	}
	versions := PodTemplateVersions{Config: hashOfOne}
	if !reflect.DeepEqual(BuildDeployment(listed, merged, versions), BuildDeployment(reversed, merged, versions)) {
		t.Error("the order of the additional databases changes the Deployment")
	}

	changed := withDatabases(newTestMonitor())
	changed.Spec.AdditionalDatabases[0].Metrics.Builtin[0].Interval.Duration = time.Hour
	if _, hash, _ := BuildConfigMap(changed, merged); hash == hashOfOne {
		t.Error("another interval of an additional database leaves the hash as it was")
	}
	removed := withDatabases(newTestMonitor())
	removed.Spec.AdditionalDatabases = removed.Spec.AdditionalDatabases[:1]
	if _, hash, _ := BuildConfigMap(removed, merged); hash == hashOfOne {
		t.Error("a database less leaves the hash as it was")
	}
}

func TestAdditionalDatabases_AnEmptyListIsNoList(t *testing.T) {
	merged := MergedMetrics{Preset: "exhaustive"}
	without, hashWithout, err := BuildConfigMap(newTestMonitor(), merged)
	if err != nil {
		t.Fatal(err)
	}
	empty := newTestMonitor()
	empty.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{}
	with, hashWith, err := BuildConfigMap(empty, merged)
	if err != nil {
		t.Fatal(err)
	}
	if hashWith != hashWithout || !maps.Equal(with.Data, without.Data) {
		t.Error("an empty list of additional databases changes the configuration")
	}
	if !reflect.DeepEqual(buildArgs(empty, merged), buildArgs(newTestMonitor(), merged)) {
		t.Error("an empty list of additional databases changes the arguments of the collector")
	}
}

// A collector has one registry. With --metrics it is the file, and nothing
// of the registry inside the image: an additional database lists built-in
// metrics by name, and the operator gives it instance_up, so the file has to
// hold the built-in definitions whenever there is a file.
func TestAdditionalDatabases_TheMetricsFileHoldsTheBuiltinRegistry(t *testing.T) {
	own := MergedMetrics{
		Intervals:   map[string]int{"queue_depth": 30},
		Definitions: map[string]MetricDef{"queue_depth": {SQLs: map[int]string{14: "select 1 as depth"}}},
	}
	metricsOf := func(t *testing.T, monitor *pgpilotv1.PgpilotMonitor) map[string]any {
		t.Helper()
		config, _, err := BuildConfigMap(monitor, own)
		if err != nil {
			t.Fatal(err)
		}
		var file struct {
			Metrics map[string]any `yaml:"metrics"`
		}
		if err := yamlv3.Unmarshal([]byte(config.Data[MetricsKey]), &file); err != nil {
			t.Fatal(err)
		}
		return file.Metrics
	}

	alone := metricsOf(t, newTestMonitor())
	if _, has := alone["table_stats"]; has || len(alone) != 1 {
		t.Fatalf("a monitor of one database with a metric of its own gets %d definitions, want its own", len(alone))
	}
	with := metricsOf(t, withDatabases(newTestMonitor()))
	for _, name := range []string{"queue_depth", "table_stats", "index_stats", InstanceUpMetric} {
		if _, has := with[name]; !has {
			t.Errorf("metrics.yaml of a monitor with additional databases has no definition of %s", name)
		}
	}
	registry, err := loadBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(with) != len(registry.metrics)+1 {
		t.Errorf("metrics.yaml holds %d definitions, want the %d of the registry and the monitor's one",
			len(with), len(registry.metrics))
	}
}

func TestAdditionalDatabases_BuiltinMetricsAloneNeedNoMetricsFile(t *testing.T) {
	merged := MergedMetrics{Preset: "exhaustive"}
	monitor := withDatabases(newTestMonitor())
	config, _, err := BuildConfigMap(monitor, merged)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := config.Data[MetricsKey]; has {
		t.Error("a monitor without definitions of its own got a metrics.yaml: it runs on the registry of its image")
	}
	if args := buildArgs(monitor, merged); slices.Contains(args, "--metrics") {
		t.Errorf("the collector is pointed at a metrics file there is not: %v", args)
	}
}

// pgwatch keeps what it calls instance-level metrics in a cache whose key
// has no database in it (internal/reaper/database.go, cacheKey, of pgwatch
// 6.2.0). datfrozenxid is marked so, and reads current_database().
func TestAdditionalDatabases_TheInstanceLevelCacheIsOff(t *testing.T) {
	merged := MergedMetrics{Preset: "exhaustive"}
	const off = "--instance-level-cache-max-seconds=0"
	if args := buildArgs(newTestMonitor(), merged); slices.Contains(args, off) {
		t.Errorf("a monitor of one database is started with %s: that replaces the pod of every monitor", off)
	}
	args := buildArgs(withDatabases(newTestMonitor()), merged)
	count := 0
	for _, arg := range args {
		if arg == off {
			count++
		}
	}
	if count != 1 {
		t.Errorf("the collector of several databases is started with %v, want %s once", args, off)
	}

	registry, err := loadBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for name, shows := range perDatabaseInstanceLevel {
		var definition struct {
			SQLs map[int]string `yaml:"sqls"`
		}
		node, known := registry.metrics[name]
		if !known || !registry.instanceLevel[name] {
			t.Errorf("%s is no instance-level metric of pgwatch %s any more: take it off the list", name, PgwatchVersion)
			continue
		}
		if err := node.Decode(&definition); err != nil {
			t.Fatal(err)
		}
		for version, statement := range definition.SQLs {
			if !strings.Contains(statement, shows) {
				t.Errorf("%s for PostgreSQL %d no longer reads %s: is it a metric of the server now?", name, version, shows)
			}
		}
	}
	// And the other way round: a metric marked instance-level that reads the
	// current database or its catalog of relations, and is not on the list,
	// would be announced as one of the whole server.
	for name := range registry.instanceLevel {
		var definition struct {
			SQLs map[int]string `yaml:"sqls"`
		}
		if err := registry.metrics[name].Decode(&definition); err != nil {
			t.Fatal(err)
		}
		for _, statement := range definition.SQLs {
			_, listed := perDatabaseInstanceLevel[name]
			if !listed && (strings.Contains(statement, "current_database()") || strings.Contains(statement, "pg_class")) {
				t.Errorf("%s is marked instance-level and answers for the database it is asked in: put it on the list", name)
				break
			}
		}
	}
}

// The source of an additional database is that of spec.database in all but
// the database: also where the server does not listen on the default port.
func TestAdditionalDatabases_KeepThePortOfTheServer(t *testing.T) {
	monitor := withDatabases(newTestMonitor())
	monitor.Spec.Database.Port = 6543
	monitor.Spec.Database.SSLMode = pgpilotv1.SSLModeVerifyFull
	for _, source := range rawSources(t, monitor, MergedMetrics{Preset: "basic"}) {
		connStr, _ := source["conn_str"].(string)
		if !strings.HasPrefix(connStr, "postgresql://pg.example.com:6543/") || !strings.HasSuffix(connStr, "?sslmode=verify-full") {
			t.Errorf("source %v connects with %q", source["name"], connStr)
		}
	}
}

// A preset, definitions of the monitor's own and additional databases: the
// source of spec.database is what it is without the databases, the preset
// written out next to the monitor's metrics, and the one metrics file serves
// them all.
func TestAdditionalDatabases_NextToAPresetAndMetricsOfTheMonitorsOwn(t *testing.T) {
	merged := MergedMetrics{
		Preset:      "basic",
		Intervals:   map[string]int{"queue_depth": 30},
		Definitions: map[string]MetricDef{"queue_depth": {SQLs: map[int]string{14: "select 1 as depth"}}},
	}
	alone := rawSource(t, newTestMonitor(), merged)
	sources := rawSources(t, withDatabases(newTestMonitor()), merged)
	if len(sources) != 3 || !reflect.DeepEqual(sources[0], alone) {
		t.Fatalf("the source of spec.database is\n%v\nand without additional databases\n%v", sources[0], alone)
	}
	own, _ := sources[0]["custom_metrics"].(map[string]any)
	if own["queue_depth"] != 30.0 || own["db_stats"] != 60.0 || sources[0]["preset_metrics"] != nil {
		t.Errorf("spec.database does not collect its preset next to its own metric: %v", sources[0])
	}
	for _, source := range sources[1:] {
		metrics, _ := source["custom_metrics"].(map[string]any)
		if _, has := metrics["queue_depth"]; has || metrics["db_stats"] != nil {
			t.Errorf("an additional database collects the metrics of spec.metrics: %v", metrics)
		}
	}
	withFile, _, err := BuildConfigMap(withDatabases(newTestMonitor()), merged)
	if err != nil {
		t.Fatal(err)
	}
	withoutDatabases, _, err := BuildConfigMap(newTestMonitor(), merged)
	if err != nil {
		t.Fatal(err)
	}
	// The registry was in the file for the preset already.
	if withFile.Data[MetricsKey] != withoutDatabases.Data[MetricsKey] {
		t.Error("additional databases change the metrics file of a monitor with a preset and metrics of its own")
	}
}

func TestSharedStorageNames(t *testing.T) {
	monitor := newTestMonitor()
	if got := SharedStorageNames(monitor, MergedMetrics{}); got != nil {
		t.Errorf("a monitor without additional databases: %v", got)
	}
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		additional("b", "two", builtin("table_stats", time.Minute), builtin("index_stats", time.Minute)),
		additional("a", "one", builtin("table_stats_approx", time.Minute), builtin("reco_nested_views", time.Hour),
			builtin("table_stats", time.Minute), builtin("reco_drop_index", time.Hour)),
		// A definition of the database's own is stored under its own name.
		listing(additional("c", "three", builtin("table_stats", time.Minute)), "tables"),
	}
	libraries := []pgpilotv1.PgpilotMetricLibrary{libraryOf("tables", definition("table_stats_approx", "select 1", 0))}
	want := []SharedStorageName{
		{Database: "a", StorageName: "recommendations", Metrics: []string{"reco_drop_index", "reco_nested_views"}},
		{Database: "a", StorageName: "table_stats", Metrics: []string{"table_stats", "table_stats_approx"}},
	}
	got := SharedStorageNames(monitor, MergeMonitorMetrics(monitor, libraries))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SharedStorageNames = %+v, want %+v", got, want)
	}
}

func TestValidateAdditionalDatabases(t *testing.T) {
	own := MergedMetrics{Definitions: map[string]MetricDef{"index_stats": {SQLs: map[int]string{14: "select 1"}}}}
	problemsOf := func(merged MergedMetrics, databases ...pgpilotv1.AdditionalDatabase) []string {
		monitor := newTestMonitor()
		monitor.Spec.AdditionalDatabases = databases
		err := ValidateAdditionalDatabases(monitor, merged)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrInvalidMetric) {
			t.Fatalf("the error is no ErrInvalidMetric: %v", err)
		}
		var invalid *InvalidMetricsError
		if !errors.As(err, &invalid) {
			t.Fatalf("the error is no *InvalidMetricsError: %v", err)
		}
		return invalid.Problems
	}

	if got := problemsOf(MergedMetrics{}); got != nil {
		t.Errorf("a monitor without additional databases: %v", got)
	}
	if got := problemsOf(own, additional("a", "one",
		builtin("table_stats", time.Second), builtin(InstanceUpMetric, time.Hour), builtin("wal", time.Minute))); got != nil {
		t.Errorf("metrics of the registry are refused: %v", got)
	}

	got := problemsOf(own,
		additional("second", "two", builtin("table_stats", 500*time.Millisecond), builtin("pgbouncer_stats", time.Minute)),
		additional("first", "one",
			builtin("tabel_stats", time.Minute), builtin("index_stats", time.Minute), builtin("pgpool_stats", time.Minute)),
	)
	want := []string{
		`additional database "first": "tabel_stats" is not a metric of pgwatch ` + PgwatchVersion,
		`additional database "first": "pgpool_stats" is a pgwatch metric for pgpool sources, not for a PostgreSQL database`,
		`additional database "second": "table_stats" has the interval 500ms, below the minimum of 1s`,
		`additional database "second": "pgbouncer_stats" is a pgwatch metric for pgbouncer sources, ` +
			`not for a PostgreSQL database`,
		// After what is wrong with a name, the names that stand for two
		// things, in their order.
		`metric "index_stats" is defined for spec.database and is asked for as the built-in metric by ` +
			`additional database "first"; a collector has one definition for a name`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Every metric the presets for connection poolers list is told as one of
// theirs: none of them is in a preset for PostgreSQL.
func TestOtherSourceKind(t *testing.T) {
	registry, err := loadBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	poolers := 0
	for name := range registry.metrics {
		kind := registry.otherSourceKind(name)
		if kind == "" {
			continue
		}
		poolers++
		for _, preset := range registry.usablePresets() {
			if _, listed := registry.presets[preset].Metrics[name]; listed {
				t.Errorf("%s is told as a metric for %s sources, and the preset %s for PostgreSQL lists it", name, kind, preset)
			}
		}
	}
	if poolers == 0 {
		t.Errorf("no metric of pgwatch %s is told as one for a connection pooler", PgwatchVersion)
	}
}

func TestServerLevelMetrics(t *testing.T) {
	monitor := newTestMonitor()
	if got := ServerLevelMetrics(monitor); got != nil {
		t.Errorf("a monitor without additional databases: %v", got)
	}
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		additional("b", "two", builtin("wal", time.Minute), builtin("table_stats", time.Minute),
			builtin("bgwriter", time.Minute)),
		additional("a", "one", builtin("datfrozenxid", time.Minute), builtin("replication", time.Minute),
			builtin("no_such_metric", time.Minute), builtin("buffercache_by_type", time.Minute)),
	}
	want := []ServerLevelMetric{{"a", "replication"}, {"b", "bgwriter"}, {"b", "wal"}}
	if got := ServerLevelMetrics(monitor); !slices.Equal(got, want) {
		t.Errorf("ServerLevelMetrics = %v, want %v", got, want)
	}
}

func TestBuiltinFromAnotherRelease(t *testing.T) {
	own := MergedMetrics{Definitions: map[string]MetricDef{"queue_depth": {}}}
	for name, c := range map[string]struct {
		tag       string
		databases bool
		merged    MergedMetrics
		want      bool
	}{
		"an image of its own and no metrics file": {tag: "5.1.0", databases: true, want: true},
		"the image of the operator":               {databases: true},
		"the release of the operator, named":      {tag: PgwatchVersion, databases: true},
		"a metrics file holds the registry":       {tag: "5.1.0", databases: true, merged: own},
		"no additional databases":                 {tag: "5.1.0"},
	} {
		monitor := newTestMonitor()
		monitor.Spec.Image.Tag = c.tag
		if c.databases {
			withDatabases(monitor)
		}
		if got := BuiltinFromAnotherRelease(monitor, c.merged); got != c.want {
			t.Errorf("%s: BuiltinFromAnotherRelease = %v, want %v", name, got, c.want)
		}
	}
}

// The guide names the metrics an additional database usually lists, with the
// interval the presets collect them at. Each is a metric of the registry
// that answers for the database it is asked in, and the interval is that of
// the preset exhaustive, or the row is of a release that is gone.
func TestDocs_TheMetricsTheGuideListsForAnAdditionalDatabase(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "several-databases.md"))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := loadBuiltinRegistry()
	if err != nil {
		t.Fatal(err)
	}
	inSeconds := map[string]int{"1m": 60, "2m": 120, "3m": 180, "5m": 300, "10m": 600, "15m": 900, "1h": 3600}
	rows := regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\| [^|]+ \\| ([0-9a-z]*) ?\\|$").FindAllStringSubmatch(string(guide), -1)
	if len(rows) < 8 {
		t.Fatalf("docs/several-databases.md lists %d metrics in its table, want the table that was there", len(rows))
	}
	for _, row := range rows {
		name, interval := row[1], row[2]
		if _, known := registry.metrics[name]; !known {
			t.Errorf("the guide lists %s, which is no metric of pgwatch %s", name, PgwatchVersion)
			continue
		}
		if registry.instanceLevel[name] || registry.otherSourceKind(name) != "" {
			t.Errorf("the guide lists %s for an additional database, and it is a metric of the whole server or of a pooler", name)
		}
		seconds, written := inSeconds[interval]
		if !written {
			t.Errorf("the guide gives %s the interval %q, which this test cannot read", name, interval)
			continue
		}
		if registry.presets["exhaustive"].Metrics[name] != seconds {
			t.Errorf("the guide says the presets collect %s every %s; exhaustive collects it every %d seconds",
				name, interval, registry.presets["exhaustive"].Metrics[name])
		}
	}
}
