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
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jamalshahverdiev/pgpilot-operator/test/utils"
)

// The chart is how most installs are made, and its roles are written by
// hand. What the render tests (test/chart) cannot show is here: that the API
// server grants the operator, through those roles, what it needs to run a
// monitor and to check who scrapes its metrics, and grants a scraper and a
// user what the chart's roles for them say.
const (
	// The release of the quickstart: its objects carry its name.
	helmRelease   = "pgpilot-operator"
	helmNamespace = "pgpilot-system"

	helmMetricsService = helmRelease + "-metrics"
	helmMetricsReader  = helmRelease + "-metrics-reader"
	helmEditRole       = helmRelease + "-edit"
	helmViewRole       = helmRelease + "-view"

	scraperBinding = "e2e-pgpilot-metrics-reader"
	userNamespace  = "e2e-users"
)

func helm(args ...string) (string, error) {
	binary := os.Getenv("HELM")
	if binary == "" {
		binary = "helm"
	}
	return utils.Run(exec.Command(binary, args...))
}

// canI asks the API server whether a user may do something in a namespace.
// The resource is "pgpilotmonitors", or "pgpilotmonitors/status" for the
// subresource.
func canI(user, verb, resource, namespace string) string {
	GinkgoHelper()
	args := []string{"auth", "can-i", verb, resource, "-n", namespace, "--as", user}
	// kubectl reads TYPE/NAME as an object of that name.
	if kind, subresource, found := strings.Cut(resource, "/"); found {
		args = []string{"auth", "can-i", verb, kind, "--subresource=" + subresource, "-n", namespace, "--as", user}
	}
	out, _ := utils.Run(exec.Command("kubectl", args...))
	return strings.TrimSpace(out)
}

