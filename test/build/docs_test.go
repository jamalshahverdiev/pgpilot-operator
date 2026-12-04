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
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// upgradeCheckInput is what `kubectl get pgpilotmonitors,pgpilotmetriclibraries
// -A -o json` returns: objects that break a rule introduced with the stricter
// validation, next to objects that do not.
const upgradeCheckInput = `{"items": [
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "a", "name": "fine-preset"},
   "spec": {"metrics": {"preset": "basic"}, "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "a", "name": "fine-custom"},
   "spec": {"metrics": {"custom": [
              {"name": "m", "sqls": {"0": "SELECT 1", "14": "SELECT 1", "999": "SELECT 1"}}]},
            "sinks": {}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "a", "name": "fine-grpc-only"},
   "spec": {"metrics": {"preset": "basic"},
            "sinks": {"prometheus": {"enabled": false}, "grpc": {"enabled": true, "endpoint": "r:9000"}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "a", "name": "fine-one-role"},
   "spec": {"metrics": {"custom": [
              {"name": "m", "sqls": {"14": "SELECT 1"}, "masterOnly": true, "standbyOnly": false}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "a", "name": "fine-library"},
   "spec": {"metrics": [{"name": "m", "sqls": {"13": "SELECT 1"}}]}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "a", "name": "fine-uses-library"},
   "spec": {"metrics": {"fromLibraries": [{"name": "fine-library"}, {"name": "library-wildcard"}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "a", "name": "fine-overrides-library"},
   "spec": {"metrics": {"fromLibraries": [{"name": "fine-library"}],
                        "custom": [{"name": "m", "sqls": {"13": " "}}, {"name": "_m2", "sqls": {"0": "SELECT 1"}}]},
            "sinks": {"prometheus": {"enabled": true}}}},

  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "wildcard-key"},
   "spec": {"metrics": {"custom": [{"name": "m", "sqls": {"14": "SELECT 1", "*": "SELECT 1"}}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "version-num-key"},
   "spec": {"metrics": {"preset": "basic", "custom": [{"name": "m", "sqls": {"170000": "SELECT 1"}}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "leading-zero-key"},
   "spec": {"metrics": {"custom": [
              {"name": "ok", "sqls": {"14": "SELECT 1"}}, {"name": "m", "sqls": {"014": "SELECT 1"}}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "both-roles"},
   "spec": {"metrics": {"custom": [{"name": "m", "sqls": {"14": "SELECT 1"}, "masterOnly": true, "standbyOnly": true}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "no-sink"},
   "spec": {"metrics": {"preset": "basic"}, "sinks": {"prometheus": {"enabled": false}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "no-sink-grpc-off"},
   "spec": {"metrics": {"preset": "basic"},
            "sinks": {"prometheus": {"enabled": false}, "grpc": {"enabled": false, "endpoint": ""}}}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-wildcard"},
   "spec": {"metrics": [{"name": "ok", "sqls": {"14": "SELECT 1"}}, {"name": "m", "sqls": {"*": "SELECT 1"}}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-both-roles"},
   "spec": {"metrics": [{"name": "m", "sqls": {"14": "SELECT 1"}, "masterOnly": true, "standbyOnly": true}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-duplicate-name"},
   "spec": {"metrics": [{"name": "m", "sqls": {"14": "SELECT 1"}}, {"name": "m", "sqls": {"14": "SELECT 2"}}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-empty-statement"},
   "spec": {"metrics": [{"name": "ok", "sqls": {"14": "SELECT 1", "15": ""}}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-no-statement"},
   "spec": {"metrics": [{"name": "ok", "sqls": {"14": "SELECT 1"}}, {"name": "none"}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-upper-case-name"},
   "spec": {"metrics": [{"name": "ordersQueue", "sqls": {"14": "SELECT 1"}}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-name-of-two-lines"},
   "spec": {"metrics": [{"name": "orders\nqueue", "sqls": {"14": "SELECT 1"}}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-long-name"},
   "spec": {"metrics": [{"name": "m234567890123456789012345678901234567890123456789012345678901234",
                         "sqls": {"14": "SELECT 1"}}]}},
  {"kind": "PgpilotMetricLibrary", "metadata": {"namespace": "b", "name": "library-key-with-newline"},
   "spec": {"metrics": [{"name": "m", "sqls": {"14\n": "SELECT 1"}}]}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "duplicate-name"},
   "spec": {"metrics": {"preset": "basic", "custom": [
              {"name": "m", "sqls": {"14": "SELECT 1"}}, {"name": "m", "sqls": {"14": "SELECT 2"}}]},
            "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "empty-statement"},
   "spec": {"metrics": {"custom": [{"name": "m", "sqls": {"14": ""}}]}, "sinks": {"prometheus": {"enabled": true}}}},
  {"kind": "PgpilotMonitor", "metadata": {"namespace": "b", "name": "uses-library-wildcard"},
   "spec": {"metrics": {"preset": "basic", "fromLibraries": [{"name": "fine-library"}, {"name": "library-wildcard"}]},
            "sinks": {"prometheus": {"enabled": true}}}}
]}`

