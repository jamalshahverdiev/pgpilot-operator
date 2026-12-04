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
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// docs/security.md says what permission to write a monitor amounts to, and
// what the operator's own role is worth. The tests below hold the statements
// that follow from a file of the repository to that file: the fields of the
// API that read a Secret, the variables it refuses, the rules of the
// operator's role, the presets of the pgwatch release, the example
// NetworkPolicy. Each looks at the sentence that makes the statement, not at
// the document as a whole: a name that is also written somewhere else does
// not satisfy it.

func securityDoc(t *testing.T) string {
	t.Helper()
	return readRepoFile(t, "docs/security.md")
}

// between returns the text of doc from start to the next occurrence of end.
func between(t *testing.T, doc, start, end string) string {
	t.Helper()
	from := strings.Index(doc, start)
	if from < 0 {
		t.Fatalf("no %q in the document", start)
	}
	rest := doc[from:]
	if to := strings.Index(rest[len(start):], end); to >= 0 {
		return rest[:len(start)+to]
	}
	return rest
}

// tableRow returns the row of a Markdown table whose first cell is firstCell.
func tableRow(t *testing.T, doc, firstCell string) string {
	t.Helper()
	return between(t, doc, "\n| "+firstCell+" |", "\n")
}

var codeSpan = regexp.MustCompile("`([^`\n]+)`")

// codeSpans returns what text has between backticks, span by span.
func codeSpans(text string) []string {
	matches := codeSpan.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(matches))
	for _, match := range matches {
		out = append(out, match[1])
	}
	return out
}

