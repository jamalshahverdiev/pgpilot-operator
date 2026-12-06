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

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

func unitDatabase(name, database string, metrics ...string) pgpilotv1.AdditionalDatabase {
	entry := pgpilotv1.AdditionalDatabase{Name: name, Database: database}
	for _, metric := range metrics {
		entry.Metrics.Builtin = append(entry.Metrics.Builtin,
			pgpilotv1.BuiltinMetric{Name: metric, Interval: metav1.Duration{Duration: 5 * time.Minute}})
	}
	return entry
}

// eventsOf returns the events of one reason that were recorded since the
// last time anyone looked.
func eventsOf(h *reconcileHarness, reason string) []string {
	var out []string
	for _, event := range drain(h.recorder) {
		if strings.HasPrefix(event, "Warning "+reason+" ") {
			out = append(out, event)
		}
	}
	return out
}

func TestReconcile_AdditionalDatabasesAreSourcesOfTheOneCollector(t *testing.T) {
	monitor := unitMonitor()
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		unitDatabase("app-b", "application_b", "table_stats"),
		unitDatabase("app-a", "application_a", "table_stats", "index_stats"),
	}
	h := newReconcileHarness(t, monitor, unitSecret())
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	// One of each, as for a monitor of one database.
	for _, kind := range []string{"ConfigMap", "Deployment", "Service"} {
		if got := len(slices.DeleteFunc(slices.Clone(h.applied), func(applied string) bool { return applied != kind })); got != 1 {
			t.Errorf("%d objects of kind %s applied, want one: %v", got, kind, h.applied)
		}
	}
	var sources []struct {
		Name string `json:"name"`
	}
	if err := yaml.Unmarshal([]byte(h.storedConfigMap().Data[builder.SourcesKey]), &sources); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		names = append(names, source.Name)
	}
	if want := []string{"db", "db_app-a", "db_app-b"}; !slices.Equal(names, want) {
		t.Errorf("the sources of the collector are %v, want %v", names, want)
	}
	if args := h.storedDeployment().Spec.Template.Spec.Containers[0].Args; !slices.Contains(args,
		"--instance-level-cache-max-seconds=0") {
		t.Errorf("the collector of several databases keeps pgwatch's cache between them: %v", args)
	}
	h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", ", 3 databases")
	if events := drain(h.recorder); slices.ContainsFunc(events, func(e string) bool { return strings.HasPrefix(e, "Warning ") }) {
		t.Errorf("warnings for a monitor there is nothing to say about: %q", events)
	}
}

// The status says how many databases the collector of the rendered
// configuration reads. A monitor that cannot be rendered keeps the number of
// the collector that runs.
func TestReconcile_TheStatusCountsTheDatabases(t *testing.T) {
	monitor := unitMonitor()
	h := newReconcileHarness(t, monitor, unitSecret())
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got := h.monitor().Status.Databases; got != 1 {
		t.Errorf("status.databases of a monitor of one database is %d", got)
	}

	change := func(databases ...pgpilotv1.AdditionalDatabase) int32 {
		t.Helper()
		stored := h.monitor()
		stored.Spec.AdditionalDatabases = databases
		stored.Generation++
		if err := h.client.Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		return h.monitor().Status.Databases
	}
	if got := change(unitDatabase("a", "one", "table_stats"), unitDatabase("b", "two", "table_stats")); got != 3 {
		t.Errorf("status.databases with two additional databases is %d", got)
	}
	if got := change(unitDatabase("a", "one", "tabel_stats")); got != 3 {
		t.Errorf("status.databases of a monitor that cannot be rendered is %d, want the 3 of what runs", got)
	}
	h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric", "")
	if got := change(); got != 1 {
		t.Errorf("status.databases without additional databases again is %d", got)
	}
}

// The message of a monitor of one database is in the status of every stored
// monitor: it stays what it was.
func TestReconcile_TheConfigurationOfOneDatabaseIsAnnouncedAsBefore(t *testing.T) {
	h := newReconcileHarness(t, unitMonitor(), unitSecret())
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	name := h.storedConfigMap().Name
	for _, condition := range h.monitor().Status.Conditions {
		if condition.Type != "ConfigGenerated" {
			continue
		}
		want := fmt.Sprintf("ConfigMap %s up to date (hash=%s)", name, h.monitor().Status.ConfigHash[:12])
		if condition.Message != want {
			t.Errorf("ConfigGenerated says %q, want %q", condition.Message, want)
		}
		return
	}
	t.Error("no ConfigGenerated condition")
}