var _ = Describe("Helm chart", Ordered, func() {
	BeforeAll(func() {
		By("creating the namespace of the release, which admits restricted pods only")
		_, err := kubectl("create", "ns", helmNamespace)
		Expect(err).NotTo(HaveOccurred())
		_, err = kubectl("label", "--overwrite", "ns", helmNamespace, "pod-security.kubernetes.io/enforce=restricted")
		Expect(err).NotTo(HaveOccurred())

		By("installing the chart with the image under test")
		repository, tag, found := strings.Cut(managerImage, ":")
		Expect(found).To(BeTrue(), "the manager image %q has no tag", managerImage)
		_, err = helm("install", helmRelease, "charts/pgpilot-operator", "--namespace", helmNamespace,
			"--set", "image.repository="+repository, "--set", "image.tag="+tag,
			"--wait", "--timeout", "3m")
		Expect(err).NotTo(HaveOccurred(), "Failed to install the chart")
	})

	AfterAll(func() {
		By("removing what the specs created")
		_, _ = kubectl("delete", "clusterrolebinding", scraperBinding, "--ignore-not-found")
		_, _ = kubectl("delete", "ns", userNamespace, "--ignore-not-found", "--timeout=2m")

		By("uninstalling the release, and the CRDs it leaves in place")
		_, _ = helm("uninstall", helmRelease, "--namespace", helmNamespace, "--wait", "--timeout", "2m")
		_, _ = kubectl("delete", "crd", "pgpilotmonitors.pgpilot.io", "pgpilotmetriclibraries.pgpilot.io",
			"--ignore-not-found", "--timeout=2m")
		_, _ = kubectl("delete", "ns", helmNamespace, "--ignore-not-found", "--timeout=2m")
	})

	AfterEach(func() {
		if !CurrentSpecReport().Failed() {
			return
		}
		for what, args := range map[string][]string{
			"The release":      {"get", "all,serviceaccount", "-n", helmNamespace, "-o", "wide"},
			"The operator log": {"logs", "deployment/" + helmRelease, "-n", helmNamespace, "--tail=100"},
			"Its events":       {"get", "events", "-n", helmNamespace, "--sort-by=.lastTimestamp"},
			"The chart's roles": {"get", "clusterrole,clusterrolebinding", "-l",
				"app.kubernetes.io/instance=" + helmRelease},
		} {
			out, err := kubectl(args...)
			_, _ = fmt.Fprintf(GinkgoWriter, "%s:\n%s\n(%v)\n", what, out, err)
		}
	})

	It("runs the operator where only restricted pods are admitted", func() {
		out, err := kubectl("get", "deployment", helmRelease, "-n", helmNamespace,
			"-o", "jsonpath={.status.availableReplicas} {.spec.template.spec.containers[0].image}")
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(Equal("1 " + managerImage))

		By("checking that it logs for a log pipeline, and says nothing it should not have to")
		Eventually(func(g Gomega) {
			log, err := kubectl("logs", "deployment/"+helmRelease, "-n", helmNamespace)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(log).To(ContainSubstring(`"msg":"Serving metrics server"`), "a JSON line of the metrics server")
			g.Expect(log).NotTo(ContainSubstring(`"level":"error"`), "an error in the log of a fresh install")
			g.Expect(log).NotTo(ContainSubstring("forbidden"), "something the chart's role does not allow")
		}, 2*time.Minute, 2*time.Second).Should(Succeed())
	})

	// The metrics endpoint asks the API server who is scraping, with the
	// role the chart gives the operator for that, and lets in whoever holds
	// the role the chart makes for scrapers.
	It("serves its metrics to a scraper with the metrics-reader role, and to nobody else", func() {
		By("creating two ServiceAccounts, and binding the metrics-reader role to one of them")
		for _, account := range []string{"scraper", "stranger"} {
			_, err := kubectl("create", "serviceaccount", account, "-n", helmNamespace)
			Expect(err).NotTo(HaveOccurred())
		}
		_, err := kubectl("create", "clusterrolebinding", scraperBinding, "--clusterrole="+helmMetricsReader,
			"--serviceaccount="+helmNamespace+":scraper")
		Expect(err).NotTo(HaveOccurred(), "the chart's metrics-reader role cannot be bound")

		token := func(account string) string {
			GinkgoHelper()
			out, err := exec.Command("kubectl", "create", "token", account, "-n", helmNamespace).Output()
			Expect(err).NotTo(HaveOccurred(), "a token for %s", account)
			return strings.TrimSpace(string(out))
		}
		url := fmt.Sprintf("https://%s.%s.svc:8443/metrics", helmMetricsService, helmNamespace)
		script := fmt.Sprintf(`
code() { curl -sk -o /tmp/body -w '%%{http_code}' "$@" %[1]s; }
echo "scraper=$(code -H 'Authorization: Bearer %[2]s')"
grep -c '^controller_runtime_' /tmp/body | sed 's/^/series=/'
echo "stranger=$(code -H 'Authorization: Bearer %[3]s')"
echo "nobody=$(code)"
`, url, token("scraper"), token("stranger"))

		By("scraping the endpoint from a pod, as each of them and as nobody")
		overrides := fmt.Sprintf(`{"spec": {"containers": [{
			"name": "curl", "image": %q, "command": ["/bin/sh", "-c"], "args": [%q],
			"volumeMounts": [{"name": "tmp", "mountPath": "/tmp"}],
			"securityContext": {"readOnlyRootFilesystem": true, "allowPrivilegeEscalation": false,
				"capabilities": {"drop": ["ALL"]}, "runAsNonRoot": true, "runAsUser": 1000,
				"seccompProfile": {"type": "RuntimeDefault"}}}],
			"volumes": [{"name": "tmp", "emptyDir": {}}]}}`, curlImage, script)
		// Not through utils.Run, which writes the command, and with it the
		// tokens, into the log of the suite.
		created, err := exec.Command("kubectl", "run", "curl-helm-metrics", "--restart=Never", "-n", helmNamespace,
			"--image="+curlImage, "--overrides", overrides).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "Failed to create the curl pod: %s", created)

		Eventually(func(g Gomega) {
			phase, err := kubectl("get", "pod", "curl-helm-metrics", "-n", helmNamespace, "-o", "jsonpath={.status.phase}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(phase).To(Equal("Succeeded"))
		}, 3*time.Minute, time.Second).Should(Succeed())

		out, err := kubectl("logs", "curl-helm-metrics", "-n", helmNamespace)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("scraper=200"), "the scraper with the role")
		Expect(out).To(MatchRegexp(`series=[1-9]`), "the metrics of the controllers")
		Expect(out).To(ContainSubstring("stranger=403"), "an account without the role")
		Expect(out).To(ContainSubstring("nobody=401"), "a request without a token")
	})

	// The roles for people: bound to nobody by the chart, and what they say
	// once someone binds them.
	It("gives the people who are bound to its roles what the roles say, and nobody else anything", func() {
		_, err := kubectl("create", "ns", userNamespace)
		Expect(err).NotTo(HaveOccurred())

		for _, user := range []string{"e2e-writer", "e2e-reader"} {
			Expect(canI(user, "get", "pgpilotmonitors", userNamespace)).To(Equal("no"), "%s before any binding", user)
		}
		_, err = kubectl("create", "rolebinding", "writers", "-n", userNamespace,
			"--clusterrole="+helmEditRole, "--user=e2e-writer")
		Expect(err).NotTo(HaveOccurred())
		_, err = kubectl("create", "rolebinding", "readers", "-n", userNamespace,
			"--clusterrole="+helmViewRole, "--user=e2e-reader")
		Expect(err).NotTo(HaveOccurred())

		for _, resource := range []string{"pgpilotmonitors", "pgpilotmetriclibraries"} {
			for _, verb := range []string{"create", "update", "patch", "delete", "get", "list", "watch"} {
				Expect(canI("e2e-writer", verb, resource, userNamespace)).To(Equal("yes"), "writer: %s %s", verb, resource)
			}
			for _, verb := range []string{"get", "list", "watch"} {
				Expect(canI("e2e-reader", verb, resource, userNamespace)).To(Equal("yes"), "reader: %s %s", verb, resource)
			}
			for _, verb := range []string{"create", "update", "patch", "delete"} {
				Expect(canI("e2e-reader", verb, resource, userNamespace)).To(Equal("no"), "reader: %s %s", verb, resource)
			}
			// The status is the operator's to write.
			for _, user := range []string{"e2e-writer", "e2e-reader"} {
				Expect(canI(user, "get", resource+"/status", userNamespace)).To(Equal("yes"))
				Expect(canI(user, "update", resource+"/status", userNamespace)).To(Equal("no"))
			}
		}
		// The roles say nothing of Secrets, and nothing outside the namespace.
		for _, user := range []string{"e2e-writer", "e2e-reader"} {
			Expect(canI(user, "get", "secrets", userNamespace)).To(Equal("no"))
			Expect(canI(user, "get", "pgpilotmonitors", "default")).To(Equal("no"))
		}
		// Nothing was added to the built-in roles: aggregation is off.
		for _, role := range []string{"admin", "edit", "view"} {
			rules, err := kubectl("get", "clusterrole", role, "-o", "jsonpath={.rules[*].apiGroups}")
			Expect(err).NotTo(HaveOccurred())
			Expect(rules).NotTo(ContainSubstring("pgpilot.io"), "the built-in role %s", role)
		}
	})

	// The operator at work with the chart's role.
	Context("A PgpilotMonitor of a real database", monitorOfARealDatabase)

	// After everything above: a rule the hand-written role lacks shows in
	// the log of the operator, and nowhere else.
	It("was refused nothing by the API server", func() {
		expectNoRefusals("deployment/"+helmRelease, helmNamespace)
	})

	// Last: it changes how the release is installed.
	Context("Installed without inline credentials", Ordered, operatorThatWritesNoSecrets)
})

