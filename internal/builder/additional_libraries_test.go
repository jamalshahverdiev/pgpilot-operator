package builder

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	yamlv3 "gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

// definition is a metric of a library; interval 0 names none.
func definition(name, statement string, interval time.Duration) pgpilotv1.MetricDefinition {
	metric := pgpilotv1.MetricDefinition{Name: name, SQLs: map[string]string{"14": statement}}
	if interval > 0 {
		metric.Interval = &metav1.Duration{Duration: interval}
	}
	return metric
}

func libraryOf(name string, metrics ...pgpilotv1.MetricDefinition) pgpilotv1.PgpilotMetricLibrary {
	library := pgpilotv1.PgpilotMetricLibrary{}
	library.Name, library.Namespace = name, testMonitorNS
	library.Spec.Metrics = metrics
	return library
}

func listing(entry pgpilotv1.AdditionalDatabase, libraries ...string) pgpilotv1.AdditionalDatabase {
	for _, name := range libraries {
		entry.Metrics.FromLibraries = append(entry.Metrics.FromLibraries, pgpilotv1.LibraryRef{Name: name})
	}
	return entry
}

func TestLibrariesOf(t *testing.T) {
	monitor := newTestMonitor()
	if got := LibrariesOf(monitor); got != nil {
		t.Errorf("a monitor that lists none: %v", got)
	}
	monitor.Spec.Metrics.FromLibraries = []pgpilotv1.LibraryRef{{Name: "shared"}, {Name: "server"}}
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		listing(additional("b", "two"), "relations", "shared"),
		listing(additional("a", "one"), "queues", "relations"),
		additional("c", "three", builtin("table_stats", time.Minute)),
	}
	if want := []string{"shared", "server", "relations", "queues"}; !slices.Equal(LibrariesOf(monitor), want) {
		t.Errorf("LibrariesOf = %v, want each once in the order they are first named: %v", LibrariesOf(monitor), want)
	}
}

func TestMergeMonitorMetrics(t *testing.T) {
	libraries := []pgpilotv1.PgpilotMetricLibrary{
		// Not in the order anything lists them.
		libraryOf("later", definition("queue_depth", "select 2", 0), definition("only_later", "select 3", time.Hour)),
		libraryOf("earlier", definition("queue_depth", "select 1", 30*time.Second)),
		libraryOf("server", definition("locks", "select 4", 0)),
		libraryOf("not-listed", definition("stray", "select 5", 0)),
	}
	monitor := newTestMonitor()
	monitor.Spec.Metrics = pgpilotv1.MetricsSpec{Preset: "basic", FromLibraries: []pgpilotv1.LibraryRef{{Name: "server"}}}

	// Without additional databases it is what it always was.
	plain := MergeMonitorMetrics(monitor, libraries)
	if want := MergeMetrics(monitor.Spec.Metrics, libraries[2:3]); !reflect.DeepEqual(plain, want) {
		t.Errorf("a monitor of one database is merged to\n%+v\nwant\n%+v", plain, want)
	}

	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		listing(additional("app", "one"), "earlier", "later", "gone"),
		additional("plain", "two", builtin("table_stats", time.Minute)),
	}
	merged := MergeMonitorMetrics(monitor, libraries)
	if !reflect.DeepEqual(merged.Definitions, plain.Definitions) || !reflect.DeepEqual(merged.Intervals, plain.Intervals) ||
		merged.Preset != "basic" {
		t.Errorf("the libraries of an additional database changed what spec.metrics comes to: %+v", merged)
	}
	if len(merged.Additional) != 1 {
		t.Fatalf("merged for %d additional databases, want the one that lists libraries: %v",
			len(merged.Additional), merged.Additional)
	}
	app := merged.Additional["app"]
	// Of two libraries the later one, whole: its statement, and that it
	// names no interval.
	if got := app.Definitions["queue_depth"].SQLs[14]; got != "select 2" {
		t.Errorf("queue_depth is %q, want the statement of the library listed later", got)
	}
	if want := map[string]int{"queue_depth": 60, "only_later": 3600}; !reflect.DeepEqual(app.Intervals, want) {
		t.Errorf("intervals %v, want %v", app.Intervals, want)
	}
	if !app.IntervalUnset["queue_depth"] || app.IntervalUnset["only_later"] {
		t.Errorf("which of the metrics name no interval: %v", app.IntervalUnset)
	}
	if _, has := app.Definitions["stray"]; has || len(app.Definitions) != 2 {
		t.Errorf("definitions of a library the database does not list: %v", app.Definitions)
	}
}