func TestReconcile_AnAdditionalDatabaseThatCannotBeCollected(t *testing.T) {
	const consequence = "Nothing is changed for this monitor until that is corrected"

	t.Run("a name pgwatch does not have", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			unitDatabase("app", "application", "table_stats", "tabel_stats"),
		}
		h := newReconcileHarness(t, monitor, unitSecret())
		result, err := h.reconcile()
		// A mistake in the monitor: trying again cannot fix it.
		if err != nil || result != (ctrl.Result{}) || len(h.applied) != 0 {
			t.Errorf("got %+v, %v, applied %v; want nothing applied and no other look", result, err, h.applied)
		}
		want := `spec.additionalDatabases cannot be used: additional database "app": "tabel_stats" is not a metric ` +
			"of pgwatch " + builder.PgwatchVersion
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric", want)
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric", consequence)
		h.expectCondition("ConfigGenerated", metav1.ConditionFalse, "InvalidMetric", want)
	})

	// One registry for the collector: the definition of the library would
	// be what the additional database gets under the built-in name.
	t.Run("a built-in name the monitor defines itself", func(t *testing.T) {
		monitor := monitorUsing("own")
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{unitDatabase("app", "application", "table_stats")}
		h := newReconcileHarness(t, monitor, unitSecret(), unitLibrary("own", usableMetric("table_stats")))
		if result, err := h.reconcile(); err != nil || result != (ctrl.Result{}) || len(h.applied) != 0 {
			t.Errorf("got %+v, %v, applied %v", result, err, h.applied)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric",
			`spec.additionalDatabases cannot be used: metric "table_stats" is defined for spec.database and is `+
				`asked for as the built-in metric by additional database "app"; a collector has one definition for a name`)
	})

	// What is wrong with a definition is said first: it is what the
	// comparison above would be made with.
	t.Run("after the definitions of the monitor", func(t *testing.T) {
		monitor := monitorUsing("broken")
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{unitDatabase("app", "application", "nothing")}
		h := newReconcileHarness(t, monitor, unitSecret(), unitLibrary("broken", wildcardMetric("queue_depth")))
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric", "PgpilotMetricLibrary broken cannot be used")
	})
}

func TestReconcile_WhatIsSaidAboutAdditionalDatabases(t *testing.T) {
	t.Run("metrics of the whole server", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			unitDatabase("app", "application", "table_stats", "wal", "datfrozenxid", "bgwriter"),
		}
		h := newReconcileHarness(t, monitor, unitSecret(), runningPod("pgpilot-db-abc"))
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		// It is collected all the same: the series are there twice, which
		// is no reason to stop a collector.
		h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", "")
		events := eventsOf(h, "ServerLevelMetric")
		if len(events) != 1 || !strings.Contains(events[0], "whole server: bgwriter (app), wal (app). They are") {
			t.Errorf("events %q", events)
		}
		// Once for a configuration, not at every look: not when the status
		// is written again for another reason, here the collector that
		// became ready. Events are only recorded with a write of the status.
		h.deploymentStatus = rolledOut
		writes := h.statusWrites
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if h.statusWrites == writes {
			t.Fatal("the status was not written the second time: the test would show nothing")
		}
		if again := eventsOf(h, "ServerLevelMetric"); len(again) != 0 {
			t.Errorf("said again when the collector became ready: %q", again)
		}
	})

	// Eight are named, and where there are no more than eight nothing is
	// said of more.
	t.Run("exactly as many as are named", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			unitDatabase("a", "one", "archiver", "bgwriter", "recovery", "replication"),
			unitDatabase("b", "two", "archiver", "bgwriter", "recovery", "replication"),
		}
		h := newReconcileHarness(t, monitor, unitSecret())
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		events := eventsOf(h, "ServerLevelMetric")
		if len(events) != 1 || !strings.Contains(events[0], "recovery (b), replication (b). They are") ||
			strings.Contains(events[0], " more. They are") {
			t.Errorf("events %q", events)
		}
	})

	t.Run("a long list of them is cut", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			unitDatabase("a", "one", "archiver", "bgwriter", "recovery", "replication", "wal"),
			unitDatabase("b", "two", "archiver", "bgwriter", "recovery", "replication", "wal"),
		}
		h := newReconcileHarness(t, monitor, unitSecret())
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		events := eventsOf(h, "ServerLevelMetric")
		if len(events) != 1 || !strings.Contains(events[0], "recovery (b) and 2 more. They are") {
			t.Errorf("events %q", events)
		}
	})
}

