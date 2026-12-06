//go:build e2e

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

package e2e

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jamalshahverdiev/pgpilot-operator/test/utils"
)

// What only a cluster can show: that the operator, with the role it is
// deployed with, turns a monitor into a pod the kubelet runs under the
// restricted Pod Security Standard, that pgwatch in that pod accepts the
// configuration and reaches a real PostgreSQL, that its measurements arrive
// at the Service, that a changed library reaches the running collector, and
// that the garbage collector takes everything away with the monitor.
const (
	// monitorNamespace is where the monitor and its collector live. It
	// enforces the restricted Pod Security Standard.
	monitorNamespace = "e2e-monitors"
	// databaseNamespace holds the PostgreSQL the monitor watches.
	databaseNamespace = "e2e-database"
	monitorName       = "orders"
	// collectorName is the name of what the operator generates for it.
	collectorName = "pgpilot-" + monitorName
	libraryName   = "shop"
)

// The manifests, which hack/integration-test.sh applies as well.
const (
	databaseManifest         = "test/e2e/testdata/database.yaml"
	libraryManifest          = "test/e2e/testdata/library.yaml"
	libraryWithUsersManifest = "test/e2e/testdata/library-with-users.yaml"
	monitorManifest          = "test/e2e/testdata/monitor.yaml"
)

func kubectl(args ...string) (string, error) {
	return utils.Run(exec.Command("kubectl", args...))
}

// kubectlApply applies a manifest of the repository.
func kubectlApply(file string) {
	GinkgoHelper()
	_, err := kubectl("apply", "-f", file)
	Expect(err).NotTo(HaveOccurred(), "Failed to apply %s", file)
}

// scrape reads /metrics of the collector through the API server, as a
// Prometheus would read it from the Service.
func scrape() (string, error) {
	return kubectl("get", "--request-timeout=10s", "--raw", fmt.Sprintf(
		"/api/v1/namespaces/%s/services/%s:9187/proxy/metrics", monitorNamespace, collectorName))
}

// sample returns the value of the series of a metric that the monitor's
// database reports, and the labels of that series.
func sample(g Gomega, metrics, name string) (value float64, labels string) {
	return sampleOf(g, metrics, name, monitorName)
}

// sampleOf returns the series of a metric under one dbname: that of the
// monitor, or of one of its additional databases.
func sampleOf(g Gomega, metrics, name, dbname string) (value float64, labels string) {
	var series [][]string
	for _, found := range regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(name)+`\{([^}]*)\} (\S+)`).
		FindAllStringSubmatch(metrics, -1) {
		if strings.Contains(found[1], `dbname="`+dbname+`"`) {
			series = append(series, found)
		}
	}
	g.Expect(series).To(HaveLen(1), "series %s of %s among what pgwatch serves:\n%s",
		name, dbname, pgwatchLines(metrics, name, 60))
	value, err := strconv.ParseFloat(series[0][2], 64)
	g.Expect(err).NotTo(HaveOccurred(), "the value of %s", name)
	return value, series[0][1]
}

// pgwatchLines returns the samples of pgwatch in a scrape, n at most and
// those of the series looked for first: the scrape begins with pages of the
// Go runtime's own.
func pgwatchLines(metrics, name string, n int) string {
	var lines, others []string
	for line := range strings.SplitSeq(metrics, "\n") {
		switch {
		case strings.HasPrefix(line, name):
			lines = append(lines, line)
		case strings.HasPrefix(line, "pgwatch_"):
			others = append(others, line)
		}
	}
	lines = append(lines, others...)
	if len(lines) > n {
		lines = append(lines[:n], fmt.Sprintf("... (%d more)", len(lines)-n))
	}
	if len(lines) == 0 {
		return "(no pgwatch_ sample at all)"
	}
	return strings.Join(lines, "\n")
}

// mountedConfigMap returns the name of the ConfigMap the collector's pod
// template mounts: a name for each configuration.
func mountedConfigMap(g Gomega) string {
	name, err := kubectl("get", "deployment", collectorName, "-n", monitorNamespace,
		"-o", "jsonpath={.spec.template.spec.volumes[?(@.configMap)].configMap.name}")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(name).To(HavePrefix(collectorName+"-config-"), "the ConfigMap of the collector")
	return name
}

// expectNoRefusals reads the whole log of the operator and fails on a
// request the API server refused: that is how a rule missing from the role
// of the install shows, long after the operator has started.
func expectNoRefusals(deployment, namespace string) {
	GinkgoHelper()
	log, err := kubectl("logs", deployment, "-n", namespace, "--tail=-1")
	Expect(err).NotTo(HaveOccurred(), "the log of the operator")
	Expect(log).To(ContainSubstring("orders"), "the log says nothing of the monitor of the suite")
	for line := range strings.SplitSeq(log, "\n") {
		Expect(strings.ToLower(line)).NotTo(Or(ContainSubstring("forbidden"), ContainSubstring("unauthorized")),
			"the API server refused the operator something")
	}
}