// oneLine undoes the line wrapping of a paragraph.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// crdSchema returns the schema of the first version of a generated CRD.
func crdSchema(t *testing.T, file string) map[string]any {
	t.Helper()
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema map[string]any `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, file)), &crd); err != nil || len(crd.Spec.Versions) == 0 {
		t.Fatalf("parse %s: %v", file, err)
	}
	return crd.Spec.Versions[0].Schema.OpenAPIV3Schema
}

// schemaAt follows property names down a schema.
func schemaAt(t *testing.T, schema map[string]any, path ...string) map[string]any {
	t.Helper()
	for _, name := range path {
		properties, _ := schema["properties"].(map[string]any)
		next, ok := properties[name].(map[string]any)
		if !ok {
			t.Fatalf("the schema has no %s (in %v)", name, path)
		}
		schema = next
	}
	return schema
}

func TestSecurityDoc_IsLinkedFromWhereTheRightsAreGranted(t *testing.T) {
	for file, link := range map[string]string{
		"README.md":                                         "docs/security.md",
		"docs/crd-reference.md":                             "security.md",
		"docs/architecture.md":                              "security.md",
		"docs/observability.md":                             "security.md#what-a-collector-exposes",
		"config/rbac/pgpilotmonitor_editor_role.yaml":       "docs/security.md",
		"config/rbac/pgpilotmonitor_admin_role.yaml":        "docs/security.md",
		"config/rbac/pgpilotmonitor_viewer_role.yaml":       "docs/security.md",
		"config/rbac/pgpilotmetriclibrary_editor_role.yaml": "docs/security.md",
		"config/rbac/pgpilotmetriclibrary_admin_role.yaml":  "docs/security.md",
		"config/samples/networkpolicy_example.yaml":         "docs/security.md",
	} {
		if !strings.Contains(readRepoFile(t, file), link) {
			t.Errorf("%s does not point to %s", file, link)
		}
	}
	// The claim the document replaces.
	if strings.Contains(strings.ToLower(readRepoFile(t, "README.md")), "multi-tenant safe") {
		t.Error("README.md calls the operator multi-tenant safe; docs/security.md says what it is")
	}
	// The anchors other documents link to.
	doc := securityDoc(t)
	for _, heading := range []string{"## What a collector exposes", "### Who can read what a monitor holds"} {
		if !strings.Contains(doc, "\n"+heading+"\n") {
			t.Errorf("docs/security.md has no heading %q, which other documents link to", heading)
		}
	}
	// Every role that lets someone write a monitor or a library is named.
	for _, role := range []string{
		"pgpilotmonitor-editor-role", "pgpilotmonitor-admin-role", "pgpilotmonitor-viewer-role",
		"pgpilotmetriclibrary-editor-role", "pgpilotmetriclibrary-admin-role",
	} {
		if !slices.Contains(codeSpans(doc), role) {
			t.Errorf("docs/security.md does not say what the helper role %s hands out", role)
		}
		file := "config/rbac/" + strings.ReplaceAll(strings.TrimSuffix(role, "-role"), "-", "_") + "_role.yaml"
		if !strings.Contains(readRepoFile(t, file), "name: "+role+"\n") {
			t.Errorf("%s does not define the role %s that docs/security.md names", file, role)
		}
	}
}

// secretFields collects the paths of the fields of a schema that name a
// Secret: "spec.database.credentialsSecret", "spec.env[].valueFrom.secretKeyRef".
// A field is taken for one by its name, which is how the API names them.
func secretFields(schema map[string]any, path string, out map[string]bool) {
	properties, _ := schema["properties"].(map[string]any)
	for name, raw := range properties {
		child, _ := raw.(map[string]any)
		at := path + "." + name
		if strings.Contains(strings.ToLower(name), "secret") {
			out[at] = true
			continue
		}
		secretFields(child, at, out)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		secretFields(items, path+"[]", out)
	}
	if values, ok := schema["additionalProperties"].(map[string]any); ok {
		secretFields(values, path+"{}", out)
	}
}

// Every field of a monitor through which a Secret of the namespace reaches
// the collector is one the author of a monitor can read that Secret with.
// The table of the document names them, in the two rows about Secrets.
func TestSecurityDoc_NamesEveryFieldThatReadsASecret(t *testing.T) {
	schema := crdSchema(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml")
	fields := map[string]bool{}
	secretFields(schemaAt(t, schema, "spec"), "spec", fields)
	if len(fields) < 5 {
		t.Fatalf("found only %v: the test no longer sees the fields that name a Secret", fields)
	}

	doc := securityDoc(t)
	rows := map[string]string{
		"read": tableRow(t, doc, "Read any key of any Secret in the namespace"),
		"pull": tableRow(t, doc, "Pull with any registry credentials of the namespace"),
	}
	rowOf := func(field string) string {
		if field == "spec.image.pullSecrets" {
			return "pull"
		}
		return "read"
	}
	for field := range fields {
		if !slices.Contains(codeSpans(rows[rowOf(field)]), field) {
			t.Errorf("%s names a Secret, and the row of docs/security.md about what the author of a monitor "+
				"can %s does not have it:\n%s", field, rowOf(field), rows[rowOf(field)])
		}
	}
	// And nothing there that the API does not have.
	for name, row := range rows {
		for _, span := range codeSpans(row) {
			if strings.HasPrefix(span, "spec.") && !fields[span] {
				t.Errorf("the %s row of docs/security.md names %s, which is no field of the CRD that names a Secret",
					name, span)
			}
		}
	}
}

// The variables a monitor cannot set are named in the API rule; the row
// about the environment names the same ones and no other.
func TestSecurityDoc_NamesTheReservedEnvironmentVariables(t *testing.T) {
	crd := readRepoFile(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml")
	rule := regexp.MustCompile(`e\.name in \[([^\]]+)\]`).FindStringSubmatch(crd)
	if rule == nil {
		t.Fatal("the rule that reserves environment variables is not in the CRD any more")
	}
	names := regexp.MustCompile(`'([A-Z_]+)'`).FindAllStringSubmatch(rule[1], -1)
	reserved := make([]string, 0, len(names))
	for _, name := range names {
		reserved = append(reserved, name[1])
	}
	var named []string
	for _, span := range codeSpans(tableRow(t, securityDoc(t), "Set environment variables of pgwatch")) {
		if regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`).MatchString(span) {
			named = append(named, span)
		}
	}
	sort.Strings(reserved)
	sort.Strings(named)
	if len(reserved) < 4 || !slices.Equal(reserved, named) {
		t.Errorf("the API refuses the variables %v\ndocs/security.md says it refuses    %v", reserved, named)
	}
}