func TestReconcile_ANamespaceAnAdditionalDatabaseClaims(t *testing.T) {
	t.Run("a namespace tag of its own", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			unitDatabase("mine", "one", "table_stats"), unitDatabase("fine", "two", "table_stats"),
		}
		monitor.Spec.AdditionalDatabases[0].CustomTags = map[string]string{"namespace": "billing"}
		monitor.Spec.AdditionalDatabases[1].CustomTags = map[string]string{"namespace": "team", "app": "b"}
		h := newReconcileHarness(t, monitor, unitSecret())
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		events := eventsOf(h, "NamespaceTagReplaced")
		if len(events) != 1 ||
			!strings.Contains(events[0], `customTags.namespace of the additional database "mine" is "billing"`) ||
			!strings.Contains(events[0], `the namespace of the monitor, "team"`) {
			t.Errorf("events %q", events)
		}

		// A tag that is replaced leaves the configuration as it was: the
		// change of the monitor is what it is said for. Each database that
		// claims a namespace is named.
		stored := h.monitor()
		stored.Spec.AdditionalDatabases[1].CustomTags = map[string]string{"namespace": "payments", "app": "b"}
		stored.Generation++
		if err := h.client.Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
		hash := h.monitor().Status.ConfigHash
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if h.monitor().Status.ConfigHash != hash {
			t.Fatal("a namespace tag that is not used changed the configuration")
		}
		events = eventsOf(h, "NamespaceTagReplaced")
		if len(events) != 2 || !strings.Contains(events[0]+events[1], `"mine" is "billing"`) ||
			!strings.Contains(events[0]+events[1], `"fine" is "payments"`) {
			t.Errorf("events after the second database claimed a namespace: %q", events)
		}
	})
}

func TestReconcile_WhatIsSaidAboutTheBuiltinMetricsOfAdditionalDatabases(t *testing.T) {
	t.Run("built-in metrics that pgwatch stores under one name", func(t *testing.T) {
		databases := []pgpilotv1.AdditionalDatabase{
			unitDatabase("app", "application", "table_stats", "table_stats_approx", "index_stats"),
		}
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = databases
		h := newReconcileHarness(t, monitor, unitSecret())
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		// Collected all the same: a gRPC receiver gets both.
		h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", "")
		events := eventsOf(h, "SharedStorageName")
		if len(events) != 1 || !strings.Contains(events[0],
			`The additional database "app" lists table_stats, table_stats_approx, which pgwatch stores under `+
				`the one name "table_stats"`) {
			t.Errorf("events %q", events)
		}

		toReceiver := unitMonitor()
		toReceiver.Spec.AdditionalDatabases = databases
		toReceiver.Spec.Sinks = pgpilotv1.SinksSpec{GRPC: &pgpilotv1.GRPCSink{Enabled: true, Endpoint: "receiver:9000"}}
		h = newReconcileHarness(t, toReceiver, unitSecret())
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if events := eventsOf(h, "SharedStorageName"); len(events) != 0 {
			t.Errorf("said for a monitor without a Prometheus sink, where nothing is lost: %q", events)
		}
	})

	t.Run("built-in metrics from the registry of another image", func(t *testing.T) {
		said := func(monitor *pgpilotv1.PgpilotMonitor, objs ...client.Object) []string {
			h := newReconcileHarness(t, monitor, append(objs, unitSecret())...)
			if _, err := h.reconcile(); err != nil {
				t.Fatal(err)
			}
			h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", "")
			return eventsOf(h, "BuiltinMetricsOfTheImage")
		}
		pinned := unitMonitor()
		pinned.Spec.Image.Tag = "5.1.0"
		pinned.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{unitDatabase("app", "application", "table_stats")}
		if events := said(pinned); len(events) != 1 || !strings.Contains(events[0], `spec.image.tag is "5.1.0"`) ||
			!strings.Contains(events[0], "against pgwatch "+builder.PgwatchVersion) {
			t.Errorf("events %q", events)
		}

		// With metrics of its own the collector is handed the registry the
		// names were checked against.
		ownFile := monitorUsing("own")
		ownFile.Spec.Image.Tag = "5.1.0"
		ownFile.Spec.AdditionalDatabases = pinned.Spec.AdditionalDatabases
		if events := said(ownFile, unitLibrary("own", usableMetric("queue_depth"))); len(events) != 0 {
			t.Errorf("said for a monitor that is handed the registry: %q", events)
		}
		oneDatabase := unitMonitor()
		oneDatabase.Spec.Image.Tag = "5.1.0"
		if events := said(oneDatabase); len(events) != 0 {
			t.Errorf("said for a monitor of one database: %q", events)
		}

		// The image is no part of the configuration: a tag that is set on a
		// monitor that had its databases already changes no hash.
		later := unitMonitor()
		later.Spec.AdditionalDatabases = pinned.Spec.AdditionalDatabases
		h := newReconcileHarness(t, later, unitSecret())
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if events := eventsOf(h, "BuiltinMetricsOfTheImage"); len(events) != 0 {
			t.Fatalf("said for the image of the operator: %q", events)
		}
		stored := h.monitor()
		stored.Spec.Image.Tag = "5.1.0"
		stored.Generation++
		if err := h.client.Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if events := eventsOf(h, "BuiltinMetricsOfTheImage"); len(events) != 1 {
			t.Errorf("events after the tag was set on a monitor with additional databases: %q", events)
		}
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		if events := eventsOf(h, "BuiltinMetricsOfTheImage"); len(events) != 0 {
			t.Errorf("said again at the next look: %q", events)
		}
	})
}