// The upgrade notes give a command to find objects the stricter validation
// affects. A command that prints nothing because it is wrong reads exactly
// like "nothing to fix", so it is run here against known input.
func TestChangelog_UpgradeCheckCommandFindsAffectedObjects(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("jq is required in CI but was not found: %v", err)
		}
		t.Skip("jq not found in PATH")
	}

	changelog := readRepoFile(t, "CHANGELOG.md")
	m := regexp.MustCompile(`(?s)kubectl get pgpilotmonitors,pgpilotmetriclibraries -A -o json \| jq -r '(.*?)'\n`).
		FindStringSubmatch(changelog)
	if m == nil {
		t.Fatal("CHANGELOG.md no longer contains the upgrade check command")
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(jq, "-r", m[1])
	cmd.Stdin = strings.NewReader(upgradeCheckInput)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("jq failed: %v\n%s", err, stderr.String())
	}

	got := strings.Fields(strings.ReplaceAll(strings.TrimSpace(stdout.String()), " ", ":"))
	sort.Strings(got)
	// Not reported, among others: a monitor in namespace a that names a
	// library "library-wildcard" (the broken one of that name is in b), and
	// one that overrides a metric of its library by name.
	want := []string{
		"PgpilotMetricLibrary:b/library-both-roles",
		"PgpilotMetricLibrary:b/library-duplicate-name",
		"PgpilotMetricLibrary:b/library-empty-statement",
		"PgpilotMetricLibrary:b/library-key-with-newline",
		"PgpilotMetricLibrary:b/library-long-name",
		"PgpilotMetricLibrary:b/library-name-of-two-lines",
		"PgpilotMetricLibrary:b/library-no-statement",
		"PgpilotMetricLibrary:b/library-upper-case-name",
		"PgpilotMetricLibrary:b/library-wildcard",
		"PgpilotMonitor:b/both-roles",
		"PgpilotMonitor:b/duplicate-name",
		"PgpilotMonitor:b/empty-statement",
		"PgpilotMonitor:b/leading-zero-key",
		"PgpilotMonitor:b/no-sink",
		"PgpilotMonitor:b/no-sink-grpc-off",
		"PgpilotMonitor:b/uses-library-wildcard",
		"PgpilotMonitor:b/version-num-key",
		"PgpilotMonitor:b/wildcard-key",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the command reported:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The example dashboard is what most users start from. A monitor is known by
// its namespace and its name together; a query that selects or groups by the
// name alone draws two monitors of one name as one.
func TestDashboard_TellsMonitorsApartByNamespace(t *testing.T) {
	var dashboard struct {
		Panels []struct {
			Title   string `json:"title"`
			Type    string `json:"type"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
			Transformations []struct {
				Options struct {
					ExcludeByName map[string]bool `json:"excludeByName"`
				} `json:"options"`
			} `json:"transformations"`
		} `json:"panels"`
		Templating struct {
			List []struct {
				Name string `json:"name"`
			} `json:"list"`
		} `json:"templating"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "examples/grafana/pgpilot-overview.json")), &dashboard); err != nil {
		t.Fatal(err)
	}

	variables := make([]string, 0, len(dashboard.Templating.List))
	for _, v := range dashboard.Templating.List {
		variables = append(variables, v.Name)
	}
	at := func(name string) int { return slices.Index(variables, name) }
	if at("namespace") < 0 || at("dbname") < 0 || at("namespace") > at("dbname") {
		t.Errorf("variables %v: want namespace, and before dbname, which is chosen within it", variables)
	}

	grouping := regexp.MustCompile(`by \(([^)]*)\)`)
	exprs := 0
	for _, panel := range dashboard.Panels {
		for _, target := range panel.Targets {
			if target.Expr == "" {
				continue
			}
			exprs++
			if !strings.Contains(target.Expr, `namespace=~"$namespace"`) ||
				!strings.Contains(target.Expr, `dbname=~"$dbname"`) {
				t.Errorf("panel %q: %s does not select by namespace and dbname", panel.Title, target.Expr)
			}
			for _, by := range grouping.FindAllStringSubmatch(target.Expr, -1) {
				if strings.Contains(by[1], "dbname") && !strings.Contains(by[1], "namespace") {
					t.Errorf("panel %q groups by (%s): two monitors of one name become one", panel.Title, by[1])
				}
			}
		}
		// A table shows every label as a column. The namespace is one to
		// show; a scraper that sets its own leaves pgwatch's behind as
		// exported_namespace, which is one to hide.
		for _, transformation := range panel.Transformations {
			hidden := transformation.Options.ExcludeByName
			if hidden != nil && (!hidden["exported_namespace"] || hidden["namespace"]) {
				t.Errorf("panel %q hides %v", panel.Title, hidden)
			}
		}
	}
	if exprs < 10 {
		t.Errorf("only %d queries were looked at: has the dashboard changed its shape?", exprs)
	}
}