const (
	noWritesNamespace = "e2e-no-secret-writes"
	// Two monitors of a database that does not exist: Ready says that the
	// collector runs, not that it reaches anything.
	noWritesManifest = `
apiVersion: v1
kind: Secret
metadata:
  name: own-credentials
  namespace: ` + noWritesNamespace + `
stringData:
  username: pgwatch
  password: e2e-password
---
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: by-secret
  namespace: ` + noWritesNamespace + `
spec:
  database:
    host: db.e2e.invalid
    database: app
    credentialsSecret:
      name: own-credentials
  metrics:
    preset: basic
  sinks:
    prometheus:
      enabled: true
---
apiVersion: pgpilot.io/v1
kind: PgpilotMonitor
metadata:
  name: inline
  namespace: ` + noWritesNamespace + `
spec:
  database:
    host: db.e2e.invalid
    database: app
    username: pgwatch
    password: e2e-password
  metrics:
    preset: basic
  sinks:
    prometheus:
      enabled: true
`
)

// credentials.inline=false takes create, patch and delete on Secrets out of
// the operator's role and tells the operator to do without them. The render
// tests show the role and the flag; that an operator under that role still
// runs a monitor, and is refused nothing, only an API server can show.
func operatorThatWritesNoSecrets() {
	const operator = "system:serviceaccount:" + helmNamespace + ":" + helmRelease

	BeforeAll(func() {
		By("upgrading the release to one whose operator writes no Secrets")
		_, err := helm("upgrade", helmRelease, "charts/pgpilot-operator", "--namespace", helmNamespace,
			"--reuse-values", "--set", "credentials.inline=false", "--wait", "--timeout", "3m")
		Expect(err).NotTo(HaveOccurred(), "Failed to upgrade the release")
		_, err = kubectl("create", "ns", noWritesNamespace)
		Expect(err).NotTo(HaveOccurred())
	})

	AfterAll(func() {
		_, _ = kubectl("delete", "ns", noWritesNamespace, "--ignore-not-found", "--timeout=2m")
	})

	It("leaves the operator the right to read a Secret, and no other", func() {
		Expect(canI(operator, "get", "secrets", noWritesNamespace)).To(Equal("yes"))
		for _, verb := range []string{"create", "patch", "delete", "update", "list", "watch"} {
			Expect(canI(operator, verb, "secrets", noWritesNamespace)).To(Equal("no"), "%s secrets", verb)
		}
		args, err := kubectl("get", "deployment", helmRelease, "-n", helmNamespace,
			"-o", "jsonpath={.spec.template.spec.containers[0].args}")
		Expect(err).NotTo(HaveOccurred())
		Expect(args).To(ContainSubstring(`"--inline-credentials=false"`))
	})

	It("rolls out a monitor that names a Secret, and not one with inline credentials", func() {
		cmd := exec.Command("kubectl", "apply", "-f", "-")
		cmd.Stdin = strings.NewReader(noWritesManifest)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to create the monitors")

		By("waiting for the monitor with a Secret of its own")
		_, err = kubectl("wait", "pgpilotmonitor/by-secret", "-n", noWritesNamespace,
			"--for=condition=Ready", "--timeout=5m")
		Expect(err).NotTo(HaveOccurred(), "the monitor did not become Ready")

		By("checking what the monitor with inline credentials reports")
		Eventually(func(g Gomega) {
			reason, err := kubectl("get", "pgpilotmonitor", "inline", "-n", noWritesNamespace,
				"-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status} {.status.conditions[?(@.type=="Ready")].reason}`)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(reason).To(Equal("False InlineCredentialsDisabled"))
		}, 2*time.Minute, 2*time.Second).Should(Succeed())

		By("checking that nothing was made for it")
		made, err := kubectl("get", "secrets,deployments,configmaps,services", "-n", noWritesNamespace,
			"-l", "pgpilot.io/monitor=inline", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(made)).To(BeEmpty())
		secrets, err := kubectl("get", "secrets", "-n", noWritesNamespace, "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Fields(secrets)).To(ConsistOf("secret/own-credentials"))
	})

	// The log of the operator that was started for this: a write it tried
	// under its smaller role shows here.
	It("was refused nothing by the API server", func() {
		log, err := kubectl("logs", "deployment/"+helmRelease, "-n", helmNamespace, "--tail=-1")
		Expect(err).NotTo(HaveOccurred(), "the log of the operator")
		Expect(log).To(ContainSubstring("the operator writes no Secrets"))
		Expect(log).To(ContainSubstring(`"msg":"Starting workers","controller":"pgpilotmonitor"`),
			"the operator that was started for this never came to reconcile")
		for line := range strings.SplitSeq(log, "\n") {
			Expect(strings.ToLower(line)).NotTo(Or(ContainSubstring("forbidden"), ContainSubstring("unauthorized")),
				"the API server refused the operator something")
		}
	})
}
