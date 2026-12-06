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

package builder

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

const (
	// InstanceUpMetric is the metric whose series says that a database can
	// be reached. pgwatch writes the 0 of a database it cannot connect to by
	// itself, and the 1 only for a source that lists the metric: a source
	// without it is never seen to be up.
	InstanceUpMetric = "instance_up"
	// instanceUpInterval is how often the operator has it collected from an
	// additional database that does not list it.
	instanceUpInterval = 60
	// sourceNameSeparator stands between the name of the monitor and the
	// name of an additional database in the name of its source.
	sourceNameSeparator = "_"
	// instanceLevelCacheOffArg turns off the cache pgwatch keeps for the
	// metrics it calls instance-level. Its key is the server and the name
	// of the metric, without the database: with several databases of one
	// server in a collector, a metric that is marked so and still differs
	// between databases (datfrozenxid reads current_database()) would be
	// read once and exported for each of them.
	instanceLevelCacheOffArg = "--instance-level-cache-max-seconds=0"
)

// perDatabaseInstanceLevel are metrics the registry marks as instance-level
// that nevertheless answer for the database they are asked in, with what in
// their statement shows it: datfrozenxid reads the row of the current
// database, and buffercache_by_type tells the buffers apart by a catalog
// that holds the relations of the current database alone.
var perDatabaseInstanceLevel = map[string]string{
	"datfrozenxid":        "current_database()",
	"buffercache_by_type": "pg_class",
}

// HasAdditionalDatabases reports whether the collector of the monitor reads
// more than the database of spec.database.
func HasAdditionalDatabases(monitor *pgpilotv1.PgpilotMonitor) bool {
	return len(monitor.Spec.AdditionalDatabases) > 0
}

// SourceName is the name of the pgwatch source of an additional database,
// which its measurements carry as dbname: <monitor>_<name>.
//
// The name of a monitor that is rendered is a DNS label and holds no
// underscore, so the first one is where the two parts meet: the name is
// never that of a monitor, and two databases of two monitors of a namespace
// never share one.
func SourceName(monitorName, databaseName string) string {
	return monitorName + sourceNameSeparator + databaseName
}

// additionalDatabases returns the additional databases of the monitor in the
// order of their names. What is rendered must not depend on the order they
// are listed in: moving an entry is not a change of the collector.
func additionalDatabases(monitor *pgpilotv1.PgpilotMonitor) []pgpilotv1.AdditionalDatabase {
	sorted := slices.Clone(monitor.Spec.AdditionalDatabases)
	slices.SortFunc(sorted, func(a, b pgpilotv1.AdditionalDatabase) int { return cmp.Compare(a.Name, b.Name) })
	return sorted
}

// additionalSources renders the source of each additional database: the
// server, the certificates and the sslmode of spec.database, another
// database, and the metrics the entry lists.
func additionalSources(monitor *pgpilotv1.PgpilotMonitor, merged MergedMetrics) []pgwatchSource {
	entries := additionalDatabases(monitor)
	sources := make([]pgwatchSource, 0, len(entries))
	for i := range entries {
		entry := &entries[i]
		database := monitor.Spec.Database
		database.Database = entry.Database
		sources = append(sources, pgwatchSource{
			Name:          SourceName(monitor.Name, entry.Name),
			ConnStr:       buildConnStr(database),
			Kind:          "postgres",
			IsEnabled:     true,
			CustomMetrics: additionalIntervals(entry, merged.Additional[entry.Name]),
			CustomTags:    additionalTags(monitor, entry),
		})
	}
	return sources
}

// additionalIntervals is what is collected from an additional database, and
// how often, in seconds: instance_up, the metrics it lists as built-in, and
// those of its libraries.
//
// A metric of a library that carries the name of a listed one is collected
// at the interval of the list, unless its definition names one: as for a
// preset, a definition that changes a statement and says nothing about the
// interval is no request for another one.
func additionalIntervals(entry *pgpilotv1.AdditionalDatabase, own MergedMetrics) map[string]int {
	intervals := make(map[string]int, len(entry.Metrics.Builtin)+len(own.Intervals)+1)
	intervals[InstanceUpMetric] = instanceUpInterval
	listed := make(map[string]bool, len(entry.Metrics.Builtin))
	for _, metric := range entry.Metrics.Builtin {
		intervals[metric.Name] = max(int(metric.Interval.Seconds()), 1)
		listed[metric.Name] = true
	}
	for name, interval := range own.Intervals {
		if listed[name] && own.IntervalUnset[name] {
			continue
		}
		intervals[name] = interval
	}
	return intervals
}

// additionalTags are the tags of an additional database: those of
// spec.database, then its own, then the namespace, which is the operator's.
func additionalTags(monitor *pgpilotv1.PgpilotMonitor, entry *pgpilotv1.AdditionalDatabase) map[string]string {
	tags := make(map[string]string, len(monitor.Spec.Database.CustomTags)+len(entry.CustomTags)+1)
	maps.Copy(tags, monitor.Spec.Database.CustomTags)
	maps.Copy(tags, entry.CustomTags)
	tags[NamespaceTag] = monitor.Namespace
	return tags
}