// What the API server refuses of spec.additionalDatabases, and what it
// takes: both sides of every limit.
var _ = Describe("Additional databases in the API", func() {
	var ns string

	BeforeEach(func() { ns = testNamespace("test-databases-") })

	metric := func(name, interval string) map[string]any {
		return map[string]any{"name": name, "interval": interval}
	}
	database := func(name, database string, metrics ...any) map[string]any {
		if metrics == nil {
			metrics = []any{metric("table_stats", "5m")}
		}
		return map[string]any{"name": name, "database": database, "metrics": map[string]any{"builtin": metrics}}
	}
	monitorWith := func(databases ...any) *unstructured.Unstructured {
		return withSpec(minimalMonitor(ns, "several"), databases, "additionalDatabases")
	}
	accepted := func(obj *unstructured.Unstructured) {
		GinkgoHelper()
		Expect(k8sClient.Create(context.TODO(), obj, client.DryRunAll, client.FieldValidation("Strict"))).To(Succeed())
	}

	It("takes a monitor at every limit", func() {
		metrics := make([]any, 0, 64)
		for i := range 64 {
			metrics = append(metrics, metric(fmt.Sprintf("m%02d_%s", i, strings.Repeat("x", 59)), "1s"))
		}
		tags := map[string]any{}
		for i := range 32 {
			tags[fmt.Sprintf("tag_%02d", i)] = strings.Repeat("v", 63)
		}
		libraries := make([]any, 0, 32)
		for i := range 32 {
			libraries = append(libraries, map[string]any{"name": fmt.Sprintf("l%02d%s", i, strings.Repeat("b", 250))})
		}
		databases := make([]any, 0, 8)
		for i := range 8 {
			entry := database(fmt.Sprintf("d%d%s", i, strings.Repeat("a", 61)),
				fmt.Sprintf("%d%s", i, strings.Repeat("d", 62)), metrics...)
			entry["customTags"] = tags
			entry["metrics"].(map[string]any)["fromLibraries"] = libraries
			databases = append(databases, entry)
		}
		accepted(monitorWith(databases...))
	})

	It("takes no list and an empty one", func() {
		accepted(minimalMonitor(ns, "one-database"))
		accepted(monitorWith())
	})

	It("takes at most eight", func() {
		databases := make([]any, 0, 9)
		for i := range 9 {
			databases = append(databases, database(fmt.Sprintf("d%d", i), fmt.Sprintf("database_%d", i)))
		}
		accepted(monitorWith(databases[:8]...))
		expectInvalid(monitorWith(databases...), "spec.additionalDatabases", "must have at most 8 items")
	})

	It("refuses a name twice, a database twice, and the database of spec.database", func() {
		expectInvalid(monitorWith(database("app", "one"), database("app", "two")),
			"spec.additionalDatabases[1]", "Duplicate value")
		expectInvalid(monitorWith(database("a", "same"), database("b", "same")), "a database can be listed only once")
		expectInvalid(monitorWith(database("again", "appdb")),
			"additionalDatabases must not name the database of spec.database, which is collected already")
		// Another database of a name that differs in case is another
		// database to PostgreSQL.
		accepted(monitorWith(database("a", "Same"), database("b", "same"), database("c", "APPDB")))
	})

	DescribeTable("refuses a name that cannot be part of a source name",
		func(name string) {
			expectInvalid(monitorWith(database(name, "one")), "spec.additionalDatabases[0].name")
		},
		Entry("empty", ""),
		Entry("a variable of the environment to pgwatch", "$HOME"),
		Entry("upper case", "App"),
		Entry("a space", "app a"),
		Entry("a dot", "app.a"),
		Entry("a leading underscore", "_app"),
		Entry("a trailing underscore", "app_"),
		Entry("a leading dash", "-app"),
		Entry("a trailing dash", "app-"),
		Entry("a line break at its end", "app\n"),
		Entry("64 characters", strings.Repeat("a", 64)),
	)

	DescribeTable("takes a name of lower-case letters, digits, dashes and underscores",
		func(name string) { accepted(monitorWith(database(name, "one"))) },
		Entry("one character", "a"),
		Entry("a digit first", "0app"),
		Entry("dashes and underscores inside", "app_a-1"),
		Entry("63 characters", strings.Repeat("a", 63)),
	)

	It("refuses a database without a name of its own or without a database", func() {
		expectInvalid(monitorWith(map[string]any{"database": "one", "metrics": database("x", "y")["metrics"]}),
			"spec.additionalDatabases[0].name", "Required value")
		expectInvalid(monitorWith(map[string]any{"name": "app", "metrics": database("x", "y")["metrics"]}),
			"spec.additionalDatabases[0].database", "Required value")
		expectInvalid(monitorWith(database("app", "")), "spec.additionalDatabases[0].database")
		expectInvalid(monitorWith(database("app", strings.Repeat("d", 64))), "spec.additionalDatabases[0].database")
	})

	// PostgreSQL counts the bytes of a name, the API server the characters.
	It("holds the name of a database to 63 bytes", func() {
		accepted(monitorWith(database("app", "d"+strings.Repeat("ö", 31))))
		expectInvalid(monitorWith(database("app", "dd"+strings.Repeat("ö", 31))),
			"database must be at most 63 bytes, the longest name PostgreSQL has")
		expectInvalid(monitorWith(database("app", strings.Repeat("ö", 63))), "database must be at most 63 bytes")
	})

	It("refuses a database that collects nothing", func() {
		const nothing = "at least one of builtin or fromLibraries must be set"
		expectInvalid(monitorWith(map[string]any{"name": "app", "database": "one"}),
			"spec.additionalDatabases[0].metrics", "Required value")
		for _, metrics := range []map[string]any{
			{},
			{"builtin": []any{}},
			{"fromLibraries": []any{}},
			{"builtin": []any{}, "fromLibraries": []any{}},
		} {
			expectInvalid(monitorWith(map[string]any{"name": "app", "database": "one", "metrics": metrics}),
				"spec.additionalDatabases[0].metrics", nothing)
		}
	})

	It("takes built-in metrics, libraries, or both", func() {
		library := map[string]any{"name": "relations"}
		accepted(monitorWith(map[string]any{
			"name": "app", "database": "one", "metrics": map[string]any{"fromLibraries": []any{library}},
		}))
		accepted(monitorWith(map[string]any{"name": "app", "database": "one", "metrics": map[string]any{
			"builtin": []any{metric("table_stats", "5m")}, "fromLibraries": []any{library},
		}}))
	})

	It("holds the libraries of a database to a name each, and thirty-two", func() {
		libraries := func(names ...string) map[string]any {
			refs := make([]any, 0, len(names))
			for _, name := range names {
				refs = append(refs, map[string]any{"name": name})
			}
			return map[string]any{"name": "app", "database": "one", "metrics": map[string]any{"fromLibraries": refs}}
		}
		expectInvalid(monitorWith(libraries("relations", "relations")),
			"spec.additionalDatabases[0].metrics.fromLibraries[1]", "Duplicate value")
		expectInvalid(monitorWith(libraries("")), "spec.additionalDatabases[0].metrics.fromLibraries[0].name")
		names := make([]string, 0, 33)
		for i := range 33 {
			names = append(names, fmt.Sprintf("library-%d", i))
		}
		accepted(monitorWith(libraries(names[:32]...)))
		expectInvalid(monitorWith(libraries(names...)), "must have at most 32 items")
	})

	It("refuses a preset and definitions of its own for an additional database", func() {
		for _, field := range []string{"preset", "custom"} {
			entry := database("app", "one")
			entry["metrics"].(map[string]any)[field] = "basic"
			err := k8sClient.Create(context.TODO(), monitorWith(entry), client.DryRunAll, client.FieldValidation("Strict"))
			Expect(err).To(MatchError(ContainSubstring(`unknown field "spec.additionalDatabases[0].metrics.` + field + `"`)))
		}
	})

	It("holds the metrics of a database to a name each, an interval each, and sixty-four", func() {
		expectInvalid(monitorWith(database("app", "one", metric("table_stats", "5m"), metric("table_stats", "1m"))),
			"spec.additionalDatabases[0].metrics.builtin[1]", "Duplicate value")
		expectInvalid(monitorWith(database("app", "one", map[string]any{"name": "table_stats"})),
			"spec.additionalDatabases[0].metrics.builtin[0].interval", "Required value")
		expectInvalid(monitorWith(database("app", "one", metric("table_stats", "500ms"))),
			"interval must be a duration of at least 1s")
		expectInvalid(monitorWith(database("app", "one", metric("table_stats", "soon"))),
			"spec.additionalDatabases[0].metrics.builtin[0].interval")
		for _, name := range []string{"Table-Stats", "Table_stats", "table-stats", "1table", "table stats", "table_stats\n", ""} {
			expectInvalid(monitorWith(database("app", "one", metric(name, "5m"))),
				"spec.additionalDatabases[0].metrics.builtin[0].name")
		}
		accepted(monitorWith(database("app", "one", metric("_t1", "5m"), metric(strings.Repeat("m", 63), "5m"))))
		expectInvalid(monitorWith(database("app", "one", metric(strings.Repeat("m", 64), "5m"))),
			"spec.additionalDatabases[0].metrics.builtin[0].name")
		metrics := make([]any, 0, 65)
		for i := range 65 {
			metrics = append(metrics, metric(fmt.Sprintf("metric_%d", i), "5m"))
		}
		expectInvalid(monitorWith(database("app", "one", metrics...)), "must have at most 64 items")
	})

	It("holds the tags of a database to the keys of spec.database.customTags", func() {
		for _, key := range []string{"", "__name__", "dbname"} {
			entry := database("app", "one")
			// Next to keys that are fine: one bad key is enough.
			entry["customTags"] = map[string]any{"app": "a", key: "x", "_tier": "gold", "db_name": "y"}
			expectInvalid(monitorWith(entry), "customTags keys must not be empty, must not start with __ and must not be dbname")
		}
		fine := database("app", "one")
		fine["customTags"] = map[string]any{"app": "a", "_tier": "gold", "db_name": "y", "namespace": "claimed"}
		accepted(monitorWith(fine))
		tags := map[string]any{}
		for i := range 33 {
			tags[fmt.Sprintf("tag_%d", i)] = "x"
		}
		entry := database("app", "one")
		entry["customTags"] = tags
		expectInvalid(monitorWith(entry), "spec.additionalDatabases[0].customTags", "must have at most 32 items")
	})
})