// pgwatchRegistry is the metric registry of the pgwatch release the operator
// is built for.
type pgwatchRegistry struct {
	Metrics map[string]struct {
		SQLs map[string]string `json:"sqls"`
	} `json:"metrics"`
	Presets map[string]struct {
		Metrics map[string]any `json:"metrics"`
	} `json:"presets"`
}

// presetsExporting returns the presets a monitor can name that have a metric
// with the given column, and the metrics that have it.
func presetsExporting(t *testing.T, registry pgwatchRegistry, column string) (presets, metrics []string) {
	t.Helper()
	// The registry has presets for other kinds of sources as well.
	offered := codeSpans(between(t, readRepoFile(t, "docs/crd-reference.md"), "#### Presets", "\n### "))
	has := regexp.MustCompile(`\b` + column + `\b`)
	for name, metric := range registry.Metrics {
		for _, sql := range metric.SQLs {
			if has.MatchString(sql) && !slices.Contains(metrics, name) {
				metrics = append(metrics, name)
			}
		}
	}
	for _, preset := range offered {
		for _, metric := range metrics {
			if _, in := registry.Presets[preset].Metrics[metric]; in && !slices.Contains(presets, preset) {
				presets = append(presets, preset)
			}
		}
	}
	sort.Strings(presets)
	sort.Strings(metrics)
	return presets, metrics
}

// presetsNamedIn returns the code spans of text that are presets.
func presetsNamedIn(registry pgwatchRegistry, text string) []string {
	var out []string
	for _, span := range codeSpans(text) {
		if _, is := registry.Presets[span]; is && !slices.Contains(out, span) {
			out = append(out, span)
		}
	}
	sort.Strings(out)
	return out
}

// What /metrics gives away depends on the metrics, and the presets that
// carry them change with the pgwatch release.
func TestSecurityDoc_NamesThePresetsThatExportStatementTextsAndNames(t *testing.T) {
	var registry pgwatchRegistry
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "internal/builder/pgwatchdata/metrics.yaml")), &registry); err != nil {
		t.Fatal(err)
	}
	doc := securityDoc(t)
	statements := between(t, doc, "\n- `stat_statements`", "\n- ")
	replication := between(t, doc, "\n- `replication`", "\n- ")
	names := between(t, doc, "\n- the table, index and function metrics", "\n- ")

	// Statement texts.
	withQuery, queryMetrics := presetsExporting(t, registry, "tag_query")
	if len(withQuery) < 5 || !slices.Contains(queryMetrics, "stat_statements") {
		t.Fatalf("statement texts in %v of %v: the test no longer finds them", queryMetrics, withQuery)
	}
	if named := presetsNamedIn(registry, statements); !slices.Equal(named, withQuery) {
		t.Errorf("statement texts are exported by the presets %v\ndocs/security.md names %v", withQuery, named)
	}
	if !strings.Contains(oneLine(statements), "as the label `query`") {
		t.Errorf("docs/security.md does not say that the statement text is the label `query`:\n%s", statements)
	}

	// Who is connected: "the same presets except ...".
	withClients, clientMetrics := presetsExporting(t, registry, "tag_client_info")
	if !slices.Equal(clientMetrics, []string{"replication"}) {
		t.Fatalf("client addresses are exported by %v, and docs/security.md speaks of `replication`", clientMetrics)
	}
	var except []string
	for _, preset := range withQuery {
		if !slices.Contains(withClients, preset) {
			except = append(except, preset)
		}
	}
	for _, preset := range withClients {
		if !slices.Contains(withQuery, preset) {
			t.Errorf("preset %s exports client addresses and no statement texts: \"the same presets\" is not "+
				"true any more", preset)
		}
	}
	if !strings.Contains(oneLine(replication), "in the same presets except") ||
		!slices.Equal(presetsNamedIn(registry, replication), except) {
		t.Errorf("client addresses are exported by the presets of statement texts except %v; "+
			"docs/security.md says:\n%s", except, replication)
	}

	// Names of objects: "in the same presets as `stat_statements`".
	if !strings.Contains(oneLine(names), "in the same presets as `stat_statements`") {
		t.Fatalf("docs/security.md no longer says which presets export the names of tables:\n%s", names)
	}
	for _, column := range []string{"tag_schema", "tag_table_name", "tag_index_name", "tag_function_name"} {
		if with, _ := presetsExporting(t, registry, column); !slices.Equal(with, withQuery) {
			t.Errorf("%s is exported by the presets %v, not by those of statement texts %v, as docs/security.md "+
				"says", column, with, withQuery)
		}
	}
	// The metrics that give advice, and what only `debug` has.
	withAdvice, adviceMetrics := presetsExporting(t, registry, "tag_object_name")
	for _, metric := range adviceMetrics {
		if !strings.HasPrefix(metric, "reco_") {
			t.Errorf("metric %s exports the name of an object, and docs/security.md speaks of the `reco_` metrics",
				metric)
		}
	}
	if named := presetsNamedIn(registry, names); !slices.Equal(named, withAdvice) {
		t.Errorf("the names of objects with advice are exported by the presets %v\ndocs/security.md names %v",
			withAdvice, named)
	}
	for _, column := range []string{"tag_waiting_user", "tag_waiting_table", "tag_role", "tag_object"} {
		if with, _ := presetsExporting(t, registry, column); !slices.Equal(with, []string{"debug"}) {
			t.Errorf("%s is exported by the presets %v; docs/security.md says by `debug` only", column, with)
		}
	}
}

