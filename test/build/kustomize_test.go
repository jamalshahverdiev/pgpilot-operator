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

package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// config/default/kustomization.yaml offers switches as commented lines: a
// reader turns one on by taking the "#" off. The tests below do what the
// comments tell the reader to do, in a copy of config/, and build the result.
// A switch that points at a file that is not there, or that renders a pod
// which cannot start, fails here.

// uncomment takes the leading "#" off the lines of text from the one that
// contains from up to, and not including, the first later line that contains
// until. With until empty only the line of from is uncommented.
func uncomment(t *testing.T, text, from, until string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, from) })
	if start < 0 {
		t.Fatalf("the kustomization has no line %q any more", from)
	}
	end := start + 1
	if until != "" {
		for end < len(lines) && !strings.Contains(lines[end], until) {
			end++
		}
		if end == len(lines) {
			t.Fatalf("the kustomization has no line %q after %q", until, from)
		}
	}
	for i := start; i < end; i++ {
		if lines[i] == "" {
			continue
		}
		if !strings.HasPrefix(lines[i], "#") {
			t.Fatalf("line %d is not commented out: %q", i+1, lines[i])
		}
		lines[i] = strings.TrimPrefix(lines[i], "#")
	}
	return strings.Join(lines, "\n")
}

// kustomizeBuild builds config/default of a copy of config/ after edit has
// changed its files, and returns the objects by "Kind/name".
func kustomizeBuild(
	t *testing.T, edit func(read func(rel string) string, write func(rel, text string)),
) map[string]map[string]any {
	t.Helper()
	out, err := kustomizeBuildOutput(t, edit)
	if err != nil {
		t.Fatalf("kustomize build config/default: %v\n%s", err, out)
	}
	objects := map[string]map[string]any{}
	for document := range strings.SplitSeq(string(out), "\n---\n") {
		var object map[string]any
		if err := yaml.Unmarshal([]byte(document), &object); err != nil {
			t.Fatalf("parse the build: %v\n%s", err, document)
		}
		kind, _ := object["kind"].(string)
		metadata, _ := object["metadata"].(map[string]any)
		name, _ := metadata["name"].(string)
		objects[kind+"/"+name] = object
	}
	return objects
}