// spec.connections.maxPerDatabase: what the API server takes, and that it
// reaches the collector.
var _ = Describe("The limit of sessions in a database", func() {
	var ns string

	BeforeEach(func() {
		ns = testNamespace("test-connections-")
		secret := &corev1.Secret{StringData: map[string]string{"username": "pgwatch", "password": "secret"}}
		secret.Name, secret.Namespace = "pg-creds", ns
		createForSpec(secret)
	})

	limited := func(limit any) *unstructured.Unstructured {
		return withSpec(minimalMonitor(ns, "limited"), map[string]any{"maxPerDatabase": limit}, "connections")
	}

	It("is a number from 2 to 16, or left out", func() {
		strict := []client.CreateOption{client.DryRunAll, client.FieldValidation("Strict")}
		for _, limit := range []int64{2, 4, 16} {
			Expect(k8sClient.Create(context.TODO(), limited(limit), strict...)).To(Succeed(), "limit %d", limit)
		}
		Expect(k8sClient.Create(context.TODO(),
			withSpec(minimalMonitor(ns, "limited"), map[string]any{}, "connections"), strict...)).To(Succeed())
		expectInvalid(limited(int64(1)), "spec.connections.maxPerDatabase", "greater than or equal to 2")
		expectInvalid(limited(int64(0)), "spec.connections.maxPerDatabase")
		expectInvalid(limited(int64(-1)), "spec.connections.maxPerDatabase")
		expectInvalid(limited(int64(17)), "spec.connections.maxPerDatabase", "less than or equal to 16")
		expectInvalid(limited("four"), "spec.connections.maxPerDatabase")
	})

	It("is an argument of the collector, which is replaced when it changes", func() {
		monitor := limited(int64(2))
		createForSpec(monitor)
		key := client.ObjectKeyFromObject(monitor)
		arguments := func(g Gomega) []string {
			var dep appsv1.Deployment
			g.Expect(k8sClient.Get(context.TODO(),
				types.NamespacedName{Name: "pgpilot-limited", Namespace: ns}, &dep)).To(Succeed())
			return dep.Spec.Template.Spec.Containers[0].Args
		}
		Eventually(arguments, timeout, interval).Should(ContainElement("--max-parallel-connections-per-db=2"))

		Eventually(func(g Gomega) {
			stored := &unstructured.Unstructured{}
			stored.SetGroupVersionKind(pgpilotv1.GroupVersion.WithKind("PgpilotMonitor"))
			g.Expect(k8sClient.Get(context.TODO(), key, stored)).To(Succeed())
			unstructured.RemoveNestedField(stored.Object, "spec", "connections")
			g.Expect(k8sClient.Update(context.TODO(), stored)).To(Succeed())
		}, timeout, interval).Should(Succeed())
		Eventually(arguments, timeout, interval).ShouldNot(ContainElement(HavePrefix("--max-parallel-connections-per-db")))
	})
})