func TestAdditionalDatabases_TheMetricsOfTheirLibraries(t *testing.T) {
	libraries := []pgpilotv1.PgpilotMetricLibrary{libraryOf("relations",
		definition("bloat", "select 1", 10*time.Minute),
		definition("unset", "select 2", 0),
		// Two that the entry also lists with an interval of its own.
		definition("kept", "select 3", 0),
		definition("replaced", "select 4", 20*time.Second),
	)}
	monitor := newTestMonitor()
	monitor.Spec.Metrics = pgpilotv1.MetricsSpec{Preset: "basic"}
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		listing(additional("both", "one", builtin("table_stats", 5*time.Minute), builtin("kept", time.Hour),
			builtin("replaced", time.Hour)), "relations"),
		listing(additional("libraries", "two"), "relations"),
	}
	merged := MergeMonitorMetrics(monitor, libraries)
	if err := ValidateAdditionalDatabases(monitor, merged); err != nil {
		t.Fatalf("refused: %v", err)
	}
	sources := rawSources(t, monitor, merged)

	both, _ := sources[1]["custom_metrics"].(map[string]any)
	// A definition that names no interval keeps the one of the list; one
	// that names one is collected at its own.
	if want := map[string]any{
		"instance_up": 60.0, "table_stats": 300.0, "bloat": 600.0, "unset": 60.0, "kept": 3600.0, "replaced": 20.0,
	}; !reflect.DeepEqual(both, want) {
		t.Errorf("a database with built-in metrics and a library collects\n%v\nwant\n%v", both, want)
	}
	only, _ := sources[2]["custom_metrics"].(map[string]any)
	if want := map[string]any{
		"instance_up": 60.0, "bloat": 600.0, "unset": 60.0, "kept": 60.0, "replaced": 20.0,
	}; !reflect.DeepEqual(only, want) {
		t.Errorf("a database with a library alone collects\n%v\nwant\n%v", only, want)
	}
	// And spec.database none of it.
	if sources[0]["preset_metrics"] != "basic" || sources[0]["custom_metrics"] != nil {
		t.Errorf("the source of spec.database: %v", sources[0])
	}

	// The definitions are in the one file of the collector, next to the
	// built-in ones the databases ask for by name.
	if !NeedsMetricsFile(merged) {
		t.Fatal("no metrics file for definitions of an additional database")
	}
	config, hash, err := BuildConfigMap(monitor, merged)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Metrics map[string]struct {
			SQLs map[int]string `yaml:"sqls"`
		} `yaml:"metrics"`
		Presets map[string]any `yaml:"presets"`
	}
	if err := yamlv3.Unmarshal([]byte(config.Data[MetricsKey]), &file); err != nil {
		t.Fatal(err)
	}
	for name, statement := range map[string]string{"bloat": "select 1", "kept": "select 3"} {
		if file.Metrics[name].SQLs[14] != statement {
			t.Errorf("metrics.yaml defines %s as %v", name, file.Metrics[name].SQLs)
		}
	}
	for _, name := range []string{"table_stats", InstanceUpMetric, "db_stats"} {
		if len(file.Metrics[name].SQLs) == 0 {
			t.Errorf("metrics.yaml has no built-in definition of %s", name)
		}
	}
	// spec.database names its preset, which pgwatch then looks for in the file.
	if _, has := file.Presets["basic"]; !has {
		t.Error("metrics.yaml has no preset basic for the source that names it")
	}
	if args := buildArgs(monitor, merged); !slices.Contains(args, "--metrics") {
		t.Errorf("the collector is not pointed at the file: %v", args)
	}

	// A change of the library is a change of the configuration.
	libraries[0].Spec.Metrics[0].SQLs["14"] = "select 100"
	if _, changed, _ := BuildConfigMap(monitor, MergeMonitorMetrics(monitor, libraries)); changed == hash {
		t.Error("another statement in the library of an additional database leaves the hash as it was")
	}
}