// operatorRole returns the verbs of each resource of the operator's
// ClusterRole.
func operatorRole(t *testing.T) map[string][]string {
	t.Helper()
	var role struct {
		Rules []struct {
			Resources []string `json:"resources"`
			Verbs     []string `json:"verbs"`
		} `json:"rules"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "config/rbac/role.yaml")), &role); err != nil {
		t.Fatal(err)
	}
	verbs := map[string][]string{}
	for _, rule := range role.Rules {
		for _, resource := range rule.Resources {
			for _, verb := range rule.Verbs {
				if !slices.Contains(verbs[resource], verb) {
					verbs[resource] = append(verbs[resource], verb)
				}
			}
			sort.Strings(verbs[resource])
		}
	}
	return verbs
}

// "What the operator may do" is the role in words. A verb or a resource that
// the role gains has to be said there.
func TestSecurityDoc_SaysWhatTheOperatorRoleGrants(t *testing.T) {
	section := between(t, securityDoc(t), "\n## What the operator may do\n", "\n## ")
	role := operatorRole(t)

	read := []string{"get", "list", "watch"}
	readAndWrite := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
	monitors, libraries := "read and change PgpilotMonitors", "read PgpilotMetricLibraries"
	generated := "read, create, change and delete ConfigMaps, Deployments, Services"
	secrets := "`get`, `create`, `patch` and `delete` Secrets"
	// What the section says of each resource, and the verbs that go with
	// the words.
	said := map[string]struct {
		words string
		verbs []string
	}{
		"pgpilotmonitors":               {monitors, []string{"get", "list", "patch", "update", "watch"}},
		"pgpilotmonitors/status":        {monitors, []string{"get", "patch", "update"}},
		"pgpilotmonitors/finalizers":    {monitors, []string{"update"}},
		"pgpilotmetriclibraries":        {libraries, read},
		"pgpilotmetriclibraries/status": {libraries, []string{"get", "patch", "update"}},
		"configmaps":                    {generated, readAndWrite},
		"deployments":                   {generated, readAndWrite},
		"services":                      {generated, readAndWrite},
		"servicemonitors":               {"where the API exists, ServiceMonitors", readAndWrite},
		"secrets":                       {secrets, []string{"create", "delete", "get", "patch"}},
		"pods":                          {"read Pods", read},
		"events":                        {"record Events", []string{"create", "patch"}},
	}
	text := oneLine(section)
	for resource, verbs := range role {
		want, known := said[resource]
		switch {
		case !known:
			t.Errorf("the operator's role has %v on %s, and docs/security.md does not say so: add it to "+
				"\"What the operator may do\" and to this test", verbs, resource)
		case !slices.Equal(verbs, want.verbs):
			t.Errorf("the operator's role has %v on %s; docs/security.md says %q, which stands for %v",
				verbs, resource, want.words, want.verbs)
		case !strings.Contains(text, want.words):
			t.Errorf("docs/security.md no longer says %q of %s", want.words, resource)
		}
	}
	for resource := range said {
		if _, has := role[resource]; !has {
			t.Errorf("docs/security.md speaks of %s, which the operator's role no longer has", resource)
		}
	}

	// The verbs on Secrets are spelled out, with the two it does not have.
	onSecrets := between(t, section, "\n- `get`", "\n- ")
	granted, denied, found := strings.Cut(onSecrets, "Secrets, but not")
	if !found {
		t.Fatalf("docs/security.md no longer says which verbs on Secrets the operator lacks:\n%s", onSecrets)
	}
	grantedVerbs := codeSpans(granted)
	sort.Strings(grantedVerbs)
	if !slices.Equal(grantedVerbs, role["secrets"]) {
		t.Errorf("the role has %v on secrets, docs/security.md says %v", role["secrets"], grantedVerbs)
	}
	deniedVerbs := codeSpans(strings.SplitN(denied, ".", 2)[0])
	if len(deniedVerbs) == 0 {
		t.Errorf("docs/security.md names no verb on Secrets that the operator lacks:\n%s", onSecrets)
	}
	for _, verb := range deniedVerbs {
		if slices.Contains(role["secrets"], verb) {
			t.Errorf("docs/security.md says the operator may not %s Secrets, and its role lets it", verb)
		}
	}
}

// What the document says of the collector pod and of the connection is what
// the builder and the API do.
func TestSecurityDoc_SaysHowThePodAndTheConnectionAreSetUp(t *testing.T) {
	doc := oneLine(securityDoc(t))
	deployment := readRepoFile(t, "internal/builder/deployment.go")
	for said, set := range map[string]string{
		"The kubelet mounts no token":                        "AutomountServiceAccountToken: new(false)",
		"a collector never talks to the Kubernetes API":      "AutomountServiceAccountToken: new(false)",
		"The pgwatch container is non-root":                  "RunAsNonRoot:             new(true)",
		"has a read-only root filesystem":                    "ReadOnlyRootFilesystem:   new(true)",
		"no privilege escalation and no capabilities":        "AllowPrivilegeEscalation: new(false)",
		"no capabilities, the runtime's seccomp profile":     "SeccompProfileTypeRuntimeDefault",
		"no privilege escalation, no capabilities":           `Drop: []corev1.Capability{"ALL"}`,
		"over plain HTTP on port 9187":                       "",
		"through a ClusterIP Service":                        "",
		"The operator generates no NetworkPolicy":            "",
		"The operator never connects to a database":          "",
		"`collector.allowedImageRepositories` in the chart":  "",
		"Keys under `pgpilot.io/`":                           "",
		"an object that already has the name of a generated": "",
	} {
		if !strings.Contains(doc, said) {
			t.Errorf("docs/security.md no longer says %q", said)
		}
		if set != "" && !strings.Contains(deployment, set) {
			t.Errorf("docs/security.md says %q, and internal/builder/deployment.go no longer has %q", said, set)
		}
	}

	schema := crdSchema(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml")
	sslmode, _ := schemaAt(t, schema, "spec", "database", "sslmode")["default"].(string)
	if sslmode == "" || !strings.Contains(doc, "unencrypted with `sslmode: "+sslmode+"`, the default") {
		t.Errorf("the default of spec.database.sslmode is %q; docs/security.md does not say so", sslmode)
	}
	port := schemaAt(t, schema, "spec", "sinks", "prometheus", "port")["default"]
	if port != float64(9187) {
		t.Errorf("the default of spec.sinks.prometheus.port is %v; docs/security.md says 9187", port)
	}
	if strings.Contains(readRepoFile(t, "internal/builder/service.go"), "ServiceTypeNodePort") ||
		strings.Contains(readRepoFile(t, "internal/builder/service.go"), "ServiceTypeLoadBalancer") {
		t.Error("the generated Service is no longer ClusterIP only; docs/security.md says it is")
	}
}

// The example NetworkPolicy is what the document sends its readers to. A
// rule of the collectors' policy that names a port and no peer lets everyone
// in, or the collector out to everywhere.
func TestNetworkPolicyExample_NamesThePeersOfTheCollectors(t *testing.T) {
	type rule struct {
		From  []map[string]any `json:"from"`
		To    []map[string]any `json:"to"`
		Ports []struct {
			Port any `json:"port"`
		} `json:"ports"`
	}
	type policy struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			PodSelector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"podSelector"`
			PolicyTypes []string `json:"policyTypes"`
			Ingress     []rule   `json:"ingress"`
			Egress      []rule   `json:"egress"`
		} `json:"spec"`
	}
	var collectors *policy
	for document := range strings.SplitSeq(readRepoFile(t, "config/samples/networkpolicy_example.yaml"), "\n---\n") {
		var p policy
		if err := yaml.Unmarshal([]byte(document), &p); err != nil {
			t.Fatalf("parse the example: %v", err)
		}
		if p.Kind == "NetworkPolicy" && p.Metadata.Name == "pgpilot-monitor-policy" {
			collectors = &p
		}
	}
	if collectors == nil {
		t.Fatal("the example has no NetworkPolicy pgpilot-monitor-policy any more")
	}

	// It selects the pods the operator makes.
	labels := readRepoFile(t, "internal/builder/labels.go")
	appName := regexp.MustCompile(`\bAppName\s*=\s*"([^"]+)"`).FindStringSubmatch(labels)
	if appName == nil || collectors.Spec.PodSelector.MatchLabels["app.kubernetes.io/name"] != appName[1] {
		t.Errorf("the policy selects %v, and collector pods carry app.kubernetes.io/name=%v",
			collectors.Spec.PodSelector.MatchLabels, appName)
	}
	sort.Strings(collectors.Spec.PolicyTypes)
	if !slices.Equal(collectors.Spec.PolicyTypes, []string{"Egress", "Ingress"}) {
		t.Errorf("the policy covers %v, not both directions", collectors.Spec.PolicyTypes)
	}

	if len(collectors.Spec.Ingress) == 0 || len(collectors.Spec.Egress) < 2 {
		t.Fatalf("the policy has %d ingress and %d egress rules: the scrape, the database and DNS are expected",
			len(collectors.Spec.Ingress), len(collectors.Spec.Egress))
	}
	for i, r := range collectors.Spec.Ingress {
		if len(r.From) == 0 || len(r.From[0]) == 0 {
			t.Errorf("ingress rule %d (ports %v) names no source: every pod of the cluster can read /metrics",
				i, r.Ports)
		}
	}
	for i, r := range collectors.Spec.Egress {
		if len(r.To) == 0 || len(r.To[0]) == 0 {
			t.Errorf("egress rule %d (ports %v) names no destination: a collector can reach any server on "+
				"those ports", i, r.Ports)
		}
	}
	// The scrape rule is for the port collectors listen on by default.
	schema := crdSchema(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml")
	metricsPort := schemaAt(t, schema, "spec", "sinks", "prometheus", "port")["default"]
	if scraped := collectors.Spec.Ingress[0].Ports; len(scraped) != 1 || scraped[0].Port != metricsPort {
		t.Errorf("the scrape rule allows the ports %v; collectors listen on %v by default", scraped, metricsPort)
	}
}

