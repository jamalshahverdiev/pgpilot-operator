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

package chart

import (
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// permissions flattens RBAC rules into "group/resource:verb" entries, so two
// roles that group their rules differently can be compared.
func permissions(t *testing.T, role object) []string {
	t.Helper()
	rules, _ := role["rules"].([]any)
	if len(rules) == 0 {
		t.Fatalf("role %v has no rules", nested(role, "metadata", "name"))
	}
	set := map[string]bool{}
	for _, r := range rules {
		rule, _ := r.(object)
		groups, _ := rule["apiGroups"].([]any)
		resources, _ := rule["resources"].([]any)
		verbs, _ := rule["verbs"].([]any)
		if len(groups) == 0 || len(resources) == 0 || len(verbs) == 0 {
			t.Fatalf("rule without apiGroups, resources or verbs: %v", rule)
		}
		for _, g := range groups {
			for _, res := range resources {
				for _, v := range verbs {
					set[g.(string)+"/"+res.(string)+":"+v.(string)] = true
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func managerRoleOfChart(t *testing.T, extraArgs ...string) object {
	t.Helper()
	var found []object
	for _, o := range ofKind(render(t, extraArgs...), "ClusterRole") {
		if strings.HasSuffix(nestedString(o, "metadata", "name"), "-manager") {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		t.Fatalf("chart renders %d manager ClusterRoles, want 1", len(found))
	}
	return found[0]
}

// config/rbac/role.yaml is generated from the +kubebuilder:rbac markers next
// to the code that needs each permission. The chart's ClusterRole is written
// by hand; the two install paths must grant the operator exactly the same.
func TestChartRBAC_MatchesGeneratedRole(t *testing.T) {
	generated := parseYAML(t, readFile(t, filepath.Join(repoRoot, "config", "rbac", "role.yaml")), "role.yaml")

	want := permissions(t, generated)
	got := permissions(t, managerRoleOfChart(t))

	missing, extra := difference(want, got), difference(got, want)
	if len(missing) != 0 {
		t.Errorf("the chart's ClusterRole lacks permissions the operator needs:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(extra) != 0 {
		t.Errorf("the chart's ClusterRole grants more than config/rbac/role.yaml:\n  %s", strings.Join(extra, "\n  "))
	}
}

// The operator reads the one Secret a monitor names, and writes the one it
// generates for a monitor with inline credentials: created and updated by
// server-side apply (a patch), deleted when the monitor has none any more.
// Listing or watching Secrets would let it, and whoever compromises it, read
// every Secret in the cluster; neither is ever needed, nor is a plain update
// or deleting them in bulk.
func TestRBAC_SecretsAreReadOneAtATime(t *testing.T) {
	roles := map[string]object{
		"config/rbac/role.yaml": parseYAML(t,
			readFile(t, filepath.Join(repoRoot, "config", "rbac", "role.yaml")), "role.yaml"),
		"chart ClusterRole": managerRoleOfChart(t),
	}
	for name, role := range roles {
		t.Run(name, func(t *testing.T) {
			var onSecrets []string
			for _, p := range permissions(t, role) {
				if strings.HasPrefix(p, "/secrets:") || strings.Contains(p, "/*:") || strings.HasPrefix(p, "*/") {
					onSecrets = append(onSecrets, p)
				}
			}
			want := []string{"/secrets:create", "/secrets:delete", "/secrets:get", "/secrets:patch"}
			slices.Sort(onSecrets)
			if !slices.Equal(onSecrets, want) {
				t.Errorf("permissions on Secrets = %v, want exactly %v", onSecrets, want)
			}
		})
	}
}

func difference(a, b []string) []string {
	in := make(map[string]bool, len(b))
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}

// The three verbs on Secrets that only the Secret of inline credentials
// needs.
var secretWrites = []string{"/secrets:create", "/secrets:delete", "/secrets:patch"}

// credentials.inline=false is one switch for two things that have to go
// together: the operator is told to write no Secret, and its role loses the
// verbs it would need to. One without the other is an operator that fails at
// every monitor with inline credentials, or a role that grants what nothing
// uses.
func TestRender_WithoutInlineCredentialsTheOperatorCannotWriteSecrets(t *testing.T) {
	const flag = "--inline-credentials"
	find := func(args []string) []string {
		var found []string
		for _, a := range args {
			if strings.HasPrefix(a, flag) {
				found = append(found, a)
			}
		}
		return found
	}
	generated := permissions(t,
		parseYAML(t, readFile(t, filepath.Join(repoRoot, "config", "rbac", "role.yaml")), "role.yaml"))

	for name, on := range map[string][]string{
		"by default":                      nil,
		"set to true":                     {"--set", "credentials.inline=true"},
		"set to true as text":             {"--set-string", "credentials.inline=true"},
		"when the value is missing":       {"--set", "credentials.inline=null"},
		"when its block is missing":       {"--set", "credentials=null"},
		"with another value of the block": {"--set", "credentials.recheckInterval=1m"},
	} {
		t.Run("on "+name, func(t *testing.T) {
			if got := find(managerArgs(t, render(t, on...))); len(got) != 0 {
				t.Errorf("the chart renders %q; the flag must be absent so the operator's default (on) applies", got)
			}
			if got := permissions(t, managerRoleOfChart(t, on...)); !slices.Equal(got, generated) {
				t.Errorf("the role differs from config/rbac/role.yaml: lacks %v, adds %v",
					difference(generated, got), difference(got, generated))
			}
		})
	}

	// A values file or --set-string gives "false" as text; that must not
	// read as "on".
	for name, off := range map[string][]string{
		"off":         {"--set", "credentials.inline=false"},
		"off as text": {"--set-string", "credentials.inline=false"},
	} {
		t.Run(name, func(t *testing.T) { expectNoSecretWrites(t, generated, off...) })
	}

	t.Run("anything else is refused", func(t *testing.T) {
		for _, value := range []string{"no", "0", "off", "False"} {
			out := renderFailure(t, "--set-string", "credentials.inline="+value)
			if !strings.Contains(out, "credentials.inline must be true or false") {
				t.Errorf("credentials.inline=%s: %s", value, out)
			}
		}
	})

	// Go takes the last of a repeated flag: given again in extraArgs it
	// would turn the operator back on under the role that lost the verbs.
	t.Run("the flag is the chart's to write", func(t *testing.T) {
		for _, arg := range []string{"--inline-credentials=true", "-inline-credentials", "--inline-credentials=false"} {
			out := renderFailure(t, "--set", "credentials.inline=false", "--set", "extraArgs={"+arg+"}")
			if !strings.Contains(out, "is a flag the chart sets itself; use credentials.inline") {
				t.Errorf("extraArgs %s: %s", arg, out)
			}
		}
	})
}

// expectNoSecretWrites renders the chart with off, which turns inline
// credentials off, and checks what that changes and what it does not.
// generated holds the permissions of config/rbac/role.yaml.
func expectNoSecretWrites(t *testing.T, generated []string, off ...string) {
	t.Helper()
	const flag = "--inline-credentials"
	objs := render(t, off...)
	args := managerArgs(t, objs)
	var rest []string
	for _, a := range args {
		if !strings.HasPrefix(a, flag) {
			rest = append(rest, a)
		}
	}
	if len(args)-len(rest) != 1 || !slices.Contains(args, flag+"=false") {
		t.Errorf("args = %v, want exactly one %s=false", args, flag)
	}
	got := permissions(t, managerRoleOfChart(t, off...))
	if lacks := difference(generated, got); !slices.Equal(lacks, secretWrites) {
		t.Errorf("the role lacks %v of config/rbac/role.yaml, want it to lack exactly %v", lacks, secretWrites)
	}
	if adds := difference(got, generated); len(adds) != 0 {
		t.Errorf("the role grants %v, which config/rbac/role.yaml does not", adds)
	}
	if !slices.Contains(got, "/secrets:get") {
		t.Error("the role can no longer read the Secret a monitor names")
	}

	// No other role of the release gives back what this one lost.
	for _, kind := range []string{"ClusterRole", "Role"} {
		for _, role := range ofKind(objs, kind) {
			for _, p := range permissions(t, withResources(role)) {
				onSecrets := strings.HasPrefix(p, "/secrets:") || strings.Contains(p, "/*:") ||
					strings.HasPrefix(p, "*/") || strings.HasSuffix(p, ":*")
				if onSecrets && p != "/secrets:get" {
					t.Errorf("%s %s grants %s", kind, nestedString(role, "metadata", "name"), p)
				}
			}
		}
	}

	// Nothing else of the release changes with the switch.
	defaults := render(t)
	if len(objs) != len(defaults) {
		t.Fatalf("rendered %d objects, the defaults render %d", len(objs), len(defaults))
	}
	for i := range defaults {
		kind, name := nestedString(defaults[i], "kind"), nestedString(defaults[i], "metadata", "name")
		changes := kind == "Deployment" || (kind == "ClusterRole" && strings.HasSuffix(name, "-manager"))
		if !changes && !reflect.DeepEqual(objs[i], defaults[i]) {
			t.Errorf("%s %s differs from the one of the defaults", kind, name)
		}
	}
	if without := managerArgs(t, defaults); !slices.Equal(rest, without) {
		t.Errorf("other arguments changed:\n with:    %v\n without: %v", rest, without)
	}
}

// withResources returns role without the rules that name no resource (those
// for URLs such as /metrics), which permissions does not read.
func withResources(role object) object {
	out := object{"metadata": role["metadata"]}
	var rules []any
	all, _ := role["rules"].([]any)
	for _, r := range all {
		if rule, _ := r.(object); rule["resources"] != nil {
			rules = append(rules, rule)
		}
	}
	if len(rules) == 0 {
		// permissions refuses a role without rules; this one has none
		// that could name a Secret.
		rules = []any{object{"apiGroups": []any{"none"}, "resources": []any{"none"}, "verbs": []any{"none"}}}
	}
	out["rules"] = rules
	return out
}
