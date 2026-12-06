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
// that nevertheless answer for the database they are asked in.
var perDatabaseInstanceLevel = map[string]bool{
	"datfrozenxid": true,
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
func additionalSources(monitor *pgpilotv1.PgpilotMonitor) []pgwatchSource {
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
			CustomMetrics: additionalIntervals(entry),
			CustomTags:    additionalTags(monitor, entry),
		})
	}
	return sources
}

// additionalIntervals is what is collected from an additional database, and
// how often, in seconds.
func additionalIntervals(entry *pgpilotv1.AdditionalDatabase) map[string]int {
	intervals := make(map[string]int, len(entry.Metrics.Builtin)+1)
	intervals[InstanceUpMetric] = instanceUpInterval
	for _, metric := range entry.Metrics.Builtin {
		intervals[metric.Name] = max(int(metric.Interval.Seconds()), 1)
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
// monitor list against the registry of the pgwatch release the operator is
// built for. It returns nil or an *InvalidMetricsError.
//
// pgwatch skips a name it has no definition for without a word: the
// collector would run, look healthy and collect nothing for it.
//
// merged is what spec.metrics comes to. A collector has one definition for a
// name, for all its databases: a metric the monitor defines itself under the
// name of a built-in one would be what an additional database gets that
// asked for the built-in one.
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
		for _, metric := range entry.Metrics.Builtin {
			if problem := builtinProblem(registry, merged, metric); problem != "" {
				problems = append(problems, fmt.Sprintf("additional database %s: %s %s",
					quoted(entry.Name), quoted(metric.Name), problem))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return &InvalidMetricsError{Problems: problems}
}

// builtinProblem says why a metric cannot be collected from an additional
// database, or "".
func builtinProblem(registry *builtinRegistry, merged MergedMetrics, metric pgpilotv1.BuiltinMetric) string {
	if _, known := registry.metrics[metric.Name]; !known {
		return fmt.Sprintf("is not a metric of pgwatch %s", PgwatchVersion)
	}
	if kind := registry.otherSourceKind(metric.Name); kind != "" {
		return fmt.Sprintf("is a pgwatch metric for %s sources, not for a PostgreSQL database", kind)
	}
	if _, own := merged.Definitions[metric.Name]; own {
		return "is also the name of a metric this monitor defines itself, in spec.metrics.custom or in a library " +
			"it lists; a collector has one definition for a name, and the additional database would be given " +
			"that one in place of the built-in metric"
	}
	if metric.Interval.Duration < minMetricInterval {
		return fmt.Sprintf("has the interval %s, below the minimum of %s", metric.Interval.Duration, minMetricInterval)
	}
	return ""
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
			if registry.instanceLevel[name] && !perDatabaseInstanceLevel[name] {
				found = append(found, ServerLevelMetric{Database: entry.Name, Metric: name})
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