// "An operator that writes no Secrets" names a value of the chart, a switch
// of the kustomize install, a flag and a reason, and gives two commands. Each
// is held here to the file it comes from.
func TestSecurityDoc_SaysHowToInstallAnOperatorThatWritesNoSecrets(t *testing.T) {
	const heading = "### An operator that writes no Secrets"
	section := between(t, securityDoc(t), "\n"+heading+"\n", "\n## ")
	spans := codeSpans(section)

	var values struct {
		Credentials map[string]any `json:"credentials"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "charts/pgpilot-operator/values.yaml")), &values); err != nil {
		t.Fatal(err)
	}
	if on, isBool := values.Credentials["inline"].(bool); !isBool || !on {
		t.Errorf("the chart has no value credentials.inline that is true by default: %v", values.Credentials)
	}
	for said, where := range map[string]struct{ file, text string }{
		"credentials.inline=false":   {"charts/pgpilot-operator/templates/_helpers.tpl", `"name" "credentials.inline"`},
		"[NO-INLINE-CREDENTIALS]":    {"config/default/kustomization.yaml", "# [NO-INLINE-CREDENTIALS] "},
		"--inline-credentials=false": {"cmd/main.go", `flag.BoolVar(&inlineCredentials, "inline-credentials", true,`},
		"InlineCredentialsDisabled":  {"internal/controller/monitor_status.go", `= "InlineCredentialsDisabled"`},
		"pgpilot-<monitor>-credentials": {
			"internal/builder/credentials.go", `return ResourceName(monitorName) + "-credentials"`,
		},
		"spec.database.credentialsSecret": {"api/v1/pgpilotmonitor_types.go", `json:"credentialsSecret,omitempty"`},
	} {
		if !slices.Contains(spans, said) {
			t.Errorf("the section no longer names %s", said)
		}
		if !strings.Contains(readRepoFile(t, where.file), where.text) {
			t.Errorf("the section names %s, and %s no longer has %s", said, where.file, where.text)
		}
	}
	// What the two installs do is what the chart and the patches do.
	for file, text := range map[string]string{
		"charts/pgpilot-operator/templates/deployment.yaml":       "- --inline-credentials=false",
		"config/default/manager_no_inline_credentials_patch.yaml": "value: --inline-credentials=false",
	} {
		if !strings.Contains(readRepoFile(t, file), text) {
			t.Errorf("%s no longer starts the operator with --inline-credentials=false", file)
		}
	}

	// The Secrets that are left are found by a label they carry.
	labels := readRepoFile(t, "internal/builder/labels.go")
	selector := regexp.MustCompile(`kubectl get secrets -A -l (\S+)=(\S+)\n`).FindStringSubmatch(section)
	if selector == nil {
		t.Fatal("the section no longer lists the generated Secrets that are left")
	}
	if !strings.Contains(labels, `LabelAppManagedBy = "`+selector[1]+`"`) ||
		!regexp.MustCompile(`\n\tManagedBy = "`+regexp.QuoteMeta(selector[2])+`"\n`).MatchString(labels) ||
		!strings.Contains(labels, "LabelAppManagedBy: ManagedBy,") {
		t.Errorf("the section selects the Secrets by %s=%s, which is not a label of the generated objects",
			selector[1], selector[2])
	}
	if !strings.Contains(readRepoFile(t, "internal/builder/credentials.go"), "Labels:    SystemLabels(monitor.Name),") {
		t.Error("the generated Secret no longer carries the labels of the generated objects")
	}

	// The other documents link here.
	anchor := "security.md#" + strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(heading, "### ")), " ", "-")
	for _, file := range []string{
		"docs/troubleshooting.md", "docs/architecture.md", "docs/upgrading.md", "CHANGELOG.md",
	} {
		if !strings.Contains(readRepoFile(t, file), anchor+")") {
			t.Errorf("%s does not link to %s", file, anchor)
		}
	}
	if !strings.Contains(securityDoc(t), "(#"+strings.TrimPrefix(anchor, "security.md#")+")") {
		t.Error("\"What the operator may do\" no longer points to the section")
	}
	if !strings.Contains(readRepoFile(t, "charts/pgpilot-operator/values.yaml"),
		`docs/security.md, "`+strings.TrimPrefix(heading, "### ")+`"`) {
		t.Error("the comment of credentials.inline in values.yaml no longer names the section")
	}

	// The command that finds the monitors to move, run on monitors.
	jq, err := exec.LookPath("jq")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("jq is required in CI but was not found: %v", err)
		}
		t.Skip("jq not found in PATH")
	}
	m := regexp.MustCompile(`(?s)kubectl get pgpilotmonitors -A -o json \| jq -r '(.*?)'\n`).FindStringSubmatch(section)
	if m == nil {
		t.Fatal("the section no longer has the command that finds the monitors with inline credentials")
	}
	const monitors = `{"items": [
  {"metadata": {"namespace": "a", "name": "inline"}, "spec": {"database": {"username": "u", "password": "p"}}},
  {"metadata": {"namespace": "a", "name": "by-secret"}, "spec": {"database": {"credentialsSecret": {"name": "s"}}}},
  {"metadata": {"namespace": "b", "name": "both"},
   "spec": {"database": {"username": "u", "password": "p", "credentialsSecret": {"name": "s"}}}},
  {"metadata": {"namespace": "b", "name": "neither"}, "spec": {"database": {"host": "db"}}}
]}`
	cmd := exec.Command(jq, "-r", m[1])
	cmd.Stdin = strings.NewReader(monitors)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jq failed: %v\n%s", err, out)
	}
	if got := strings.Fields(string(out)); !slices.Equal(got, []string{"a/inline", "b/both"}) {
		t.Errorf("the command finds %v, want the two monitors with a password in their spec", got)
	}
}