// What MergeMetrics returns knows nothing of the additional databases.
// Rendered from it, a database would lose the metrics of its libraries and
// nobody would be told.
func TestBuildConfigMap_RefusesLibrariesThatWereNotResolved(t *testing.T) {
	monitor := newTestMonitor()
	monitor.Spec.Metrics = pgpilotv1.MetricsSpec{Preset: "basic"}
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{listing(additional("app", "one"), "relations")}
	_, _, err := BuildConfigMap(monitor, MergeMetrics(monitor.Spec.Metrics, nil))
	if err == nil || !strings.Contains(err.Error(), `the libraries of the additional database "app" were not resolved`) {
		t.Errorf("BuildConfigMap: %v", err)
	}
	if _, _, err := BuildConfigMap(monitor, MergeMonitorMetrics(monitor, nil)); err != nil {
		t.Errorf("with the monitor merged as a whole: %v", err)
	}
}

func TestValidateAdditionalDatabases_OneDefinitionForAName(t *testing.T) {
	const oneDefinition = "; a collector has one definition for a name"
	relations := libraryOf("relations", definition("bloat", "select 1", 0))
	otherBloat := libraryOf("other", definition("bloat", "select 2", 0))
	sameBloat := libraryOf("same", definition("bloat", "select 1", time.Hour))
	ownTableStats := libraryOf("tables", definition("table_stats", "select 3", 0))
	ownUp := libraryOf("up", definition(InstanceUpMetric, "select 4", 0))
	libraries := []pgpilotv1.PgpilotMetricLibrary{relations, otherBloat, sameBloat, ownTableStats, ownUp}

	for name, c := range map[string]struct {
		metrics   pgpilotv1.MetricsSpec
		databases []pgpilotv1.AdditionalDatabase
		want      []string
	}{
		"a library for one database": {
			metrics:   pgpilotv1.MetricsSpec{Preset: "basic"},
			databases: []pgpilotv1.AdditionalDatabase{listing(additional("a", "one"), "relations")},
		},
		"the same library for spec.database and two more": {
			metrics: pgpilotv1.MetricsSpec{FromLibraries: []pgpilotv1.LibraryRef{{Name: "relations"}}},
			databases: []pgpilotv1.AdditionalDatabase{
				listing(additional("a", "one"), "relations"), listing(additional("b", "two"), "relations"),
			},
		},
		// How often is each database's own to say: the statement is one.
		"the same statement from two libraries, at two intervals": {
			metrics: pgpilotv1.MetricsSpec{Preset: "basic"},
			databases: []pgpilotv1.AdditionalDatabase{
				listing(additional("a", "one"), "relations"), listing(additional("b", "two"), "same"),
			},
		},
		"a name under builtin that the library of the database defines": {
			metrics: pgpilotv1.MetricsSpec{Preset: "basic"},
			databases: []pgpilotv1.AdditionalDatabase{
				listing(additional("a", "one", builtin("bloat", time.Hour)), "relations"),
			},
		},
		"two statements under one name": {
			metrics: pgpilotv1.MetricsSpec{Preset: "basic"},
			databases: []pgpilotv1.AdditionalDatabase{
				listing(additional("b", "two"), "other"), listing(additional("a", "one"), "relations"),
			},
			want: []string{`metric "bloat" is defined in one way for additional database "a" and in another for ` +
				`additional database "b"` + oneDefinition},
		},
		"two statements under one name, one of them for spec.database": {
			metrics:   pgpilotv1.MetricsSpec{FromLibraries: []pgpilotv1.LibraryRef{{Name: "other"}}},
			databases: []pgpilotv1.AdditionalDatabase{listing(additional("a", "one"), "relations")},
			want: []string{`metric "bloat" is defined in one way for spec.database and in another for ` +
				`additional database "a"` + oneDefinition},
		},
		"a definition of one database under a built-in name another one lists": {
			metrics: pgpilotv1.MetricsSpec{Preset: "basic"},
			databases: []pgpilotv1.AdditionalDatabase{
				listing(additional("a", "one"), "tables"), additional("b", "two", builtin("table_stats", time.Minute)),
			},
			want: []string{`metric "table_stats" is defined for additional database "a" and is asked for as the ` +
				`built-in metric by additional database "b"` + oneDefinition},
		},
		"a definition of an additional database under a name of the preset of spec.metrics": {
			metrics:   pgpilotv1.MetricsSpec{Preset: "exhaustive"},
			databases: []pgpilotv1.AdditionalDatabase{listing(additional("a", "one"), "tables")},
			want: []string{`metric "table_stats" is defined for additional database "a" and is asked for as the ` +
				`built-in metric by spec.database` + oneDefinition},
		},
		// Also where no entry lists the name: the operator has it collected
		// from every additional database.
		"instance_up of spec.metrics' own": {
			metrics:   pgpilotv1.MetricsSpec{Custom: []pgpilotv1.MetricDefinition{definition(InstanceUpMetric, "select 5", 0)}},
			databases: []pgpilotv1.AdditionalDatabase{additional("a", "one", builtin("table_stats", time.Minute))},
			want: []string{`metric "instance_up" is defined for spec.database and is asked for as the ` +
				`built-in metric by additional database "a"` + oneDefinition},
		},
		// The operator gives every additional database instance_up.
		"instance_up of one's own next to the one the operator adds": {
			metrics: pgpilotv1.MetricsSpec{FromLibraries: []pgpilotv1.LibraryRef{{Name: "relations"}}},
			databases: []pgpilotv1.AdditionalDatabase{
				listing(additional("a", "one"), "up"), additional("b", "two", builtin("table_stats", time.Minute)),
			},
			want: []string{`metric "instance_up" is defined for additional database "a" and is asked for as the ` +
				`built-in metric by additional database "b"` + oneDefinition},
		},
	} {
		monitor := newTestMonitor()
		monitor.Spec.Metrics = c.metrics
		monitor.Spec.AdditionalDatabases = c.databases
		var got []string
		if err := ValidateAdditionalDatabases(monitor, MergeMonitorMetrics(monitor, libraries)); err != nil {
			invalid := &InvalidMetricsError{}
			if !errors.As(err, &invalid) {
				t.Fatalf("%s: %v", name, err)
			}
			got = invalid.Problems
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\n%s\nwant:\n%s", name, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
}

// A monitor of one database may give a metric of its preset a statement of
// its own, as it always could: there is no second database to mean the
// built-in one.
func TestValidateAdditionalDatabases_SaysNothingAboutAMonitorOfOneDatabase(t *testing.T) {
	monitor := newTestMonitor()
	monitor.Spec.Metrics = pgpilotv1.MetricsSpec{
		Preset: "exhaustive",
		Custom: []pgpilotv1.MetricDefinition{definition("table_stats", "select 1", 0)},
	}
	if err := ValidateAdditionalDatabases(monitor, MergeMonitorMetrics(monitor, nil)); err != nil {
		t.Errorf("refused: %v", err)
	}
}
