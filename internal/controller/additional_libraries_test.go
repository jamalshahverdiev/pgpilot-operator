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
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"k8s.io/client-go/kubernetes/scheme"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

// databaseListing is an additional database that lists libraries, and the
// built-in metrics given.
func databaseListing(name string, libraries []string, metrics ...string) pgpilotv1.AdditionalDatabase {
	entry := unitDatabase(name, "database_of_"+strings.ReplaceAll(name, "-", "_"), metrics...)
	for _, library := range libraries {
		entry.Metrics.FromLibraries = append(entry.Metrics.FromLibraries, pgpilotv1.LibraryRef{Name: library})
	}
	return entry
}

func TestReconcile_TheLibraryOfAnAdditionalDatabase(t *testing.T) {
	monitor := unitMonitor()
	monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		databaseListing("app", []string{"relations"}),
		databaseListing("plain", nil, "table_stats"),
	}
	h := newReconcileHarness(t, monitor, unitSecret(), unitLibrary("relations", usableMetric("bloat")))
	if _, err := h.reconcile(); err != nil {
		t.Fatal(err)
	}
	h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", ", 3 databases")
	config := h.storedConfigMap()
	for _, want := range []string{"name: db_app\n", "bloat: 60", "name: db_plain\n"} {
		if !strings.Contains(config.Data[builder.SourcesKey], want) {
			t.Errorf("sources.yaml lacks %q:\n%s", want, config.Data[builder.SourcesKey])
		}
	}
	// The definition, and the built-in ones the other database asks for.
	for _, want := range []string{"bloat:", "table_stats:", "instance_up:"} {
		if !strings.Contains(config.Data[builder.MetricsKey], "    "+want) {
			t.Errorf("metrics.yaml lacks the definition %q", want)
		}
	}
	if args := h.storedDeployment().Spec.Template.Spec.Containers[0].Args; !slices.Contains(args, "--metrics") {
		t.Errorf("the collector is not pointed at its metrics file: %v", args)
	}
}

func TestReconcile_ALibraryOfAnAdditionalDatabaseThatIsMissingOrBroken(t *testing.T) {
	listing := func() *pgpilotv1.PgpilotMonitor {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{databaseListing("app", []string{"relations"})}
		return monitor
	}

	t.Run("missing", func(t *testing.T) {
		h := newReconcileHarness(t, listing(), unitSecret())
		result, err := h.reconcile()
		// Looked for again: a library may be created after the monitor.
		if err != nil || result.RequeueAfter != libraryRetry || len(h.applied) != 0 {
			t.Errorf("got %+v, %v, applied %v", result, err, h.applied)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "LibraryResolveFailed", `library "relations"`)
	})

	t.Run("with a definition that cannot be used", func(t *testing.T) {
		h := newReconcileHarness(t, listing(), unitSecret(), unitLibrary("relations", wildcardMetric("bloat")))
		if result, err := h.reconcile(); err != nil || result != (ctrl.Result{}) || len(h.applied) != 0 {
			t.Errorf("got %+v, %v, applied %v", result, err, h.applied)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric",
			`PgpilotMetricLibrary relations cannot be used: metric "bloat": `+wildcardProblem)
	})

	// A library that two databases list is read, and judged, once.
	t.Run("listed twice", func(t *testing.T) {
		monitor := monitorUsing("relations")
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			databaseListing("a", []string{"relations"}), databaseListing("b", []string{"relations", "more"}),
		}
		h := newReconcileHarness(t, monitor, unitSecret(),
			unitLibrary("relations", usableMetric("bloat")), unitLibrary("more", usableMetric("queue_depth")))
		if _, err := h.reconcile(); err != nil {
			t.Fatal(err)
		}
		h.expectCondition("ConfigGenerated", metav1.ConditionTrue, "ConfigMapUpdated", "")
		libraries := 0
		for _, kind := range h.read {
			if kind == "PgpilotMetricLibrary" {
				libraries++
			}
		}
		if libraries != 2 {
			t.Errorf("%d reads of a library for two libraries: %v", libraries, h.read)
		}
	})

	t.Run("that gives a name another meaning than the database next to it", func(t *testing.T) {
		monitor := unitMonitor()
		monitor.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
			databaseListing("a", []string{"tables"}), databaseListing("b", nil, "table_stats"),
		}
		h := newReconcileHarness(t, monitor, unitSecret(), unitLibrary("tables", usableMetric("table_stats")))
		if result, err := h.reconcile(); err != nil || result != (ctrl.Result{}) || len(h.applied) != 0 {
			t.Errorf("got %+v, %v, applied %v", result, err, h.applied)
		}
		h.expectCondition("Ready", metav1.ConditionFalse, "InvalidMetric",
			`spec.additionalDatabases cannot be used: metric "table_stats" is defined for additional database "a" `+
				`and is asked for as the built-in metric by additional database "b"; a collector has one definition for a name`)
	})
}