// ValidateAdditionalDatabases checks what the additional databases of a
// monitor collect. It returns nil or an *InvalidMetricsError.
//
// The names an entry lists as built-in are looked up in the registry of the
// pgwatch release the operator is built for: pgwatch skips a name it has no
// definition for, with a warning in its own log and nowhere else, and the
// collector would run, look healthy and collect nothing for it.
//
// And a collector has one definition for a name, for all its databases. A
// name that one database defines for itself, through spec.metrics or a
// library, is what every other database gets that asks for it, whatever it
// meant by the name. merged is what MergeMonitorMetrics returns.
func ValidateAdditionalDatabases(monitor *pgpilotv1.PgpilotMonitor, merged MergedMetrics) error {
	if !HasAdditionalDatabases(monitor) {
		return nil
	}
	registry, err := loadBuiltinRegistry()
	if err != nil {
		return err
	}
	var problems []string
	for _, entry := range additionalDatabases(monitor) {
		own := merged.Additional[entry.Name].Definitions
		for _, metric := range entry.Metrics.Builtin {
			_, defined := own[metric.Name]
			if problem := builtinProblem(registry, metric, defined); problem != "" {
				problems = append(problems, fmt.Sprintf("additional database %s: %s %s",
					quoted(entry.Name), quoted(metric.Name), problem))
			}
		}
	}
	problems = append(problems, definitionConflicts(registry, monitor, merged)...)
	if len(problems) == 0 {
		return nil
	}
	return &InvalidMetricsError{Problems: problems}
}

// builtinProblem says why a metric an additional database lists cannot be
// collected from it, or "". A name the database defines through a library is
// no name of the registry: the list then only says how often.
func builtinProblem(registry *builtinRegistry, metric pgpilotv1.BuiltinMetric, defined bool) string {
	if !defined {
		if _, known := registry.metrics[metric.Name]; !known {
			return fmt.Sprintf("is not a metric of pgwatch %s", PgwatchVersion)
		}
		if kind := registry.otherSourceKind(metric.Name); kind != "" {
			return fmt.Sprintf("is a pgwatch metric for %s sources, not for a PostgreSQL database", kind)
		}
	}
	if metric.Interval.Duration < minMetricInterval {
		return fmt.Sprintf("has the interval %s, below the minimum of %s", metric.Interval.Duration, minMetricInterval)
	}
	return ""
}

// primaryDatabase is how the database of spec.database is called in a
// message about the databases of a monitor.
const primaryDatabase = "spec.database"

// metricUse is one database of a monitor that collects a metric.
type metricUse struct {
	database string
	// definition is the one the database brings for the name, nil where it
	// asks for the built-in metric.
	definition *MetricDef
}

// definitionConflicts returns the names that would mean one thing for one
// database of the collector and another for another one, sorted.
func definitionConflicts(
	registry *builtinRegistry, monitor *pgpilotv1.PgpilotMonitor, merged MergedMetrics,
) []string {
	uses := map[string][]metricUse{}
	collect := func(database string, names []string, own map[string]MetricDef) {
		for _, name := range names {
			use := metricUse{database: database}
			if definition, has := own[name]; has {
				use.definition = &definition
			}
			uses[name] = append(uses[name], use)
		}
	}

	// What spec.database collects: the metrics the monitor defines, and
	// those of its preset.
	primary := maps.Clone(registry.presets[merged.Preset].Metrics)
	if primary == nil {
		primary = map[string]int{}
	}
	for name := range merged.Definitions {
		primary[name] = 0
	}
	collect(primaryDatabase, slices.Collect(maps.Keys(primary)), merged.Definitions)
	for _, entry := range additionalDatabases(monitor) {
		own := merged.Additional[entry.Name]
		collect("additional database "+quoted(entry.Name),
			slices.Collect(maps.Keys(additionalIntervals(&entry, own))), own.Definitions)
	}

	var problems []string
	for _, name := range slices.Sorted(maps.Keys(uses)) {
		if problem := conflictOf(uses[name]); problem != "" {
			problems = append(problems, fmt.Sprintf("metric %s %s; a collector has one definition for a name",
				quoted(name), problem))
		}
	}
	return problems
}