// collectorPod returns the name of the pod the monitor reports as its
// collector.
func collectorPod(g Gomega) string {
	pod, err := kubectl("get", "pgpilotmonitor", monitorName, "-n", monitorNamespace,
		"-o", "jsonpath={.status.podName}")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(pod).NotTo(BeEmpty(), "the monitor names no pod")
	return pod
}

func monitorOfARealDatabase() {
	BeforeAll(func() {
		By("creating a namespace for the database, and one for the monitor that enforces restricted pods")
		for _, ns := range []string{databaseNamespace, monitorNamespace} {
			_, err := kubectl("create", "ns", ns)
			Expect(err).NotTo(HaveOccurred())
		}
		_, err := kubectl("label", "--overwrite", "ns", monitorNamespace,
			"pod-security.kubernetes.io/enforce=restricted")
		Expect(err).NotTo(HaveOccurred())

		By("starting PostgreSQL with the test database of hack/testdb")
		_, err = kubectl("create", "configmap", "testdb-init", "-n", databaseNamespace,
			"--from-file=primary.sql=hack/testdb/init/primary.sql")
		Expect(err).NotTo(HaveOccurred())
		kubectlApply(databaseManifest)
		_, err = kubectl("rollout", "status", "deployment/postgres", "-n", databaseNamespace, "--timeout=5m")
		Expect(err).NotTo(HaveOccurred(), "PostgreSQL did not become ready")
	})

	AfterAll(func() {
		By("removing the monitor's and the database's namespaces")
		_, _ = kubectl("delete", "ns", monitorNamespace, databaseNamespace, "--ignore-not-found", "--timeout=3m")
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for what, args := range map[string][]string{
			"The monitor":        {"get", "pgpilotmonitor,pgpilotmetriclibrary", "-n", monitorNamespace, "-o", "yaml"},
			"What it generated":  {"get", "deployment,replicaset,pod,service,configmap", "-n", monitorNamespace, "-o", "wide"},
			"Its events":         {"get", "events", "-n", monitorNamespace, "--sort-by=.lastTimestamp"},
			"The collector log":  {"logs", "deployment/" + collectorName, "-n", monitorNamespace, "--tail=100"},
			"The database":       {"get", "pod", "-n", databaseNamespace, "-o", "wide"},
			"The database's log": {"logs", "deployment/postgres", "-n", databaseNamespace, "--tail=40"},
		} {
			out, err := kubectl(args...)
			_, _ = fmt.Fprintf(GinkgoWriter, "%s:\n%s\n(%v)\n", what, out, err)
		}
	})

	It("becomes Ready once its collector runs", func() {
		By("creating the library, the Secret and the monitor")
		kubectlApply(libraryManifest)
		kubectlApply(monitorManifest)

		By("waiting for the monitor to report Ready")
		_, err := kubectl("wait", "pgpilotmonitor/"+monitorName, "-n", monitorNamespace,
			"--for=condition=Ready", "--timeout=5m")
		Expect(err).NotTo(HaveOccurred(), "the monitor did not become Ready")

		By("checking that what it reports is what runs")
		Eventually(func(g Gomega) {
			ready, err := kubectl("get", "pgpilotmonitor", monitorName, "-n", monitorNamespace,
				"-o", "jsonpath={.status.ready}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(Equal("true"))

			phase, err := kubectl("get", "pod", collectorPod(g), "-n", monitorNamespace,
				"-o", "jsonpath={.status.phase} {.status.containerStatuses[0].ready} {.spec.containers[0].image}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(phase).To(HavePrefix("Running true "), "the collector pod")
			g.Expect(phase).To(ContainSubstring("pgwatch:"), "the image of the collector")
		}, time.Minute, time.Second).Should(Succeed())

		By("checking that the operator said so in an event of the monitor")
		Eventually(func(g Gomega) {
			events, err := kubectl("get", "events", "-n", monitorNamespace, "-o", "name",
				"--field-selector", "involvedObject.kind=PgpilotMonitor,involvedObject.name="+monitorName)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(events)).NotTo(BeEmpty(), "the operator recorded no event for the monitor")
		}, time.Minute, time.Second).Should(Succeed())

		By("checking that the library says it is in use and valid")
		valid, err := kubectl("get", "pgpilotmetriclibrary", libraryName, "-n", monitorNamespace,
			"-o", `jsonpath={.status.conditions[?(@.type=="Valid")].status}`)
		Expect(err).NotTo(HaveOccurred())
		Expect(valid).To(Equal("True"))
	})

	It("serves what pgwatch measures in the database: its preset, and the metric of the library", func() {
		Eventually(func(g Gomega) {
			metrics, err := scrape()
			g.Expect(err).NotTo(HaveOccurred(), "the metrics of the collector")

			// The preset: the collector reached the database.
			up, labels := sample(g, metrics, "pgwatch_instance_up")
			g.Expect(up).To(BeEquivalentTo(1), "pgwatch_instance_up")
			// Whose series it is, and the tag the monitor asked for.
			g.Expect(labels).To(ContainSubstring(`dbname="` + monitorName + `"`))
			g.Expect(labels).To(ContainSubstring(`namespace="` + monitorNamespace + `"`))
			g.Expect(labels).To(ContainSubstring(`env="e2e"`))

			// The library: its SQL ran as the monitoring role, in the
			// database of hack/testdb, which has 100000 orders to start with.
			orders, labels := sample(g, metrics, "pgwatch_e2e_orders_total")
			g.Expect(orders).To(BeNumerically(">=", 1000), "the number of orders")
			g.Expect(labels).To(ContainSubstring(`dbname="` + monitorName + `"`))

			g.Expect(metrics).NotTo(ContainSubstring("pgwatch_e2e_users_total"),
				"a metric the library does not have yet")
		}, 3*time.Minute, 2*time.Second).Should(Succeed())
	})

	// The monitor lists a second database of the server. It is read by the
	// same pod, through a connection of its own, and its series carry a
	// dbname of their own.
	It("serves the additional database of the monitor from the same collector", func() {
		const additional = monitorName + "_maintenance"
		Eventually(func(g Gomega) {
			metrics, err := scrape()
			g.Expect(err).NotTo(HaveOccurred(), "the metrics of the collector")

			up, labels := sampleOf(g, metrics, "pgwatch_instance_up", additional)
			g.Expect(up).To(BeEquivalentTo(1), "pgwatch_instance_up of the additional database")
			// The namespace, and the tag of spec.database.
			g.Expect(labels).To(ContainSubstring(`namespace="` + monitorNamespace + `"`))
			g.Expect(labels).To(ContainSubstring(`env="e2e"`))

			// What it lists is measured in that database, not in the
			// database of the monitor: the two have different sizes.
			size, _ := sampleOf(g, metrics, "pgwatch_db_size_size_b", additional)
			ofTheMonitor, _ := sample(g, metrics, "pgwatch_db_size_size_b")
			g.Expect(size).To(BeNumerically(">", 0))
			g.Expect(size).NotTo(Equal(ofTheMonitor), "the size of the additional database is that of the monitor's")

			// And what spec.metrics collects is not collected from it.
			g.Expect(metrics).NotTo(MatchRegexp(`(?m)^pgwatch_e2e_orders_total\{[^}]*dbname="` + additional + `"`))
			g.Expect(metrics).NotTo(MatchRegexp(`(?m)^pgwatch_wal_[a-z_]+\{[^}]*dbname="` + additional + `"`))
		}, 3*time.Minute, 2*time.Second).Should(Succeed())

		pods, err := kubectl("get", "pods", "-n", monitorNamespace, "-l", "pgpilot.io/monitor="+monitorName,
			"--field-selector=status.phase=Running", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Fields(pods)).To(HaveLen(1), "one collector pod for the two databases")
	})

	It("collects a metric added to the library, without the monitor being touched", func() {
		generation, err := kubectl("get", "pgpilotmonitor", monitorName, "-n", monitorNamespace,
			"-o", "jsonpath={.metadata.generation}")
		Expect(err).NotTo(HaveOccurred())
		var before, configuration string
		Eventually(func(g Gomega) { before, configuration = collectorPod(g), mountedConfigMap(g) }).Should(Succeed())

		By("adding a metric to the library")
		kubectlApply(libraryWithUsersManifest)

		// The operator watches libraries. Without that the change would
		// arrive too, minutes later, when the monitor is next looked at.
		By("checking that the operator gives the collector a new configuration at once")
		Eventually(func(g Gomega) {
			g.Expect(mountedConfigMap(g)).NotTo(Equal(configuration), "the collector still mounts the configuration from before")
		}, time.Minute, time.Second).Should(Succeed())

		By("waiting for the new metric at the Service")
		Eventually(func(g Gomega) {
			metrics, err := scrape()
			g.Expect(err).NotTo(HaveOccurred())
			users, _ := sample(g, metrics, "pgwatch_e2e_users_total")
			g.Expect(users).To(BeNumerically(">=", 1000), "the number of users")
			// The metric that was there is still there.
			_, _ = sample(g, metrics, "pgwatch_e2e_orders_total")
		}, 5*time.Minute, 2*time.Second).Should(Succeed())

		By("checking that the collector was replaced, and the monitor is Ready with the new one")
		Eventually(func(g Gomega) {
			g.Expect(collectorPod(g)).NotTo(Equal(before), "the collector pod is the one from before the change")
			ready, err := kubectl("get", "pgpilotmonitor", monitorName, "-n", monitorNamespace,
				"-o", "jsonpath={.status.ready} {.metadata.generation}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(Equal("true "+generation), "ready, and not changed by anyone")
		}, 3*time.Minute, 2*time.Second).Should(Succeed())
	})

	// Only a cluster has a Deployment controller and a kubelet: that
	// Recreate is set on the Deployment is shown elsewhere, that it then
	// never runs two collectors at once is shown here.
	It("stops its collector before it starts the next one when it asks for Recreate", func() {
		var before string
		Eventually(func(g Gomega) { before = collectorPod(g) }).Should(Succeed())

		By("asking for Recreate and for another configuration in one change")
		_, err := kubectl("patch", "pgpilotmonitor", monitorName, "-n", monitorNamespace, "--type=merge",
			"-p", `{"spec":{"rollout":{"strategy":"Recreate"},"database":{"customTags":{"env":"recreated"}}}}`)
		Expect(err).NotTo(HaveOccurred())

		By("counting the collector pods that are not on their way out, until the new one is ready")
		most, seen := 0, map[string]bool{}
		Eventually(func(g Gomega) {
			out, err := kubectl("get", "pods", "-n", monitorNamespace, "-l", "pgpilot.io/monitor="+monitorName,
				"-o", "json")
			g.Expect(err).NotTo(HaveOccurred())
			var pods struct {
				Items []struct {
					Metadata struct {
						Name              string  `json:"name"`
						DeletionTimestamp *string `json:"deletionTimestamp"`
					} `json:"metadata"`
				} `json:"items"`
			}
			g.Expect(json.Unmarshal([]byte(out), &pods)).To(Succeed())
			running := 0
			for _, pod := range pods.Items {
				seen[pod.Metadata.Name] = true
				if pod.Metadata.DeletionTimestamp == nil {
					running++
				}
			}
			most = max(most, running)

			state, err := kubectl("get", "pgpilotmonitor", monitorName, "-n", monitorNamespace,
				"-o", "jsonpath={.status.ready} {.status.podName}")
			g.Expect(err).NotTo(HaveOccurred())
			ready, pod, _ := strings.Cut(state, " ")
			g.Expect(ready).To(Equal("true"))
			g.Expect(pod).NotTo(BeElementOf("", before), "the collector pod is the one from before the change")
		}, 3*time.Minute, 250*time.Millisecond).Should(Succeed())
		Expect(most).To(Equal(1), "collector pods at one time; seen in all: %v", seen)
		Expect(len(seen)).To(BeNumerically(">=", 2), "the old pod and the new one were both seen")

		strategy, err := kubectl("get", "deployment", collectorName, "-n", monitorNamespace,
			"-o", "jsonpath={.spec.strategy.type} {.spec.strategy.rollingUpdate}")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(strategy)).To(Equal("Recreate"))

		By("checking that the new collector serves the changed tag")
		Eventually(func(g Gomega) {
			metrics, err := scrape()
			g.Expect(err).NotTo(HaveOccurred())
			_, labels := sample(g, metrics, "pgwatch_e2e_orders_total")
			g.Expect(labels).To(ContainSubstring(`env="recreated"`))
		}, 3*time.Minute, 2*time.Second).Should(Succeed())
	})

	It("leaves nothing behind when it is deleted", func() {
		generated := []string{"get", "deployment,replicaset,pod,service,configmap", "-n", monitorNamespace,
			"-l", "app.kubernetes.io/name=pgpilot-monitor", "-o", "name"}
		before, err := kubectl(generated...)
		Expect(err).NotTo(HaveOccurred())
		for _, kind := range []string{"deployment.apps/", "replicaset.apps/", "pod/", "service/", "configmap/"} {
			Expect(before).To(ContainSubstring(kind+collectorName), "what the monitor generated")
		}

		_, err = kubectl("delete", "pgpilotmonitor", monitorName, "-n", monitorNamespace, "--timeout=1m")
		Expect(err).NotTo(HaveOccurred(), "the monitor could not be deleted")

		Eventually(func(g Gomega) {
			left, err := kubectl(generated...)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(left)).To(BeEmpty(), "objects of the deleted monitor")
		}, 3*time.Minute, 2*time.Second).Should(Succeed())

		// The Secret is the user's, and stays.
		_, err = kubectl("get", "secret", "orders-credentials", "-n", monitorNamespace)
		Expect(err).NotTo(HaveOccurred(), "the credentials Secret went with the monitor")
	})
}