// A changed library reaches the collectors that read it: also where only an
// additional database lists it.
func TestLibraryToMonitors_FindsALibraryOfAnAdditionalDatabase(t *testing.T) {
	unitScheme(t)
	named := func(name string) *pgpilotv1.PgpilotMonitor {
		monitor := unitMonitor()
		monitor.Name = name
		return monitor
	}
	forDatabase := named("for-a-database")
	forDatabase.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{
		databaseListing("plain", nil, "table_stats"), databaseListing("app", []string{"other", "relations"}),
	}
	forBoth := named("for-both")
	forBoth.Spec.Metrics.FromLibraries = []pgpilotv1.LibraryRef{{Name: "relations"}}
	forBoth.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{databaseListing("app", []string{"relations"})}
	forSpecMetrics := named("for-spec-metrics")
	forSpecMetrics.Spec.Metrics.FromLibraries = []pgpilotv1.LibraryRef{{Name: "relations"}}
	another := named("another-library")
	another.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{databaseListing("app", []string{"other"})}
	elsewhere := named("elsewhere")
	elsewhere.Namespace = "other-team"
	elsewhere.Spec.AdditionalDatabases = []pgpilotv1.AdditionalDatabase{databaseListing("app", []string{"relations"})}

	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).
		WithObjects(forDatabase, forBoth, forSpecMetrics, another, elsewhere, named("none")).Build()
	r := &PgpilotMonitorReconciler{Client: c, Scheme: scheme.Scheme}

	requests := r.libraryToMonitors(context.Background(), unitLibrary("relations"))
	got := make([]string, 0, len(requests))
	for _, request := range requests {
		got = append(got, request.Namespace+"/"+request.Name)
	}
	slices.Sort(got)
	// Each monitor once, however often it lists the library.
	want := []string{"team/for-a-database", "team/for-both", "team/for-spec-metrics"}
	if !slices.Equal(got, want) {
		t.Errorf("a change of the library reaches %v, want %v", got, want)
	}
	if requests := r.libraryToMonitors(context.Background(), &corev1.Secret{}); requests != nil {
		t.Errorf("an object that is no library reaches %v", requests)
	}
}

var _ = Describe("A metric library of an additional database", func() {
	It("is what that database collects, and reaches the collector when it changes", func() {
		ns := testNamespace("test-database-library-")
		secret := &corev1.Secret{StringData: map[string]string{"username": "pgwatch", "password": "secret"}}
		secret.Name, secret.Namespace = "pg-creds", ns
		createForSpec(secret)

		monitor := withSpec(minimalMonitor(ns, "with-library"), []any{map[string]any{
			"name": "app", "database": "application",
			"metrics": map[string]any{"fromLibraries": []any{map[string]any{"name": "relations"}}},
		}}, "additionalDatabases")
		createForSpec(monitor)
		key := client.ObjectKeyFromObject(monitor)

		By("waiting for the library")
		Eventually(func(g Gomega) {
			var got pgpilotv1.PgpilotMonitor
			g.Expect(k8sClient.Get(context.TODO(), key, &got)).To(Succeed())
			g.Expect(got.Status.Conditions).To(ContainElement(SatisfyAll(
				HaveField("Type", "Ready"),
				HaveField("Reason", "LibraryResolveFailed"),
				HaveField("Message", ContainSubstring(`library "relations"`)),
			)))
		}, timeout, interval).Should(Succeed())

		library := libraryOf(ns, "relations", []any{metricNamed("bloat")})
		createForSpec(library)
		configuration := func(g Gomega) map[string]string {
			config, err := mountedConfigMap(k8sClient, key)
			g.Expect(err).NotTo(HaveOccurred())
			return config.Data
		}
		Eventually(func(g Gomega) {
			data := configuration(g)
			g.Expect(data[builder.SourcesKey]).To(And(
				ContainSubstring("name: with-library_app\n"), ContainSubstring("bloat: 60")))
			g.Expect(data[builder.MetricsKey]).To(And(ContainSubstring("    bloat:"), ContainSubstring("    instance_up:")))
		}, timeout, interval).Should(Succeed())

		// The monitor is healthy as far as its configuration goes, and is
		// not looked at again for minutes: what brings the change is the
		// library being watched.
		By("changing the library")
		Eventually(func(g Gomega) {
			stored := &unstructured.Unstructured{}
			stored.SetGroupVersionKind(pgpilotv1.GroupVersion.WithKind("PgpilotMetricLibrary"))
			g.Expect(k8sClient.Get(context.TODO(), client.ObjectKeyFromObject(library), stored)).To(Succeed())
			g.Expect(unstructured.SetNestedSlice(stored.Object,
				[]any{metricNamed("bloat"), metricNamed("dead_tuples")}, "spec", "metrics")).To(Succeed())
			g.Expect(k8sClient.Update(context.TODO(), stored)).To(Succeed())
		}, timeout, interval).Should(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(configuration(g)[builder.SourcesKey]).To(ContainSubstring("dead_tuples: 60"))
		}, "10s", interval).Should(Succeed())
	})
})
