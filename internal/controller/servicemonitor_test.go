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
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
	"github.com/jamalshahverdiev/pgpilot-operator/internal/builder"
)

// Clusters that run prometheus-operator are the common case, and on them the
// operator also creates, watches and caches ServiceMonitors. The main suite
// runs without that API, so this one starts an API server that serves it and
// a manager with ServiceMonitors enabled - again as the user holding only the
// shipped role, and built through ManagerOptions and SetupWithManager.
var _ = Describe("With the ServiceMonitor API present", Ordered, func() {
	var (
		admin        client.Client
		monitorCache cache.Cache
		ns           string
	)

	BeforeAll(func() {
		Expect(monitoringv1.AddToScheme(scheme.Scheme)).To(Succeed())

		env := &envtest.Environment{
			CRDDirectoryPaths: []string{
				filepath.Join("..", "..", "config", "crd", "bases"),
				filepath.Join("testdata", "crds-servicemonitor"),
			},
			ErrorIfCRDPathMissing: true,
		}
		if dir := envtestBinaryDir(envtestAssetsFromEnv(), filepath.Join("..", "..", "bin", "k8s")); dir != "" {
			env.BinaryAssetsDirectory = dir
		}
		adminConfig, err := env.Start()
		Expect(err).NotTo(HaveOccurred())

		admin, err = client.New(adminConfig, client.Options{Scheme: scheme.Scheme})
		Expect(err).NotTo(HaveOccurred())
		operatorRBAC(admin)
		operator, err := env.AddUser(envtest.User{Name: operatorUser}, &rest.Config{QPS: 1000, Burst: 2000})
		Expect(err).NotTo(HaveOccurred())

		// This manager runs with a list of allowed image repositories; the
		// one of the main suite runs without.
		allowed, err := builder.ParseImagePolicy([]string{"registry.example.com/mirror/"})
		Expect(err).NotTo(HaveOccurred())
		options := Options{ServiceMonitorEnabled: true, CredentialsRetry: testCredentialsRetry, ImagePolicy: allowed}
		mgr, err := ctrl.NewManager(operator.Config(), ManagerOptions(ctrl.Options{
			Scheme:  scheme.Scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
			// A second manager in one process: its controllers would
			// otherwise collide with the names the main suite registered.
			Controller: config.Controller{SkipNameValidation: new(true)},
		}, options))
		Expect(err).NotTo(HaveOccurred())
		Expect(SetupWithManager(mgr, options)).To(Succeed())
		monitorCache = mgr.GetCache()

		managerContext, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(done)
			Expect(mgr.Start(managerContext)).To(Succeed())
		}()
		DeferCleanup(func() {
			stop()
			Eventually(done, timeout).Should(BeClosed())
			Expect(env.Stop()).To(Succeed())
		})

		created := &corev1.Namespace{}
		created.GenerateName = "test-servicemonitor-"
		Expect(admin.Create(context.TODO(), created)).To(Succeed())
		ns = created.Name

		// The monitor all specs of this container are about. Created here,
		// so that each of them can be run on its own.
		secret := &corev1.Secret{StringData: map[string]string{"username": "pgwatch", "password": "s3cret"}}
		secret.Name, secret.Namespace = "db-creds", ns
		Expect(admin.Create(context.TODO(), secret)).To(Succeed())

		monitor := &pgpilotv1.PgpilotMonitor{}
		monitor.Name, monitor.Namespace = "orders", ns
		monitor.Spec.Database = pgpilotv1.DatabaseRef{
			Host: "pg.example.com", Database: "appdb",
			CredentialsSecret: &pgpilotv1.CredentialsSecretRef{Name: "db-creds"},
		}
		monitor.Spec.Metrics = pgpilotv1.MetricsSpec{Preset: "basic"}
		monitor.Spec.Sinks = pgpilotv1.SinksSpec{Prometheus: &pgpilotv1.PrometheusSink{Enabled: true}}
		Expect(admin.Create(context.TODO(), monitor)).To(Succeed())
	})

	It("creates a ServiceMonitor for a monitor, owned by it", func() {
		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), types.NamespacedName{Name: "pgpilot-orders", Namespace: ns}, &sm)).To(Succeed())
			g.Expect(sm.Labels).To(HaveKeyWithValue(builder.LabelAppManagedBy, builder.ManagedBy))
			g.Expect(sm.Spec.Endpoints).To(HaveLen(1))
			g.Expect(sm.Spec.Endpoints[0].Port).To(Equal("metrics"))
			g.Expect(sm.OwnerReferences).To(HaveLen(1))
			g.Expect(sm.OwnerReferences[0].Kind).To(Equal("PgpilotMonitor"))
			g.Expect(sm.OwnerReferences[0].Name).To(Equal("orders"))
			g.Expect(sm.OwnerReferences[0].Controller).To(HaveValue(BeTrue()))
		}, timeout, interval).Should(Succeed())

		// The reconcile went all the way through: status is written only
		// after every object, the ServiceMonitor included, was applied.
		Eventually(func(g Gomega) {
			var m pgpilotv1.PgpilotMonitor
			g.Expect(admin.Get(context.TODO(), types.NamespacedName{Name: "orders", Namespace: ns}, &m)).To(Succeed())
			g.Expect(m.Status.ObservedGeneration).To(Equal(m.Generation))
			g.Expect(m.Status.ConfigHash).NotTo(BeEmpty())
		}, timeout, interval).Should(Succeed())
	})

	// The watch on ServiceMonitors is what notices this.
	It("puts back a ServiceMonitor that was changed by hand", func() {
		key := types.NamespacedName{Name: "pgpilot-orders", Namespace: ns}
		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), key, &sm)).To(Succeed())
			sm.Spec.Endpoints[0].Port = "tampered"
			g.Expect(admin.Update(context.TODO(), &sm)).To(Succeed())
		}, timeout, interval).Should(Succeed())

		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), key, &sm)).To(Succeed())
			g.Expect(sm.Spec.Endpoints[0].Port).To(Equal("metrics"))
		}, timeout, interval).Should(Succeed())
	})

	serviceMonitorCondition := func(g Gomega) *metav1.Condition {
		var m pgpilotv1.PgpilotMonitor
		g.Expect(admin.Get(context.TODO(), types.NamespacedName{Name: "orders", Namespace: ns}, &m)).To(Succeed())
		g.Expect(m.Status.ObservedGeneration).To(Equal(m.Generation))
		return meta.FindStatusCondition(m.Status.Conditions, "ServiceMonitorApplied")
	}
	patchMonitor := func(patch string) {
		GinkgoHelper()
		obj := &pgpilotv1.PgpilotMonitor{}
		obj.Name, obj.Namespace = "orders", ns
		Expect(admin.Patch(context.TODO(), obj, client.RawPatch(types.MergePatchType, []byte(patch)))).To(Succeed())
	}

	It("says in a condition that the ServiceMonitor is in place", func() {
		Eventually(func(g Gomega) {
			cond := serviceMonitorCondition(g)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
			g.Expect(cond.Reason).To(Equal("Applied"))
		}, timeout, interval).Should(Succeed())
	})

	// Service and ServiceMonitor point at the port of the Prometheus sink.
	It("removes Service and ServiceMonitor when the Prometheus sink is turned off, and brings them back", func() {
		key := types.NamespacedName{Name: "pgpilot-orders", Namespace: ns}
		gone := func(obj client.Object) func() bool {
			return func() bool { return apierrors.IsNotFound(admin.Get(context.TODO(), key, obj)) }
		}

		patchMonitor(`{"spec":{"sinks":{"prometheus":{"enabled":false},"grpc":{"enabled":true,"endpoint":"receiver.example.com:5000"}}}}`)
		Eventually(gone(&monitoringv1.ServiceMonitor{}), timeout, interval).Should(BeTrue())
		Eventually(gone(&corev1.Service{}), timeout, interval).Should(BeTrue())
		Eventually(func(g Gomega) {
			g.Expect(serviceMonitorCondition(g)).To(BeNil(), "a monitor that is to have no ServiceMonitor reports on none")
		}, timeout, interval).Should(Succeed())

		patchMonitor(`{"spec":{"sinks":{"prometheus":{"enabled":true}}}}`)
		Eventually(gone(&monitoringv1.ServiceMonitor{}), timeout, interval).Should(BeFalse())
		Eventually(gone(&corev1.Service{}), timeout, interval).Should(BeFalse())
		Eventually(func(g Gomega) {
			cond := serviceMonitorCondition(g)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		}, timeout, interval).Should(Succeed())
	})

	// What a Prometheus selects ServiceMonitors by, how often it scrapes, and
	// whether there is a ServiceMonitor at all, is the monitor's to say.
	It("generates the ServiceMonitor as spec.serviceMonitor says, and none when it is turned off", func() {
		key := types.NamespacedName{Name: "pgpilot-orders", Namespace: ns}
		patchMonitor(`{"spec":{"serviceMonitor":{"interval":"15s","scrapeTimeout":"5s","labels":{"release":"kube-prometheus-stack"}},` +
			`"serviceMetadata":{"labels":{"team":"orders","release":"of-the-service"}}}}`)
		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), key, &sm)).To(Succeed())
			g.Expect(sm.Spec.Endpoints[0].Interval).To(BeEquivalentTo("15s"))
			g.Expect(sm.Spec.Endpoints[0].ScrapeTimeout).To(BeEquivalentTo("5s"))
			g.Expect(sm.Labels).To(HaveKeyWithValue("release", "kube-prometheus-stack"))
			g.Expect(sm.Labels).To(HaveKeyWithValue("team", "orders"))
			var svc corev1.Service
			g.Expect(admin.Get(context.TODO(), key, &svc)).To(Succeed())
			g.Expect(svc.Labels).To(HaveKeyWithValue("release", "of-the-service"))
		}, timeout, interval).Should(Succeed())

		// The API server holds the timeout to the interval.
		obj := &pgpilotv1.PgpilotMonitor{}
		obj.Name, obj.Namespace = "orders", ns
		err := admin.Patch(context.TODO(), obj, client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"serviceMonitor":{"scrapeTimeout":"20s"}}}`)))
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got: %v", err)

		// A label the monitor takes back goes from the ServiceMonitor that is
		// there, not only from one that is made anew: these labels decide
		// which Prometheus scrapes the collector.
		var before monitoringv1.ServiceMonitor
		Expect(admin.Get(context.TODO(), key, &before)).To(Succeed())
		patchMonitor(`{"spec":{"serviceMonitor":{"labels":{"release":null}},"serviceMetadata":{"labels":{"team":null}}}}`)
		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), key, &sm)).To(Succeed())
			g.Expect(sm.UID).To(Equal(before.UID), "the ServiceMonitor was replaced, not changed")
			g.Expect(sm.Labels).NotTo(HaveKey("team"))
			// Its own label gone, the one of the Service shows through.
			g.Expect(sm.Labels).To(HaveKeyWithValue("release", "of-the-service"))
			var svc corev1.Service
			g.Expect(admin.Get(context.TODO(), key, &svc)).To(Succeed())
			g.Expect(svc.Labels).NotTo(HaveKey("team"))
			g.Expect(svc.Labels).To(HaveKeyWithValue("release", "of-the-service"))
		}, timeout, interval).Should(Succeed())
		patchMonitor(`{"spec":{"serviceMetadata":{"labels":{"release":null}}}}`)
		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), key, &sm)).To(Succeed())
			g.Expect(sm.UID).To(Equal(before.UID))
			g.Expect(sm.Labels).NotTo(HaveKey("release"))
			var svc corev1.Service
			g.Expect(admin.Get(context.TODO(), key, &svc)).To(Succeed())
			g.Expect(svc.Labels).NotTo(HaveKey("release"))
		}, timeout, interval).Should(Succeed())

		patchMonitor(`{"spec":{"serviceMonitor":{"enabled":false}}}`)
		Eventually(func() bool {
			return apierrors.IsNotFound(admin.Get(context.TODO(), key, &monitoringv1.ServiceMonitor{}))
		}, timeout, interval).Should(BeTrue())
		Expect(admin.Get(context.TODO(), key, &corev1.Service{})).To(Succeed(), "the Service is still wanted")
		Eventually(func(g Gomega) {
			g.Expect(serviceMonitorCondition(g)).To(BeNil(), "a monitor that is to have no ServiceMonitor reports on none")
		}, timeout, interval).Should(Succeed())
		Eventually(func(g Gomega) {
			var events corev1.EventList
			g.Expect(admin.List(context.TODO(), &events, client.InNamespace(ns))).To(Succeed())
			var said []string
			for _, e := range events.Items {
				if e.Reason == "ScrapeTargetRemoved" {
					said = append(said, e.Message)
				}
			}
			g.Expect(said).To(ContainElement("ServiceMonitor pgpilot-orders removed: spec.serviceMonitor.enabled is false"))
		}, timeout, interval).Should(Succeed())

		// Back to what the other specs of this container start from.
		patchMonitor(`{"spec":{"serviceMonitor":null,"serviceMetadata":null}}`)
		Eventually(func(g Gomega) {
			var sm monitoringv1.ServiceMonitor
			g.Expect(admin.Get(context.TODO(), key, &sm)).To(Succeed())
			g.Expect(sm.Spec.Endpoints[0].Interval).To(BeEquivalentTo("30s"))
			g.Expect(sm.Spec.Endpoints[0].ScrapeTimeout).To(BeEquivalentTo("10s"))
			g.Expect(sm.Labels).NotTo(HaveKey("release"))
		}, timeout, interval).Should(Succeed())
	})

	// The operator of this container may run its default image and the
	// images below registry.example.com/mirror/.
	It("runs no collector for an image that is not allowed, and removes the one that ran", func() {
		monitor := &pgpilotv1.PgpilotMonitor{}
		monitor.Name, monitor.Namespace = "elsewhere", ns
		monitor.Spec.Database = pgpilotv1.DatabaseRef{
			Host: "pg.example.com", Database: "appdb",
			CredentialsSecret: &pgpilotv1.CredentialsSecretRef{Name: "db-creds"},
		}
		monitor.Spec.Metrics = pgpilotv1.MetricsSpec{Preset: "basic"}
		monitor.Spec.Sinks = pgpilotv1.SinksSpec{Prometheus: &pgpilotv1.PrometheusSink{Enabled: true}}
		monitor.Spec.Image.Repository = "evil.example.com/miner"
		Expect(admin.Create(context.TODO(), monitor)).To(Succeed())
		monitorKey := client.ObjectKeyFromObject(monitor)
		depKey := types.NamespacedName{Name: "pgpilot-elsewhere", Namespace: ns}

		ready := func(g Gomega) *metav1.Condition {
			var m pgpilotv1.PgpilotMonitor
			g.Expect(admin.Get(context.TODO(), monitorKey, &m)).To(Succeed())
			g.Expect(m.Status.ObservedGeneration).To(Equal(m.Generation))
			cond := meta.FindStatusCondition(m.Status.Conditions, "Ready")
			g.Expect(cond).NotTo(BeNil())
			return cond
		}
		refused := func(g Gomega) {
			cond := ready(g)
			g.Expect(cond.Reason).To(Equal("ImageNotAllowed"), cond.Message)
			g.Expect(cond.Message).To(ContainSubstring("registry.example.com/mirror/"))
			g.Expect(apierrors.IsNotFound(admin.Get(context.TODO(), depKey, &appsv1.Deployment{}))).To(BeTrue())
		}
		setRepository := func(repository string) {
			GinkgoHelper()
			Expect(admin.Patch(context.TODO(), monitor, client.RawPatch(types.MergePatchType,
				[]byte(`{"spec":{"image":{"repository":"`+repository+`"}}}`)))).To(Succeed())
		}

		Eventually(refused, timeout, interval).Should(Succeed())
		names, err := configMapNames(admin, monitorKey)
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(BeEmpty(), "nothing is generated for a monitor whose image is refused")

		setRepository("registry.example.com/mirror/pgwatch")
		Eventually(func(g Gomega) {
			var dep appsv1.Deployment
			g.Expect(admin.Get(context.TODO(), depKey, &dep)).To(Succeed())
			g.Expect(dep.Spec.Template.Spec.Containers[0].Image).To(Equal("registry.example.com/mirror/pgwatch:6.2.0"))
			g.Expect(ready(g).Reason).NotTo(Equal("ImageNotAllowed"))
		}, timeout, interval).Should(Succeed())

		// The monitor turns to an image that is not allowed. Nothing is
		// rolled out, and the collector it has, of an image that is, stays.
		setRepository("ghcr.io/acme/pgwatch")
		Eventually(func(g Gomega) {
			cond := ready(g)
			g.Expect(cond.Reason).To(Equal("ImageNotAllowed"), cond.Message)
			var dep appsv1.Deployment
			g.Expect(admin.Get(context.TODO(), depKey, &dep)).To(Succeed())
			g.Expect(dep.Spec.Template.Spec.Containers[0].Image).To(Equal("registry.example.com/mirror/pgwatch:6.2.0"))
		}, timeout, interval).Should(Succeed())

		// A collector that runs an image that is not allowed, as one would
		// that was rolled out before the operator had its list: it goes.
		Eventually(func(g Gomega) {
			var dep appsv1.Deployment
			g.Expect(admin.Get(context.TODO(), depKey, &dep)).To(Succeed())
			dep.Spec.Template.Spec.Containers[0].Image = "ghcr.io/acme/pgwatch:6.2.0"
			g.Expect(admin.Update(context.TODO(), &dep)).To(Succeed())
		}, timeout, interval).Should(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(admin.Get(context.TODO(), depKey, &appsv1.Deployment{}))
		}, timeout, interval).Should(BeTrue())
		Eventually(func(g Gomega) {
			var events corev1.EventList
			g.Expect(admin.List(context.TODO(), &events, client.InNamespace(ns))).To(Succeed())
			var said []string
			for _, e := range events.Items {
				if e.Reason == "CollectorRemoved" && e.InvolvedObject.Name == "elsewhere" {
					said = append(said, e.Message)
				}
			}
			g.Expect(said).To(ConsistOf("Deployment pgpilot-elsewhere removed: it names an image that is not of a " +
				"repository the operator is allowed to run"))
		}, timeout, interval).Should(Succeed())

		// The monitor of the other specs names no image. It runs, and under
		// a list its pod names the registry of the default image.
		var orders appsv1.Deployment
		Expect(admin.Get(context.TODO(), types.NamespacedName{Name: "pgpilot-orders", Namespace: ns}, &orders)).To(Succeed())
		Expect(orders.Spec.Template.Spec.Containers[0].Image).To(Equal("docker.io/cybertecpostgresql/pgwatch:6.2.0"))
		// Nothing collects garbage in this API server: what the monitor
		// leaves behind would be in the way of the specs that follow.
		Expect(admin.Delete(context.TODO(), monitor)).To(Succeed())
		labelled := client.MatchingLabels{builder.LabelMonitorName: "elsewhere"}
		for _, kind := range []client.Object{&monitoringv1.ServiceMonitor{}, &corev1.Service{}, &corev1.ConfigMap{}} {
			Expect(admin.DeleteAllOf(context.TODO(), kind, client.InNamespace(ns), labelled)).To(Succeed())
		}
	})

	It("keeps only its own ServiceMonitors in the cache", func() {
		foreign := &monitoringv1.ServiceMonitor{}
		foreign.Name, foreign.Namespace = "someone-elses", ns
		foreign.Spec.Selector = metav1.LabelSelector{MatchLabels: map[string]string{"app": "other"}}
		foreign.Spec.Endpoints = []monitoringv1.Endpoint{{Port: "http"}}
		Expect(admin.Create(context.TODO(), foreign)).To(Succeed())

		Eventually(func(g Gomega) {
			var cached monitoringv1.ServiceMonitorList
			g.Expect(monitorCache.List(context.TODO(), &cached, client.InNamespace(ns))).To(Succeed())
			names := make([]string, 0, len(cached.Items))
			for _, sm := range cached.Items {
				names = append(names, sm.Name)
			}
			g.Expect(names).To(ConsistOf("pgpilot-orders"))
		}, timeout, interval).Should(Succeed())
	})

	// The operator decides when it starts whether the cluster has
	// ServiceMonitors. Uninstalling the prometheus-operator later made every
	// reconcile fail before it wrote a status, for something the collector
	// does not need. Last spec of this container: it takes the API away.
	It("goes on reconciling when the cluster stops serving ServiceMonitors", func() {
		crd := &unstructured.Unstructured{}
		crd.SetAPIVersion("apiextensions.k8s.io/v1")
		crd.SetKind("CustomResourceDefinition")
		crd.SetName("servicemonitors.monitoring.coreos.com")
		Expect(admin.Delete(context.TODO(), crd)).To(Succeed())
		Eventually(func() bool {
			return apierrors.IsNotFound(admin.Get(context.TODO(), client.ObjectKeyFromObject(crd), crd))
		}, timeout, interval).Should(BeTrue())

		// A change of the spec that has to reach the collector all the same.
		patchMonitor(`{"spec":{"database":{"host":"pg-new.example.com"}}}`)

		Eventually(func(g Gomega) {
			cond := serviceMonitorCondition(g)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse), cond.Message)
			g.Expect(cond.Reason).To(Equal("ServiceMonitorAPIMissing"))
			g.Expect(cond.Message).To(ContainSubstring("no longer serves monitoring.coreos.com/v1"))
		}, timeout, interval).Should(Succeed())

		Eventually(func(g Gomega) {
			cm, err := mountedConfigMap(admin, types.NamespacedName{Name: "orders", Namespace: ns})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(cm.Data[builder.SourcesKey]).To(ContainSubstring("pg-new.example.com"))
		}, timeout, interval).Should(Succeed())

		var m pgpilotv1.PgpilotMonitor
		Expect(admin.Get(context.TODO(), types.NamespacedName{Name: "orders", Namespace: ns}, &m)).To(Succeed())
		ready := meta.FindStatusCondition(m.Status.Conditions, "Ready")
		Expect(ready).NotTo(BeNil())
		Expect(ready.Reason).To(Equal("RolloutInProgress"), "the collector is rolled out as if nothing had happened: %s", ready.Message)

		Eventually(func(g Gomega) {
			var events corev1.EventList
			g.Expect(admin.List(context.TODO(), &events, client.InNamespace(ns))).To(Succeed())
			g.Expect(events.Items).To(ContainElement(SatisfyAll(
				HaveField("InvolvedObject.Name", "orders"),
				HaveField("Reason", "ServiceMonitorAPIMissing"),
				HaveField("Type", corev1.EventTypeWarning),
			)))
		}, timeout, interval).Should(Succeed())
	})
})