// docs/crd-reference.md is the reference of both CRDs: a field that the
// schema has and the reference does not is one nobody will find. Checked for
// the fields of spec and status, two levels down. A field counts as named
// where it is the first cell of a table row or part of a heading, or, for a
// field whose parent has a section of prose, a code span of its own in that
// section. What lies below the second level is either documented with its
// parent or a Kubernetes type that has a reference of its own.
func TestCRDReference_NamesEveryField(t *testing.T) {
	reference := readRepoFile(t, "docs/crd-reference.md")
	for file, kind := range map[string]string{
		"config/crd/bases/pgpilot.io_pgpilotmonitors.yaml":        "## PgpilotMonitor",
		"config/crd/bases/pgpilot.io_pgpilotmetriclibraries.yaml": "## PgpilotMetricLibrary",
	} {
		// Each kind has its part of the reference; `metrics` of a library
		// is not documented by `metrics` of a monitor.
		part := between(t, reference, "\n"+kind+"\n", "\n## ")
		root := crdSchema(t, file)
		var walk func(schema map[string]any, path string, depth int)
		walk = func(schema map[string]any, path string, depth int) {
			if items, ok := schema["items"].(map[string]any); ok {
				schema = items
			}
			properties, _ := schema["properties"].(map[string]any)
			for name, raw := range properties {
				quoted := regexp.QuoteMeta(name)
				// `name`, `parent.name`, or `name.child` for an object that
				// has no row of its own.
				inTable := regexp.MustCompile("(?m)^\\| `([\\w\\[\\]]+\\.)*" + quoted + "(\\[\\])?(\\.[\\w\\[\\]]+)*`")
				inHeading := regexp.MustCompile("(?m)^#+ [^\n]*\\b" + quoted + "\\b")
				named := inTable.MatchString(part) || inHeading.MatchString(part)
				// A section of prose, without a table of its fields.
				if section := "\n### " + path + "\n"; !named && strings.Contains(part, section) {
					prose := between(t, part, section, "\n#")
					named = !strings.Contains(prose, "\n| ") && slices.Contains(codeSpans(prose), name)
				}
				if !named {
					t.Errorf("%s: %s.%s is not in docs/crd-reference.md", filepath.Base(file), path, name)
				}
				// The fields of a condition are Kubernetes' own.
				if child, ok := raw.(map[string]any); ok && depth < 2 && name != "conditions" {
					walk(child, path+"."+name, depth+1)
				}
			}
		}
		for _, top := range []string{"spec", "status"} {
			walk(schemaAt(t, root, top), top, 1)
		}
	}
}