var _ = Describe("A monitor of several databases", func() {
	var ns string

	BeforeEach(func() {
		ns = testNamespace("test-several-")
		secret := &corev1.Secret{StringData: map[string]string{"username": "pgwatch", "password": "secret"}}
		secret.Name, secret.Namespace = "pg-creds", ns
		createForSpec(secret)
	})

	database := func(name, database, interval string) map[string]any {
		return map[string]any{"name": name, "database": database, "metrics": map[string]any{
			"builtin": []any{map[string]any{"name": "table_stats", "interval": interval}},
		}}
	}

	It("is one collector, replaced when a database is added, changed or removed, and not when one is moved", func() {
		monitor := withSpec(minimalMonitor(ns, "several"),
			[]any{database("app-b", "application_b", "10m"), database("app-a", "application_a", "5m")},
			"additionalDatabases")
		createForSpec(monitor)
		key := client.ObjectKeyFromObject(monitor)

		// configuration returns the name of the ConfigMap the collector
		// mounts, once the monitor of this generation has been rendered.
		configuration := func(g Gomega) (string, string) {
			var stored pgpilotv1.PgpilotMonitor
			g.Expect(k8sClient.Get(context.TODO(), key, &stored)).To(Succeed())
			g.Expect(stored.Status.ObservedGeneration).To(Equal(stored.Generation))
			config, err := mountedConfigMap(k8sClient, key)
			g.Expect(err).NotTo(HaveOccurred())
			var dep appsv1.Deployment
			g.Expect(k8sClient.Get(context.TODO(),
				types.NamespacedName{Name: "pgpilot-several", Namespace: ns}, &dep)).To(Succeed())
			g.Expect(dep.Spec.Template.Annotations[builder.AnnotationConfigHash]).To(Equal(stored.Status.ConfigHash))
			g.Expect(dep.Spec.Template.Spec.Containers[0].Args).To(ContainElement("--instance-level-cache-max-seconds=0"))
			return config.Name, config.Data[builder.SourcesKey]
		}
		setDatabases := func(databases ...any) {
			GinkgoHelper()
			Eventually(func(g Gomega) {
				stored := &unstructured.Unstructured{}
				stored.SetGroupVersionKind(pgpilotv1.GroupVersion.WithKind("PgpilotMonitor"))
				g.Expect(k8sClient.Get(context.TODO(), key, stored)).To(Succeed())
				g.Expect(unstructured.SetNestedSlice(stored.Object, databases, "spec", "additionalDatabases")).To(Succeed())
				g.Expect(k8sClient.Update(context.TODO(), stored)).To(Succeed())
			}, timeout, interval).Should(Succeed())
		}

		var first, sources string
		Eventually(func(g Gomega) { first, sources = configuration(g) }, timeout, interval).Should(Succeed())
		Expect(sources).To(And(
			ContainSubstring("name: several\n"), ContainSubstring("name: several_app-a\n"),
			ContainSubstring("name: several_app-b\n"), ContainSubstring("/application_a?"),
			ContainSubstring("/application_b?"), ContainSubstring("instance_up: 60")))

		var deployments appsv1.DeploymentList
		Expect(k8sClient.List(context.TODO(), &deployments, client.InNamespace(ns))).To(Succeed())
		Expect(deployments.Items).To(HaveLen(1), "one collector for the three databases")

		By("moving a database in the list")
		setDatabases(database("app-a", "application_a", "5m"), database("app-b", "application_b", "10m"))
		Eventually(func(g Gomega) { _, _ = configuration(g) }, timeout, interval).Should(Succeed())
		Consistently(func(g Gomega) string {
			name, _ := configuration(g)
			return name
		}, "2s", interval).Should(Equal(first), "another order of the list is another configuration")
		var stored appsv1.Deployment
		Expect(k8sClient.Get(context.TODO(), types.NamespacedName{Name: "pgpilot-several", Namespace: ns}, &stored)).
			To(Succeed())
		Expect(stored.Generation).To(Equal(int64(1)), "the Deployment was written to for a list in another order")

		By("changing an interval")
		setDatabases(database("app-a", "application_a", "1m"), database("app-b", "application_b", "10m"))
		var second string
		Eventually(func(g Gomega) {
			second, sources = configuration(g)
			g.Expect(second).NotTo(Equal(first))
		}, timeout, interval).Should(Succeed())
		Expect(sources).To(ContainSubstring("table_stats: 60"))

		By("adding a database")
		setDatabases(database("app-a", "application_a", "1m"), database("app-b", "application_b", "10m"),
			database("app-c", "application_c", "10m"))
		var third string
		Eventually(func(g Gomega) {
			third, sources = configuration(g)
			g.Expect(third).NotTo(BeElementOf(first, second))
		}, timeout, interval).Should(Succeed())
		Expect(sources).To(ContainSubstring("name: several_app-c\n"))

		By("removing the databases again")
		Eventually(func(g Gomega) {
			stored := &unstructured.Unstructured{}
			stored.SetGroupVersionKind(pgpilotv1.GroupVersion.WithKind("PgpilotMonitor"))
			g.Expect(k8sClient.Get(context.TODO(), key, stored)).To(Succeed())
			unstructured.RemoveNestedField(stored.Object, "spec", "additionalDatabases")
			g.Expect(k8sClient.Update(context.TODO(), stored)).To(Succeed())
		}, timeout, interval).Should(Succeed())
		Eventually(func(g Gomega) {
			var stored pgpilotv1.PgpilotMonitor
			g.Expect(k8sClient.Get(context.TODO(), key, &stored)).To(Succeed())
			g.Expect(stored.Status.ObservedGeneration).To(Equal(stored.Generation))
			config, err := mountedConfigMap(k8sClient, key)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(config.Data[builder.SourcesKey]).NotTo(ContainSubstring("several_"))
			var dep appsv1.Deployment
			g.Expect(k8sClient.Get(context.TODO(),
				types.NamespacedName{Name: "pgpilot-several", Namespace: ns}, &dep)).To(Succeed())
			g.Expect(dep.Spec.Template.Spec.Containers[0].Args).NotTo(
				ContainElement("--instance-level-cache-max-seconds=0"))
		}, timeout, interval).Should(Succeed())
	})
})