// conflictOf says how the databases that collect one metric disagree about
// what it is, or "".
func conflictOf(uses []metricUse) string {
	var builtin, defined []string
	var first *MetricDef
	differently := ""
	for _, use := range uses {
		switch {
		case use.definition == nil:
			builtin = append(builtin, use.database)
		case first == nil:
			first = use.definition
			defined = append(defined, use.database)
		case sameDefinition(*first, *use.definition):
			defined = append(defined, use.database)
		case differently == "":
			differently = use.database
		}
	}
	switch {
	case differently != "":
		return fmt.Sprintf("is defined in one way for %s and in another for %s", defined[0], differently)
	case len(defined) > 0 && len(builtin) > 0:
		return fmt.Sprintf("is defined for %s and is asked for as the built-in metric by %s",
			strings.Join(defined, ", "), strings.Join(builtin, ", "))
	}
	return ""
}

// sameDefinition reports whether two definitions are the same to pgwatch.
func sameDefinition(a, b MetricDef) bool {
	return maps.Equal(a.SQLs, b.SQLs) && slices.Equal(a.Gauges, b.Gauges) &&
		a.IsInstanceLevel == b.IsInstanceLevel && a.NodeStatus == b.NodeStatus && a.Description == b.Description
}

// otherSourceKind names the kind of source a metric is collected from when
// that is not a PostgreSQL database: its statement is a command of the admin
// console of a connection pooler. They are told by the presets pgwatch ships
// for those kinds (otherSourcePresets).
func (r *builtinRegistry) otherSourceKind(metric string) string {
	for _, preset := range slices.Sorted(maps.Keys(otherSourcePresets)) {
		if _, listed := r.presets[preset].Metrics[metric]; listed {
			return otherSourcePresets[preset]
		}
	}
	return ""
}

// ServerLevelMetric names a metric of the whole server that an additional
// database lists.
type ServerLevelMetric struct {
	Database, Metric string
}

// ServerLevelMetrics returns the metrics additional databases list that
// pgwatch marks as describing the whole server: the same numbers whichever
// database they are read through, exported once more under the name of each
// database that lists them. It is what the additional databases are there to
// avoid, and not a mistake the collector fails on.
func ServerLevelMetrics(monitor *pgpilotv1.PgpilotMonitor) []ServerLevelMetric {
	if !HasAdditionalDatabases(monitor) {
		return nil
	}
	registry, err := loadBuiltinRegistry()
	if err != nil {
		return nil
	}
	var found []ServerLevelMetric
	for _, entry := range additionalDatabases(monitor) {
		names := make([]string, 0, len(entry.Metrics.Builtin))
		for _, metric := range entry.Metrics.Builtin {
			names = append(names, metric.Name)
		}
		slices.Sort(names)
		for _, name := range names {
			if _, perDatabase := perDatabaseInstanceLevel[name]; registry.instanceLevel[name] && !perDatabase {
				found = append(found, ServerLevelMetric{Database: entry.Name, Metric: name})
			}
		}
	}
	return found
}

// SharedStorageName names built-in metrics of one additional database that
// pgwatch hands on under one name.
type SharedStorageName struct {
	Database, StorageName string
	Metrics               []string
}

// SharedStorageNames returns, for each additional database, the built-in
// metrics it lists that pgwatch stores under one name: the reco_* metrics
// as "recommendations", table_stats and table_stats_approx as "table_stats".
// They are told apart by a label, or stand in for each other.
//
// The Prometheus sink keeps the last measurements of a database under that
// name, so of two such metrics each collection of one takes the place of the
// other, and only one is exported. A gRPC receiver gets them all. A metric
// the database defines through a library is stored under its own name.
func SharedStorageNames(monitor *pgpilotv1.PgpilotMonitor, merged MergedMetrics) []SharedStorageName {
	if !HasAdditionalDatabases(monitor) {
		return nil
	}
	registry, err := loadBuiltinRegistry()
	if err != nil {
		return nil
	}
	var found []SharedStorageName
	for _, entry := range additionalDatabases(monitor) {
		own := merged.Additional[entry.Name].Definitions
		stored := map[string][]string{}
		for name := range additionalIntervals(&entry, merged.Additional[entry.Name]) {
			as := name
			if _, defined := own[name]; !defined && registry.storageName[name] != "" {
				as = registry.storageName[name]
			}
			stored[as] = append(stored[as], name)
		}
		for _, as := range slices.Sorted(maps.Keys(stored)) {
			if len(stored[as]) > 1 {
				slices.Sort(stored[as])
				found = append(found, SharedStorageName{Database: entry.Name, StorageName: as, Metrics: stored[as]})
			}
		}
	}
	return found
}

// BuiltinFromAnotherRelease reports whether the built-in metrics of the
// additional databases are taken from a registry the operator has not seen:
// the monitor defines no metric of its own, so the collector runs on the
// registry inside its image, and spec.image.tag names an image of its own.
// The names were checked against the release the operator is built for.
func BuiltinFromAnotherRelease(monitor *pgpilotv1.PgpilotMonitor, merged MergedMetrics) bool {
	tag := monitor.Spec.Image.Tag
	return HasAdditionalDatabases(monitor) && !NeedsMetricsFile(merged) && tag != "" && tag != PgwatchVersion
}