// relabel applies Prometheus relabel rules of the actions keep and replace
// to the labels of a target, the way Prometheus does: the values of the
// source labels joined by ";", the regex anchored at both ends. It returns
// nil for a target that is dropped.
func relabel(t *testing.T, rules []map[string]any, labels map[string]string) map[string]string {
	t.Helper()
	out := map[string]string{}
	maps.Copy(out, labels)
	for _, rule := range rules {
		sources, _ := rule["source_labels"].([]any)
		values := make([]string, 0, len(sources))
		for _, source := range sources {
			values = append(values, out[source.(string)])
		}
		pattern, _ := rule["regex"].(string)
		if pattern == "" {
			pattern = "(.*)"
		}
		regex := regexp.MustCompile("^(?s:" + pattern + ")$")
		joined := strings.Join(values, ";")
		match := regex.FindStringSubmatchIndex(joined)
		action, _ := rule["action"].(string)
		switch action {
		case "keep":
			if match == nil {
				return nil
			}
		case "", "replace":
			if match == nil {
				continue
			}
			replacement, has := rule["replacement"].(string)
			if !has {
				replacement = "$1"
			}
			target, _ := rule["target_label"].(string)
			out[target] = string(regex.ExpandString(nil, replacement, joined, match))
		default:
			t.Fatalf("the test does not know the relabel action %q", action)
		}
	}
	return out
}

// The scrape configuration of the observability guide is copied into
// Prometheus and vmagent configurations. Its rules have to turn a collector
// pod into a target at the address of the pod and the port of its
// annotation, and leave every other pod out.
func TestObservability_ScrapeConfigurationFindsTheCollectors(t *testing.T) {
	doc := readRepoFile(t, "docs/observability.md")
	var config struct {
		ScrapeConfigs []struct {
			JobName         string           `json:"job_name"`
			HonorTimestamps *bool            `json:"honor_timestamps"`
			Discovery       []map[string]any `json:"kubernetes_sd_configs"`
			Relabel         []map[string]any `json:"relabel_configs"`
		} `json:"scrape_configs"`
	}
	for _, block := range regexp.MustCompile("(?s)```yaml\n(.*?)```").FindAllStringSubmatch(doc, -1) {
		if strings.Contains(block[1], "job_name: pgpilot-monitors") {
			if err := yaml.Unmarshal([]byte(block[1]), &config); err != nil {
				t.Fatalf("the scrape configuration is not YAML: %v", err)
			}
		}
	}
	if len(config.ScrapeConfigs) != 1 || len(config.ScrapeConfigs[0].Relabel) < 4 {
		t.Fatalf("docs/observability.md no longer has the scrape configuration of the job pgpilot-monitors")
	}
	rules := config.ScrapeConfigs[0].Relabel
	// The rules are written for what the discovery of pods provides.
	if discovery := config.ScrapeConfigs[0].Discovery; len(discovery) != 1 || discovery[0]["role"] != "pod" {
		t.Errorf("the job discovers %v; its rules read the labels of `role: pod`", discovery)
	}
	// pgwatch stamps each sample with the time its query ran. Prometheus
	// keeps those times by default, vmagent only when told, and the guide
	// offers the example for both.
	if honor := config.ScrapeConfigs[0].HonorTimestamps; honor == nil || !*honor {
		t.Error("the job does not set honor_timestamps: true; vmagent would stamp the samples itself")
	}

	// What Kubernetes service discovery says of a pod (role: pod).
	pod := func(ip string, more map[string]string) map[string]string {
		labels := map[string]string{
			"__address__":                 ip + ":9187",
			"__metrics_path__":            "/metrics",
			"__meta_kubernetes_pod_ip":    ip,
			"__meta_kubernetes_namespace": "team-a",
			"__meta_kubernetes_pod_label_app_kubernetes_io_name":    "pgpilot-monitor",
			"__meta_kubernetes_pod_label_pgpilot_io_monitor":        "orders",
			"__meta_kubernetes_pod_annotation_prometheus_io_scrape": "true",
			"__meta_kubernetes_pod_annotation_prometheus_io_port":   "9187",
			"__meta_kubernetes_pod_annotation_prometheus_io_path":   "/metrics",
		}
		for name, value := range more {
			if value == "" {
				delete(labels, name)
				continue
			}
			labels[name] = value
		}
		return labels
	}

	for name, c := range map[string]struct {
		labels  map[string]string
		address string // empty: the target is dropped
		path    string
	}{
		"a collector": {pod("10.244.1.7", nil), "10.244.1.7:9187", "/metrics"},
		"a collector on another port": {pod("10.244.1.7", map[string]string{
			"__address__": "10.244.1.7:9187", "__meta_kubernetes_pod_annotation_prometheus_io_port": "9200",
		}), "10.244.1.7:9200", "/metrics"},
		"a collector with an IPv6 address": {pod("fd00:10:244::1a", map[string]string{
			"__address__": "[fd00:10:244::1a]:9187",
		}), "[fd00:10:244::1a]:9187", "/metrics"},
		"a collector that does not ask to be scraped": {pod("10.244.1.7", map[string]string{
			"__meta_kubernetes_pod_annotation_prometheus_io_scrape": "",
		}), "", ""},
		"another application that asks to be scraped": {pod("10.244.1.8", map[string]string{
			"__meta_kubernetes_pod_label_app_kubernetes_io_name": "payments",
		}), "", ""},
	} {
		got := relabel(t, rules, c.labels)
		switch {
		case c.address == "" && got != nil:
			t.Errorf("%s is scraped, at %s", name, got["__address__"])
		case c.address != "" && got == nil:
			t.Errorf("%s is not scraped", name)
		case c.address != "" && (got["__address__"] != c.address || got["__metrics_path__"] != c.path):
			t.Errorf("%s is scraped at %s%s, want %s%s", name, got["__address__"], got["__metrics_path__"], c.address, c.path)
		case c.address != "" && got["monitor"] != "orders":
			t.Errorf("%s: the series do not carry the monitor, labels %v", name, got)
		// The one label that is there for a collector that cannot connect.
		case c.address != "" && got["namespace"] != "team-a":
			t.Errorf("%s: the target does not carry the namespace of the monitor, labels %v", name, got)
		}
	}

	// The names the rules go by are the ones the operator and the guide use.
	labels := readRepoFile(t, "internal/builder/labels.go")
	for _, said := range []string{`AppName   = "pgpilot-monitor"`, `LabelMonitorName  = "pgpilot.io/monitor"`} {
		if !strings.Contains(labels, said) {
			t.Errorf("internal/builder/labels.go no longer has %s, which the scrape configuration selects by", said)
		}
	}
	for _, annotation := range []string{`prometheus.io/scrape: "true"`, `prometheus.io/port: "9187"`} {
		if !strings.Contains(doc, annotation) {
			t.Errorf("docs/observability.md no longer tells the reader to set %s", annotation)
		}
	}
}