// kustomizeBuildOutput is kustomizeBuild for a build that may fail: it
// returns what kustomize printed, and whether it refused.
func kustomizeBuildOutput(
	t *testing.T, edit func(read func(rel string) string, write func(rel, text string)),
) ([]byte, error) {
	t.Helper()
	dir := t.TempDir()
	copyDir(t, filepath.Join(repoRoot, "config"), filepath.Join(dir, "config"))
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write := func(rel, text string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if edit != nil {
		edit(read, write)
	}
	return exec.Command(kustomizeBinary(t), "build", filepath.Join(dir, "config", "default")).CombinedOutput()
}

// at follows keys and list indexes down an object.
func at(t *testing.T, object any, path ...any) any {
	t.Helper()
	for _, step := range path {
		switch key := step.(type) {
		case string:
			m, ok := object.(map[string]any)
			if !ok {
				t.Fatalf("no %v (of %v) in %v", step, path, object)
			}
			object = m[key]
		case int:
			l, ok := object.([]any)
			if !ok || key >= len(l) {
				t.Fatalf("no element %v (of %v) in %v", step, path, object)
			}
			object = l[key]
		}
	}
	return object
}

// regexpFiles finds the paths under config/ that a comment names.
var regexpFiles = regexp.MustCompile(`config/[a-z-]+/[a-z_-]+\.yaml`)

const (
	defaultKustomization    = "config/default/kustomization.yaml"
	prometheusKustomization = "config/prometheus/kustomization.yaml"
	kustomizedMetricsHost   = "pgpilot-operator-controller-manager-metrics-service.pgpilot-operator-system.svc"
)

// certManagerForMetrics does what the [CERTMANAGER] comment says.
func certManagerForMetrics(t *testing.T, text string) string {
	t.Helper()
	text = uncomment(t, text, "#- ../certmanager", "")
	text = uncomment(t, text, "#- path: cert_metrics_manager_patch.yaml", "# [WEBHOOK]")
	text = uncomment(t, text, "#replacements:", "")
	return uncomment(t, text,
		"# - source: # Uncomment the following block to enable certificates for metrics",
		"# - source: # Uncomment the following block if you have any webhook")
}

func TestKustomize_DefaultBuildServesMetricsWithItsOwnCertificate(t *testing.T) {
	objects := kustomizeBuild(t, nil)
	manager := objects["Deployment/pgpilot-operator-controller-manager"]
	if manager == nil {
		t.Fatalf("no manager Deployment among %d objects", len(objects))
	}
	args, _ := at(t, manager, "spec", "template", "spec", "containers", 0, "args").([]any)
	if !slices.Contains(args, any("--metrics-bind-address=:8443")) {
		t.Errorf("the manager does not serve metrics: %v", args)
	}
	for _, arg := range args {
		if s, _ := arg.(string); strings.HasPrefix(s, "--metrics-cert-path") || strings.HasPrefix(s, "--zap-devel") {
			t.Errorf("the default install has the argument %s", s)
		}
	}
	for name := range objects {
		if strings.HasPrefix(name, "Certificate/") || strings.HasPrefix(name, "Issuer/") ||
			strings.HasPrefix(name, "ServiceMonitor/") {
			t.Errorf("the default install has %s, which needs an operator that may not be there", name)
		}
	}
	for _, name := range []string{
		"Service/pgpilot-operator-controller-manager-metrics-service",
		"ClusterRole/pgpilot-operator-metrics-auth-role", "ClusterRole/pgpilot-operator-metrics-reader",
		"ClusterRoleBinding/pgpilot-operator-metrics-auth-rolebinding",
	} {
		if objects[name] == nil {
			t.Errorf("the default install has no %s", name)
		}
	}
}

// With the [CERTMANAGER] sections on, the certificate is issued for the
// names of the metrics Service and the manager serves it.
func TestKustomize_CertManagerSwitchIssuesAndMountsTheMetricsCertificate(t *testing.T) {
	objects := kustomizeBuild(t, func(read func(string) string, write func(string, string)) {
		write(defaultKustomization, certManagerForMetrics(t, read(defaultKustomization)))
	})

	certificate := objects["Certificate/pgpilot-operator-metrics-certs"]
	issuer := objects["Issuer/pgpilot-operator-selfsigned-issuer"]
	if certificate == nil || issuer == nil {
		t.Fatalf("no Certificate or Issuer in the build: %v", keys(objects))
	}
	names, _ := at(t, certificate, "spec", "dnsNames").([]any)
	if !slices.Equal(names, []any{kustomizedMetricsHost, kustomizedMetricsHost + ".cluster.local"}) {
		t.Errorf("the certificate is for %v, and the Service is %s", names, kustomizedMetricsHost)
	}
	if got := at(t, certificate, "spec", "issuerRef", "name"); got != "pgpilot-operator-selfsigned-issuer" {
		t.Errorf("the certificate asks the issuer %v, which is not the one of the build", got)
	}
	if at(t, certificate, "metadata", "namespace") != "pgpilot-operator-system" ||
		at(t, issuer, "metadata", "namespace") != "pgpilot-operator-system" {
		t.Error("the certificate and its issuer are not in the namespace of the operator")
	}
	secret, _ := at(t, certificate, "spec", "secretName").(string)

	pod := at(t, objects["Deployment/pgpilot-operator-controller-manager"], "spec", "template", "spec")
	volumes, _ := at(t, pod, "volumes").([]any)
	if len(volumes) != 1 || at(t, volumes[0], "secret", "secretName") != secret || secret == "" {
		t.Fatalf("the manager mounts %v, and the certificate is written to the Secret %q", volumes, secret)
	}
	mounts, _ := at(t, pod, "containers", 0, "volumeMounts").([]any)
	if len(mounts) != 1 || at(t, mounts[0], "name") != at(t, volumes[0], "name") {
		t.Fatalf("the manager container mounts %v, not the volume %v", mounts, volumes[0])
	}
	args, _ := at(t, pod, "containers", 0, "args").([]any)
	if !slices.Contains(args, any("--metrics-cert-path="+at(t, mounts[0], "mountPath").(string))) {
		t.Errorf("the manager is not told to serve the certificate at %v: %v", at(t, mounts[0], "mountPath"), args)
	}
}

// The ServiceMonitor of the operator's metrics checks that certificate when
// [PROMETHEUS-WITH-CERTS] is on as well, and accepts any without it.
func TestKustomize_PrometheusSwitchScrapesTheMetricsService(t *testing.T) {
	const monitor = "ServiceMonitor/pgpilot-operator-controller-manager-metrics-monitor"

	objects := kustomizeBuild(t, func(read func(string) string, write func(string, string)) {
		write(defaultKustomization, uncomment(t, read(defaultKustomization), "#- ../prometheus", ""))
	})
	if objects[monitor] == nil {
		t.Fatalf("no ServiceMonitor in the build: %v", keys(objects))
	}
	endpoint := at(t, objects[monitor], "spec", "endpoints", 0)
	service := objects["Service/pgpilot-operator-controller-manager-metrics-service"]
	if at(t, endpoint, "port") != at(t, service, "spec", "ports", 0, "name") {
		t.Errorf("the ServiceMonitor scrapes the port %v, and the Service calls it %v",
			at(t, endpoint, "port"), at(t, service, "spec", "ports", 0, "name"))
	}
	selector, _ := at(t, objects[monitor], "spec", "selector", "matchLabels").(map[string]any)
	labels, _ := at(t, service, "metadata", "labels").(map[string]any)
	for key, value := range selector {
		if labels[key] != value {
			t.Errorf("the ServiceMonitor selects %s=%v, and the Service has %v", key, value, labels[key])
		}
	}
	if at(t, endpoint, "tlsConfig", "insecureSkipVerify") != true {
		t.Errorf("without a certificate to check, the scrape has to accept any: %v", at(t, endpoint, "tlsConfig"))
	}

	objects = kustomizeBuild(t, func(read func(string) string, write func(string, string)) {
		text := uncomment(t, read(defaultKustomization), "#- ../prometheus", "")
		write(defaultKustomization, certManagerForMetrics(t, text))
		text = read(prometheusKustomization)
		write(prometheusKustomization, text+"\n"+strings.Join([]string{
			"patches:", "  - path: monitor_tls_patch.yaml", "    target:", "      kind: ServiceMonitor", "",
		}, "\n"))
		offered := "#patches:\n#  - path: monitor_tls_patch.yaml\n#    target:\n#      kind: ServiceMonitor"
		if !strings.Contains(text, offered) {
			t.Fatal("config/prometheus/kustomization.yaml no longer offers the patch this test turns on")
		}
	})
	tls := at(t, objects[monitor], "spec", "endpoints", 0, "tlsConfig")
	if at(t, tls, "serverName") != kustomizedMetricsHost || at(t, tls, "insecureSkipVerify") != false {
		t.Errorf("the scrape checks the certificate as %v", tls)
	}
	secret := at(t, objects["Certificate/pgpilot-operator-metrics-certs"], "spec", "secretName")
	if at(t, tls, "ca", "secret", "name") != secret {
		t.Errorf("the scrape takes the authority from the Secret %v, and the certificate is in %v",
			at(t, tls, "ca", "secret", "name"), secret)
	}
}

// noInlineCredentials does what the [NO-INLINE-CREDENTIALS] comment says.
func noInlineCredentials(t *testing.T, text string) string {
	t.Helper()
	if !strings.Contains(text, "uncomment the following seven lines.") {
		t.Fatal("the [NO-INLINE-CREDENTIALS] comment no longer says how many lines to uncomment")
	}
	before := strings.Count(text, "\n#")
	text = uncomment(t, text, "#- path: manager_no_inline_credentials_patch.yaml", "# [CERTMANAGER] The replacements")
	if got := before - strings.Count(text, "\n#"); got != 7 {
		t.Fatalf("the switch is %d lines, and its comment says seven", got)
	}
	return text
}

// With the [NO-INLINE-CREDENTIALS] patches on, the operator is told to write
// no Secret and its role cannot: the two go together, as in the chart
// (credentials.inline), and nothing else of the install changes.
func TestKustomize_NoInlineCredentialsSwitchTakesTheSecretWritesAway(t *testing.T) {
	const (
		role       = "ClusterRole/pgpilot-operator-manager-role"
		deployment = "Deployment/pgpilot-operator-controller-manager"
	)
	defaults := kustomizeBuild(t, nil)
	objects := kustomizeBuild(t, func(read func(string) string, write func(string, string)) {
		write(defaultKustomization, noInlineCredentials(t, read(defaultKustomization)))
	})

	// The role: the rule for Secrets is left with get, the others are as
	// they were.
	was, _ := at(t, defaults[role], "rules").([]any)
	is, _ := at(t, objects[role], "rules").([]any)
	if len(was) == 0 || len(is) != len(was) {
		t.Fatalf("the role has %d rules, by default %d", len(is), len(was))
	}
	onSecrets := 0
	for i := range was {
		resources, _ := at(t, was[i], "resources").([]any)
		if !slices.Contains(resources, any("secrets")) {
			if !reflect.DeepEqual(is[i], was[i]) {
				t.Errorf("the rule for %v changed: %v", resources, is[i])
			}
			continue
		}
		onSecrets++
		if verbs, _ := at(t, was[i], "verbs").([]any); !slices.Equal(verbs, []any{"create", "delete", "get", "patch"}) {
			t.Errorf("by default the role has %v on Secrets", verbs)
		}
		if verbs, _ := at(t, is[i], "verbs").([]any); !slices.Equal(verbs, []any{"get"}) || len(resources) != 1 {
			t.Errorf("with the switch the role has %v on %v, want get on Secrets alone", verbs, resources)
		}
	}
	if onSecrets != 1 {
		t.Errorf("%d rules of the role name Secrets", onSecrets)
	}

	// The operator: one more argument.
	wasArgs, _ := at(t, defaults[deployment], "spec", "template", "spec", "containers", 0, "args").([]any)
	args, _ := at(t, objects[deployment], "spec", "template", "spec", "containers", 0, "args").([]any)
	if !slices.Equal(args, append(slices.Clone(wasArgs), "--inline-credentials=false")) {
		t.Errorf("the manager runs with %v, by default with %v", args, wasArgs)
	}
	if !strings.Contains(readRepoFile(t, "cmd/main.go"), `"inline-credentials", true,`) {
		t.Error("cmd/main.go has no flag --inline-credentials that is on by default")
	}

	// Nothing else.
	if len(objects) != len(defaults) {
		t.Errorf("the build has %d objects, by default %d", len(objects), len(defaults))
	}
	for name, object := range defaults {
		if name != role && name != deployment && !reflect.DeepEqual(objects[name], object) {
			t.Errorf("%s changed with the switch", name)
		}
	}

	// The patch finds the rule by its place in a file that is generated.
	// When the place moves, the build fails; it does not take the verbs of
	// another resource away.
	out, err := kustomizeBuildOutput(t, func(read func(string) string, write func(string, string)) {
		write(defaultKustomization, noInlineCredentials(t, read(defaultKustomization)))
		const generated = "config/rbac/role.yaml"
		moved := strings.Replace(read(generated), "rules:\n",
			"rules:\n- apiGroups:\n  - \"\"\n  resources:\n  - namespaces\n  verbs:\n  - get\n", 1)
		if moved == read(generated) {
			t.Fatal("config/rbac/role.yaml has no rules")
		}
		write(generated, moved)
	})
	if err == nil {
		t.Errorf("the build went through with the rule for Secrets in another place:\n%.300s", out)
	}
}

// Every file a kustomization of config/ names is there, the commented ones
// included: a switch must not lead to a directory nobody created, except the
// one kubebuilder creates together with the first webhook.
func TestKustomize_SwitchesPointAtFilesThatExist(t *testing.T) {
	kustomizations, err := filepath.Glob(filepath.Join(repoRoot, "config", "*", "kustomization.yaml"))
	if err != nil || len(kustomizations) < 5 {
		t.Fatalf("kustomizations of config/: %v, %v", kustomizations, err)
	}
	checked := 0
	for _, file := range kustomizations {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			// "- file.yaml", "#- ../directory", "#  - path: patch.yaml"
			entry, listed := strings.CutPrefix(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#")), "- ")
			entry = strings.TrimPrefix(entry, "path: ")
			isFile := strings.HasSuffix(entry, ".yaml") || strings.HasPrefix(entry, "../")
			if !listed || !isFile || strings.ContainsAny(entry, " :") {
				continue
			}
			if strings.Contains(entry, "webhook") || strings.HasPrefix(entry, "patches/") {
				continue // scaffolded by `kubebuilder create webhook`
			}
			checked++
			if _, err := os.Stat(filepath.Join(filepath.Dir(file), entry)); err != nil {
				rel, _ := filepath.Rel(repoRoot, file)
				t.Errorf("%s names %s, which does not exist", rel, entry)
			}
		}
	}
	if checked < 20 {
		t.Errorf("only %d entries were looked at: has the layout of the kustomizations changed?", checked)
	}
	// A comment that sends the reader to a file names one that is there.
	for _, file := range []string{"config/prometheus/monitor.yaml", "cmd/main.go"} {
		for _, name := range regexpFiles.FindAllString(readRepoFile(t, file), -1) {
			if _, err := os.Stat(filepath.Join(repoRoot, name)); err != nil {
				t.Errorf("%s points to %s, which does not exist", file, name)
			}
		}
	}
}

func keys(objects map[string]map[string]any) []string {
	out := make([]string, 0, len(objects))
	for key := range objects {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

// `make run` is for a terminal: the operator logs JSON unless told otherwise.
func TestMakefile_RunLogsForATerminal(t *testing.T) {
	recipe := regexp.MustCompile(`(?m)^run:[^\n]*\n\t(.*)$`).FindStringSubmatch(readRepoFile(t, "Makefile"))
	if recipe == nil || !slices.Contains(strings.Fields(recipe[1]), "--zap-devel") {
		t.Errorf("the run target starts the operator with %q, without --zap-devel", recipe)
	}
}

// A comment that sends the reader to a section names one that is there: the
// sections are the "# [NAME]" lines of the kustomizations.
func TestKustomize_CommentsNameSectionsThatExist(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, "config", "*", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join(repoRoot, "cmd", "main.go"))
	tag := regexp.MustCompile(`\[([A-Z][A-Z -]+[A-Z])\]`)
	section := regexp.MustCompile(`(?m)^# ?\[([A-Z][A-Z -]+[A-Z])\]`)
	sections := map[string]bool{}
	texts := map[string]string{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		texts[file] = string(data)
		if filepath.Base(file) == "kustomization.yaml" {
			for _, match := range section.FindAllStringSubmatch(string(data), -1) {
				sections[match[1]] = true
			}
		}
	}
	if len(sections) < 6 {
		t.Fatalf("found only the sections %v", sections)
	}
	mentioned := 0
	for file, text := range texts {
		for _, match := range tag.FindAllStringSubmatch(text, -1) {
			mentioned++
			if !sections[match[1]] {
				rel, _ := filepath.Rel(repoRoot, file)
				t.Errorf("%s names the section [%s], and no kustomization has one", rel, match[1])
			}
		}
	}
	if mentioned < 15 {
		t.Errorf("only %d mentions of a section were found", mentioned)
	}
}

// Every flag of the operator is either written by the chart from a value,
// and then refused in extraArgs, or left to extraArgs. A new flag has to be
// put on one side.
func TestChart_KnowsEveryFlagOfTheOperator(t *testing.T) {
	flags := regexp.MustCompile(`flag\.[A-Za-z]+Var\(&[A-Za-z]+, "([a-z0-9-]+)"`).
		FindAllStringSubmatch(readRepoFile(t, "cmd/main.go"), -1)
	if len(flags) < 12 {
		t.Fatalf("found only %d flags in cmd/main.go", len(flags))
	}
	deployment := readRepoFile(t, "charts/pgpilot-operator/templates/deployment.yaml")
	_, own, found := strings.Cut(deployment, "{{- $ownFlags := dict")
	if !found {
		t.Fatal("the chart no longer lists the flags it sets itself")
	}
	own, _, _ = strings.Cut(own, "}}")
	// Not written by the chart: for extraArgs.
	free := []string{"enable-http2", "webhook-cert-path", "webhook-cert-name", "webhook-cert-key"}
	// Refused without being written: the chart mounts the certificate under
	// the names these flags default to.
	fixed := []string{"metrics-cert-name", "metrics-cert-key"}
	for _, match := range flags {
		name := match[1]
		refused := strings.Contains(own, `"`+name+`" `)
		switch {
		case refused && slices.Contains(free, name):
			t.Errorf("--%s is refused in extraArgs and listed here as free", name)
		case !refused && !slices.Contains(free, name):
			t.Errorf("the chart does not know --%s: give it a value and refuse it in extraArgs, or list it "+
				"here as one for extraArgs", name)
		case refused && !strings.Contains(deployment, "- --"+name) && !slices.Contains(fixed, name):
			t.Errorf("--%s is refused in extraArgs, and the chart never writes it", name)
		}
	}
}

// hack/integration-test.sh is the check of the e2e suite for an operator
// that is already installed: the two apply the same manifests, to the same
// namespaces, and look for the same series.
func TestIntegrationScript_IsTheCheckOfTheE2ESuite(t *testing.T) {
	if out, err := exec.Command("bash", "-n", filepath.Join(repoRoot, "hack", "integration-test.sh")).
		CombinedOutput(); err != nil {
		t.Fatalf("hack/integration-test.sh does not parse: %v\n%s", err, out)
	}
	script := readRepoFile(t, "hack/integration-test.sh")
	suite := readRepoFile(t, "test/e2e/monitor_test.go")

	manifests, err := filepath.Glob(filepath.Join(repoRoot, "test", "e2e", "testdata", "*.yaml"))
	if err != nil || len(manifests) < 4 {
		t.Fatalf("manifests of the e2e suite: %v, %v", manifests, err)
	}
	for _, manifest := range manifests {
		name := filepath.Base(manifest)
		if !strings.Contains(script, "${MANIFESTS}/"+name) {
			t.Errorf("hack/integration-test.sh does not apply test/e2e/testdata/%s", name)
		}
		if !strings.Contains(suite, `"test/e2e/testdata/`+name+`"`) {
			t.Errorf("the e2e suite does not apply test/e2e/testdata/%s", name)
		}
		// Each object is in one of the two namespaces both of them create.
		for _, ns := range regexp.MustCompile(`(?m)^  namespace: (\S+)$`).FindAllStringSubmatch(
			readRepoFile(t, "test/e2e/testdata/"+name), -1) {
			if ns[1] != "e2e-database" && ns[1] != "e2e-monitors" {
				t.Errorf("test/e2e/testdata/%s puts an object into the namespace %s", name, ns[1])
			}
		}
	}
	if !strings.Contains(script, "MANIFESTS=test/e2e/testdata\n") {
		t.Error("hack/integration-test.sh no longer takes its manifests from test/e2e/testdata")
	}
	for said, written := range map[string]string{
		`databaseNamespace = "e2e-database"`: "DATABASE_NS=e2e-database\n",
		`monitorNamespace = "e2e-monitors"`:  "MONITOR_NS=e2e-monitors\n",
		`monitorName       = "orders"`:       "MONITOR=orders\n",
	} {
		if !strings.Contains(suite, said) || !strings.Contains(script, written) {
			t.Errorf("the e2e suite (%s) and hack/integration-test.sh (%s) no longer agree",
				said, strings.TrimSpace(written))
		}
	}
	for _, series := range []string{"pgwatch_instance_up", "pgwatch_e2e_orders_total", "pgwatch_e2e_users_total"} {
		if !strings.Contains(script, series) || !strings.Contains(suite, `"`+series+`"`) {
			t.Errorf("the series %s is not looked for by both the e2e suite and hack/integration-test.sh", series)
		}
	}
	// Both run the collector where only restricted pods are admitted, and
	// both start the database of hack/testdb.
	for _, both := range []string{"pod-security.kubernetes.io/enforce=restricted", "hack/testdb/init/primary.sql"} {
		if !strings.Contains(script, both) || !strings.Contains(suite, both) {
			t.Errorf("%q is not in both the e2e suite and hack/integration-test.sh", both)
		}
	}
	if !regexp.MustCompile(`(?m)^test-integration:[^\n]*\n\thack/integration-test\.sh$`).
		MatchString(readRepoFile(t, "Makefile")) {
		t.Error("make test-integration no longer runs hack/integration-test.sh")
	}
}