// The fix that the troubleshooting page gives for InlineCredentialsDisabled
// is a JSON patch: it has to parse, and to name fields the API has.
func TestTroubleshooting_TheWayOutOfInlineCredentialsDisabledIsAPatchOfRealFields(t *testing.T) {
	section := between(t, readRepoFile(t, "docs/troubleshooting.md"), "\n### InlineCredentialsDisabled\n", "\n### ")
	m := regexp.MustCompile(`(?s)kubectl patch pgpilotmonitor <name> -n <namespace> --type=json -p '(.*?)'\n`).
		FindStringSubmatch(section)
	if m == nil {
		t.Fatal("the section no longer gives the patch")
	}
	var patch []struct {
		Op    string         `json:"op"`
		Path  string         `json:"path"`
		Value map[string]any `json:"value"`
	}
	if err := json.Unmarshal([]byte(m[1]), &patch); err != nil {
		t.Fatalf("the patch is not JSON: %v\n%s", err, m[1])
	}
	database := schemaAt(t, crdSchema(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml"), "spec", "database")
	did := map[string]string{}
	for _, operation := range patch {
		field, inDatabase := strings.CutPrefix(operation.Path, "/spec/database/")
		if !inDatabase {
			t.Errorf("the patch touches %s", operation.Path)
			continue
		}
		schemaAt(t, database, field) // fails for a field the API does not have
		did[field] = operation.Op
		if operation.Op == "add" {
			for key := range operation.Value {
				schemaAt(t, database, field, key)
			}
			if operation.Value["name"] != "<secret-name>" {
				t.Errorf("the Secret the patch names is %v, and the command before it creates <secret-name>",
					operation.Value["name"])
			}
		}
	}
	// The API takes inline credentials or a Secret, never both: one patch
	// has to take the two out and put the other in.
	want := map[string]string{"username": "remove", "password": "remove", "credentialsSecret": "add"}
	if !reflect.DeepEqual(did, want) {
		t.Errorf("the patch does %v, want %v", did, want)
	}
	if !strings.Contains(section, "kubectl create secret generic <secret-name> -n <namespace> \\\n"+
		"  --from-literal=username='<user>' --from-literal=password='<password>'\n") {
		t.Error("the section no longer creates the Secret under the keys the operator reads by default")
	}
	for _, said := range []string{"credentials.inline=false", "[NO-INLINE-CREDENTIALS]", "--inline-credentials=false"} {
		if !slices.Contains(codeSpans(section), said) {
			t.Errorf("the section no longer names %s", said)
		}
	}
}