// The samples go where they are applied: `kubectl apply -k config/samples -n
// <namespace>` has to work in a namespace of the reader's choosing, and a
// sample that names a namespace of its own is refused wherever that
// namespace does not exist.
func TestSamples_NameNoNamespace(t *testing.T) {
	samples, err := filepath.Glob(filepath.Join(repoRoot, "config", "samples", "pgpilot_v1_*.yaml"))
	if err != nil || len(samples) < 5 {
		t.Fatalf("samples: %v, %v", samples, err)
	}
	listed := readRepoFile(t, "config/samples/kustomization.yaml")
	libraries := map[string]bool{}
	var referenced []string
	for _, sample := range samples {
		name := filepath.Base(sample)
		for document := range strings.SplitSeq(readRepoFile(t, "config/samples/"+name), "\n---\n") {
			var object struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"metadata"`
				Spec struct {
					Metrics struct {
						FromLibraries []struct {
							Name string `json:"name"`
						} `json:"fromLibraries"`
					} `json:"metrics"`
				} `json:"spec"`
			}
			// A library has a list under spec.metrics, a monitor an object.
			_ = yaml.Unmarshal([]byte(document), &object)
			if object.Kind == "" {
				continue
			}
			if object.Metadata.Namespace != "" {
				t.Errorf("config/samples/%s puts %s %s into the namespace %s", name, object.Kind,
					object.Metadata.Name, object.Metadata.Namespace)
			}
			if !strings.Contains(listed, "- "+name+"\n") {
				continue
			}
			if object.Kind == "PgpilotMetricLibrary" {
				libraries[object.Metadata.Name] = true
			}
			for _, library := range object.Spec.Metrics.FromLibraries {
				referenced = append(referenced, library.Name)
			}
		}
	}
	// What `kubectl apply -k config/samples` creates is complete in itself,
	// but for the Secret, which the header of the sample tells how to make.
	if len(referenced) == 0 {
		t.Error("the samples of the kustomization no longer show a monitor that uses a library")
	}
	for _, library := range referenced {
		if !libraries[library] {
			t.Errorf("the sample monitor uses the library %s, which the kustomization does not create", library)
		}
	}
	if regexp.MustCompile(`(?m)^namespace:`).MatchString(listed) {
		t.Error("config/samples/kustomization.yaml sets a namespace: `kubectl apply -k config/samples -n <namespace>` " +
			"would put the samples somewhere else")
	}
	monitor := readRepoFile(t, "config/samples/pgpilot_v1_pgpilotmonitor.yaml")
	secret := regexp.MustCompile(`credentialsSecret:\s+name: (\S+)`).FindStringSubmatch(monitor)
	if secret == nil || !strings.Contains(monitor, "kubectl create secret generic "+secret[1]+" ") {
		t.Errorf("the sample monitor reads the Secret %v and its header does not say how to create it", secret)
	}
	// The Secret of the header has the keys the monitor reads: the defaults
	// of the API, since the sample names none.
	if strings.Contains(monitor, "usernameKey:") || strings.Contains(monitor, "passwordKey:") {
		t.Fatal("the sample monitor names keys of its own; this test compares the header with the defaults")
	}
	schema := crdSchema(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml")
	credentials := schemaAt(t, schema, "spec", "database", "credentialsSecret")
	for _, field := range []string{"usernameKey", "passwordKey"} {
		key, _ := schemaAt(t, credentials, field)["default"].(string)
		if key == "" || !strings.Contains(monitor, "--from-literal="+key+"=") {
			t.Errorf("the monitor reads the key %q (the default of %s), and the Secret of the header does not have it",
				key, field)
		}
	}
	if !strings.Contains(monitor, "kubectl apply -k config/samples -n ") {
		t.Error("the sample monitor no longer says how the samples are applied")
	}
}

// The dashboard queries series by name. A series is pgwatch_<metric>_<column>:
// each one a panel asks for has to be a column that the metric's SQL returns
// in the pgwatch release the operator is built for, or the panel shows "No
// data" for ever. For a statistic that moved between PostgreSQL versions the
// panel has to ask both places.
func TestDashboard_QueriesSeriesThatPgwatchExports(t *testing.T) {
	var registry struct {
		Metrics map[string]struct {
			SQLs        map[string]string `json:"sqls"`
			StorageName string            `json:"storage_name"`
		} `json:"metrics"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "internal/builder/pgwatchdata/metrics.yaml")), &registry); err != nil {
		t.Fatal(err)
	}
	// versionsWith returns the version keys of the metric whose SQL returns
	// a column of that name, and all its version keys. A series carries the
	// storage name of its metric where the metric has one.
	versionsWith := func(series string) (metric string, with, all []string) {
		name := strings.TrimPrefix(series, "pgwatch_")
		for candidate, definition := range registry.Metrics {
			prefix := candidate
			if definition.StorageName != "" {
				prefix = definition.StorageName
			}
			column, isOf := strings.CutPrefix(name, prefix+"_")
			if !isOf && name != prefix {
				continue
			}
			if name == prefix {
				column = prefix
			}
			returned := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(column) + `\b`)
			var has []string
			for version, sql := range definition.SQLs {
				if returned.MatchString(sql) {
					has = append(has, version)
				}
			}
			if len(has) > len(with) {
				metric, with = candidate, has
				all = all[:0]
				for version := range definition.SQLs {
					all = append(all, version)
				}
			}
		}
		sort.Strings(with)
		sort.Strings(all)
		return metric, with, all
	}

	var dashboard struct {
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "examples/grafana/pgpilot-overview.json")), &dashboard); err != nil {
		t.Fatal(err)
	}
	series := regexp.MustCompile(`pgwatch_[a-z0-9_]+`)
	seen := 0
	for _, panel := range dashboard.Panels {
		for _, target := range panel.Targets {
			names := series.FindAllString(target.Expr, -1)
			// The version keys the metrics of the query have, and the ones
			// under which a series of the query exists. A key is the lowest
			// PostgreSQL version its SQL is for.
			covered, required := map[string]bool{}, map[string]bool{}
			var partial []string
			for _, name := range names {
				seen++
				metric, with, all := versionsWith(name)
				if metric == "" {
					t.Errorf("panel %q asks for %s, which no metric of pgwatch exports", panel.Title, name)
					continue
				}
				for _, version := range with {
					covered[version] = true
				}
				if len(with) < len(all) {
					partial = append(partial, fmt.Sprintf("%s (metric %s, PostgreSQL versions %v of %v)", name, metric, with, all))
					for _, version := range all {
						required[version] = true
					}
				}
			}
			// A column that only some PostgreSQL versions have needs a
			// companion in the same query that covers the rest: version 17
			// moved the checkpoint counters to another view.
			for version := range required {
				if !covered[version] {
					t.Errorf("panel %q shows nothing from PostgreSQL %s on: its query %s asks for %s",
						panel.Title, version, target.Expr, strings.Join(partial, " and "))
				}
			}
		}
	}
	if seen < 15 {
		t.Errorf("only %d series were found in the dashboard: has it changed its shape?", seen)
	}
}

// exportedBy reports whether a series name is one the pgwatch release of the
// operator can export: pgwatch_<metric>, or pgwatch_<metric>_<column> with a
// column the SQL of the metric names.
func exportedBy(sqls map[string]map[string]string, series string) bool {
	name := strings.TrimPrefix(series, "pgwatch_")
	for metric, versions := range sqls {
		if name == metric {
			return true
		}
		column, isOf := strings.CutPrefix(name, metric+"_")
		if !isOf {
			continue
		}
		returned := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(column) + `\b`)
		for _, sql := range versions {
			if returned.MatchString(sql) {
				return true
			}
		}
	}
	return false
}

// The guides, the scenarios of the test databases and the comments of their
// scripts tell the reader which series to watch. A name that pgwatch does
// not export sends them looking for something that never comes.
func TestDocs_NameSeriesThatPgwatchExports(t *testing.T) {
	var registry struct {
		Metrics map[string]struct {
			SQLs        map[string]string `json:"sqls"`
			StorageName string            `json:"storage_name"`
		} `json:"metrics"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "internal/builder/pgwatchdata/metrics.yaml")), &registry); err != nil {
		t.Fatal(err)
	}
	// By the name the series carry: the storage name of a metric that has
	// one (the reco_ metrics are all pgwatch_recommendations_...).
	sqls := map[string]map[string]string{}
	for metric, definition := range registry.Metrics {
		name := metric
		if definition.StorageName != "" {
			name = definition.StorageName
		}
		if sqls[name] == nil {
			sqls[name] = map[string]string{}
		}
		for version, sql := range definition.SQLs {
			sqls[name][metric+"/"+version] = sql
		}
	}

	var files []string
	for _, pattern := range []string{
		"README.md", "docs/*.md", "hack/*/*.md", "hack/testdb/stress/*.sh", "hack/testdb/init/*.sh",
		"hack/*/setup.sh", "config/samples/*.yaml",
	} {
		matches, err := filepath.Glob(filepath.Join(repoRoot, pattern))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	if len(files) < 20 {
		t.Fatalf("only %d files were found to look at", len(files))
	}
	// Not series of a metric: the collector's own counters, a password of
	// the test databases, the metrics the examples define themselves, and a
	// series the upgrade guide names as what pgwatch 5 called it.
	const renamed = "pgwatch_recommendations_duplicate_count"
	own := regexp.MustCompile(
		`^pgwatch_(exporter|secret|creds|e2e_|<|orders_queue_depth|payments_failed_rate|active_users)`)
	series := regexp.MustCompile(`pgwatch_[a-z0-9_]*[a-z0-9]`)
	seen := 0
	for _, file := range files {
		rel, _ := filepath.Rel(repoRoot, file)
		text := readRepoFile(t, rel)
		for _, name := range series.FindAllString(text, -1) {
			if own.MatchString(name) || (name == renamed && strings.HasSuffix(rel, "upgrading.md")) {
				continue
			}
			seen++
			if !exportedBy(sqls, name) {
				t.Errorf("%s names the series %s, which pgwatch does not export", rel, name)
			}
		}
	}
	if seen < 50 {
		t.Errorf("only %d series names were found: has the way they are written changed?", seen)
	}
}

// AGENTS.md tells contributors which tests hold two things together and
// which make targets check a change. A test or a target it names has to be
// there.
func TestAgentsGuide_NamesTestsAndTargetsThatExist(t *testing.T) {
	guide := readRepoFile(t, "AGENTS.md")
	if strings.Contains(guide, "dist/chart") || strings.Contains(guide, "kubebuilder edit --plugins=helm") {
		t.Error("AGENTS.md speaks of a generated chart; the chart of this repository is written by hand")
	}

	var sources strings.Builder
	for _, pattern := range []string{"test/*/*_test.go", "internal/*/*_test.go", "cmd/*_test.go"} {
		files, err := filepath.Glob(filepath.Join(repoRoot, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			rel, _ := filepath.Rel(repoRoot, file)
			sources.WriteString(readRepoFile(t, rel))
		}
	}
	tests := regexp.MustCompile("`(Test[A-Za-z0-9_]+)`").FindAllStringSubmatch(guide, -1)
	if len(tests) < 6 {
		t.Fatalf("AGENTS.md names only %d tests: has the table gone?", len(tests))
	}
	for _, test := range tests {
		if !strings.Contains(sources.String(), "func "+test[1]+"(") {
			t.Errorf("AGENTS.md names the test %s, which does not exist", test[1])
		}
	}

	makefile := readRepoFile(t, "Makefile")
	targets := regexp.MustCompile(`make ([a-z][a-z0-9-]+)`).FindAllStringSubmatch(guide, -1)
	if len(targets) < 8 {
		t.Fatalf("AGENTS.md names only %d make targets", len(targets))
	}
	for _, target := range targets {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(target[1]) + `:`).MatchString(makefile) {
			t.Errorf("AGENTS.md tells the reader to run make %s, and the Makefile has no such target", target[1])
		}
	}
	// The files and directories of its layout.
	for _, path := range regexp.MustCompile(`(?m)^([a-z][A-Za-z0-9_./-]+[a-z/])\s{2,}\S`).FindAllStringSubmatch(
		between(t, guide, "## Layout", "## Never edit by hand"), -1) {
		name := strings.TrimSuffix(strings.Split(path[1], ",")[0], "/")
		if strings.Contains(name, "*") {
			matches, _ := filepath.Glob(filepath.Join(repoRoot, name))
			if len(matches) == 0 {
				t.Errorf("AGENTS.md lists %s, and nothing matches", name)
			}
			continue
		}
		if _, err := os.Stat(filepath.Join(repoRoot, name)); err != nil {
			t.Errorf("AGENTS.md lists %s, which does not exist", name)
		}
	}
}

// The setup scripts of the developer rig write manifests in heredocs that
// the shell expands (the namespace, the address of the machine). In such a
// heredoc a backtick or $( ) is a command the shell runs: a comment with a
// word in backticks ran that word on every setup.
func TestHackScripts_HeredocsRunNoCommands(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join(repoRoot, "hack", "*", "*.sh"))
	if err != nil {
		t.Fatal(err)
	}
	more, _ := filepath.Glob(filepath.Join(repoRoot, "hack", "*.sh"))
	scripts = append(scripts, more...)
	heredocs := 0
	for _, script := range scripts {
		rel, _ := filepath.Rel(repoRoot, script)
		inside, end, start := false, "", 0
		for i, line := range strings.Split(readRepoFile(t, rel), "\n") {
			if !inside {
				// <<EOF and <<-EOF expand; <<'EOF' and <<"EOF" do not.
				if open := regexp.MustCompile(`<<-?([A-Z_]+)\b`).FindStringSubmatch(line); open != nil {
					inside, end, start = true, open[1], i+1
					heredocs++
				}
				continue
			}
			if strings.TrimSpace(line) == end {
				inside = false
				continue
			}
			if strings.Contains(line, "`") || strings.Contains(line, "$(") {
				t.Errorf("%s:%d: the heredoc opened at line %d is expanded by the shell, and this line of it "+
					"runs a command: %s", rel, i+1, start, strings.TrimSpace(line))
			}
		}
	}
	if heredocs < 5 {
		t.Errorf("only %d expanded heredocs were found in the scripts under hack/", heredocs)
	}
}
