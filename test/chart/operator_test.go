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
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The tests of this file are about the operator's own pod and what stands
// around it: its metrics endpoint, the roles for the people who use it, its
// probes and its logs, and the value combinations the chart refuses.

const (
	releaseName    = "release-pgpilot-operator"
	metricsService = releaseName + "-metrics"
)

// named returns the one rendered object of a kind with that name, or nil.
func named(t *testing.T, objs []object, kind, name string) object {
	t.Helper()
	var found []object
	for _, o := range ofKind(objs, kind) {
		if nestedString(o, "metadata", "name") == name {
			found = append(found, o)
		}
	}
	if len(found) > 1 {
		t.Fatalf("rendered %d %s named %s", len(found), kind, name)
	}
	if len(found) == 0 {
		return nil
	}
	return found[0]
}

// manager returns the pod template and the container of the operator.
func manager(t *testing.T, objs []object) (pod, container object) {
	t.Helper()
	deps := ofKind(objs, "Deployment")
	if len(deps) != 1 {
		t.Fatalf("rendered %d Deployments, want 1", len(deps))
	}
	pod, _ = nested(deps[0], "spec", "template").(object)
	containers, _ := nested(pod, "spec", "containers").([]any)
	if len(containers) != 1 {
		t.Fatalf("the operator pod has %d containers, want 1", len(containers))
	}
	container, _ = containers[0].(object)
	return pod, container
}

// containerPorts returns the ports of the operator container by name.
func containerPorts(t *testing.T, objs []object) map[string]any {
	t.Helper()
	_, container := manager(t, objs)
	ports, _ := container["ports"].([]any)
	out := map[string]any{}
	for _, p := range ports {
		port, _ := p.(object)
		out[port["name"].(string)] = port["containerPort"]
	}
	return out
}

func hasArg(args []string, want string) bool { return slices.Contains(args, want) }

func argsWithPrefix(args []string, prefix string) []string {
	var out []string
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			out = append(out, a)
		}
	}
	return out
}

func kustomizeRole(t *testing.T, file string) object {
	t.Helper()
	return parseYAML(t, readFile(t, filepath.Join(repoRoot, "config", "rbac", file)), file)
}

// subjectsOf returns "kind/namespace/name" of the subjects of a binding.
func subjectsOf(binding object) []string {
	subjects, _ := binding["subjects"].([]any)
	out := make([]string, 0, len(subjects))
	for _, s := range subjects {
		subject, _ := s.(object)
		out = append(out, nestedString(subject, "kind")+"/"+nestedString(subject, "namespace")+"/"+
			nestedString(subject, "name"))
	}
	return out
}

// With the defaults the operator serves its metrics over HTTPS and asks the
// API server who is scraping. That takes a Service to find the port by, the
// right to ask, and a role for the scraper: without them the endpoint is
// there and nobody can read it.
func TestRender_OperatorMetrics_SecureByDefault(t *testing.T) {
	objs := render(t)

	args := managerArgs(t, objs)
	if !hasArg(args, "--metrics-bind-address=:8443") || !hasArg(args, "--metrics-secure=true") {
		t.Errorf("args %v: want the metrics on :8443, secure", args)
	}
	if got := containerPorts(t, objs)["metrics"]; got != float64(8443) {
		t.Errorf("container port metrics is %v, want 8443", got)
	}

	service := named(t, objs, "Service", metricsService)
	if service == nil {
		t.Fatalf("no Service %s", metricsService)
	}
	ports, _ := nested(service, "spec", "ports").([]any)
	if len(ports) != 1 {
		t.Fatalf("the metrics Service has the ports %v, want one", ports)
	}
	port, _ := ports[0].(object)
	if port["name"] != "https" || port["port"] != float64(8443) || port["targetPort"] != "metrics" {
		t.Errorf("the metrics Service has the port %v, want https 8443 to the container port metrics", port)
	}
	// It finds the operator pod, and only by labels the pod has.
	pod, _ := manager(t, objs)
	podLabels, _ := nested(pod, "metadata", "labels").(object)
	selector, _ := nested(service, "spec", "selector").(object)
	if len(selector) < 2 {
		t.Errorf("the metrics Service selects by %v", selector)
	}
	for key, value := range selector {
		if podLabels[key] != value {
			t.Errorf("the metrics Service selects %s=%v, and the pod has %v", key, value, podLabels[key])
		}
	}
	if got := nested(service, "spec", "type"); got != "ClusterIP" {
		t.Errorf("the metrics Service is of type %v", got)
	}

	// The right to ask who is scraping: the same as the kustomize install.
	auth := named(t, objs, "ClusterRole", releaseName+"-metrics-auth")
	if auth == nil {
		t.Fatal("no ClusterRole for the token and access reviews of the metrics endpoint")
	}
	want, got := permissions(t, kustomizeRole(t, "metrics_auth_role.yaml")), permissions(t, auth)
	if !slices.Equal(want, got) {
		t.Errorf("the metrics-auth role grants %v, the kustomize install %v", got, want)
	}
	binding := named(t, objs, "ClusterRoleBinding", releaseName+"-metrics-auth")
	if binding == nil {
		t.Fatal("the metrics-auth role is bound to nobody")
	}
	if nestedString(binding, "roleRef", "name") != releaseName+"-metrics-auth" ||
		nestedString(binding, "roleRef", "kind") != "ClusterRole" {
		t.Errorf("the metrics-auth binding refers to %v", binding["roleRef"])
	}
	if got := subjectsOf(binding); !slices.Equal(got, []string{"ServiceAccount/pgpilot-system/" + releaseName}) {
		t.Errorf("the metrics-auth role is bound to %v, want the operator's ServiceAccount", got)
	}

	// The role for the scraper: there, and bound to nobody.
	reader := named(t, objs, "ClusterRole", releaseName+"-metrics-reader")
	if reader == nil {
		t.Fatal("no ClusterRole for whoever scrapes the metrics")
	}
	if want := kustomizeRole(t, "metrics_reader_role.yaml")["rules"]; !reflect.DeepEqual(reader["rules"], want) {
		t.Errorf("the metrics-reader role has the rules %v, the kustomize install %v", reader["rules"], want)
	}
	for _, kind := range []string{"ClusterRoleBinding", "RoleBinding"} {
		for _, b := range ofKind(objs, kind) {
			if strings.HasSuffix(nestedString(b, "roleRef", "name"), "-metrics-reader") {
				t.Errorf("the chart binds the metrics-reader role, to %v", subjectsOf(b))
			}
		}
	}
}

func TestRender_OperatorMetrics_PlainAndOff(t *testing.T) {
	metricsRoles := func(objs []object) []string {
		var out []string
		for _, kind := range []string{"ClusterRole", "ClusterRoleBinding"} {
			for _, o := range ofKind(objs, kind) {
				if name := nestedString(o, "metadata", "name"); strings.Contains(name, "-metrics-") {
					out = append(out, kind+"/"+name)
				}
			}
		}
		return out
	}

	t.Run("plain HTTP asks nobody and needs no roles", func(t *testing.T) {
		objs := render(t, "--set", "metrics.secure=false")
		args := managerArgs(t, objs)
		if !hasArg(args, "--metrics-bind-address=:8443") || !hasArg(args, "--metrics-secure=false") {
			t.Errorf("args %v: want the metrics on :8443, not secure", args)
		}
		service := named(t, objs, "Service", metricsService)
		if service == nil {
			t.Fatal("no metrics Service")
		}
		ports, _ := nested(service, "spec", "ports").([]any)
		if port, _ := ports[0].(object); port["name"] != "http" {
			t.Errorf("the port of a plain endpoint is called %v, want http", port["name"])
		}
		if got := metricsRoles(objs); len(got) != 0 {
			t.Errorf("rendered %v for an endpoint that reviews no tokens", got)
		}
	})

	t.Run("off", func(t *testing.T) {
		for _, set := range []string{"metrics.enabled=false", "metrics.enabled=false,metrics.secure=false"} {
			objs := render(t, "--set", set)
			args := managerArgs(t, objs)
			if !hasArg(args, "--metrics-bind-address=0") {
				t.Errorf("%s: args %v do not turn the endpoint off", set, args)
			}
			if got := argsWithPrefix(args, "--metrics-secure"); len(got) != 0 {
				t.Errorf("%s: %v is passed for an endpoint that is off", set, got)
			}
			if _, has := containerPorts(t, objs)["metrics"]; has {
				t.Errorf("%s: the container still names a metrics port", set)
			}
			if len(ofKind(objs, "Service")) != 0 {
				t.Errorf("%s: rendered a Service for an endpoint that is off", set)
			}
			if got := metricsRoles(objs); len(got) != 0 {
				t.Errorf("%s: rendered %v", set, got)
			}
		}
	})

	t.Run("without rbac.create the chart writes no role at all", func(t *testing.T) {
		objs := render(t, "--set", "rbac.create=false")
		for _, kind := range []string{"ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding"} {
			if got := ofKind(objs, kind); len(got) != 0 {
				t.Errorf("rendered %d %s", len(got), kind)
			}
		}
		if named(t, objs, "Service", metricsService) == nil {
			t.Error("the metrics Service went with the roles")
		}
	})
}

// A certificate for the endpoint comes from a Secret: mounted, and named to
// the operator.
func TestRender_OperatorMetrics_Certificate(t *testing.T) {
	objs := render(t)
	pod, container := manager(t, objs)
	if nested(pod, "spec", "volumes") != nil || container["volumeMounts"] != nil {
		t.Errorf("by default nothing is mounted: volumes %v, mounts %v",
			nested(pod, "spec", "volumes"), container["volumeMounts"])
	}
	if got := argsWithPrefix(managerArgs(t, objs), "--metrics-cert"); len(got) != 0 {
		t.Errorf("by default the operator generates its certificate; got %v", got)
	}

	objs = render(t, "--set", "metrics.certSecretName=metrics-tls")
	pod, container = manager(t, objs)
	volumes, _ := nested(pod, "spec", "volumes").([]any)
	mounts, _ := container["volumeMounts"].([]any)
	if len(volumes) != 1 || len(mounts) != 1 {
		t.Fatalf("volumes %v, mounts %v: want one of each", volumes, mounts)
	}
	volume, _ := volumes[0].(object)
	mount, _ := mounts[0].(object)
	if nestedString(volume, "secret", "secretName") != "metrics-tls" {
		t.Errorf("the volume is %v, want the Secret metrics-tls", volume)
	}
	// The two files the operator serves, by name: a Secret without them
	// keeps the pod from starting, where the operator, given a directory
	// without them, would serve a certificate of its own and say nothing.
	// Not ca.crt, which a Secret of type kubernetes.io/tls need not have.
	wantItems := []any{
		object{"key": "tls.crt", "path": "tls.crt"}, object{"key": "tls.key", "path": "tls.key"},
	}
	if got := nested(volume, "secret", "items"); !reflect.DeepEqual(got, wantItems) {
		t.Errorf("the volume picks the keys %v, want %v", got, wantItems)
	}
	if nested(volume, "secret", "optional") != nil {
		t.Errorf("the Secret is optional: %v", volume)
	}
	if mount["name"] != volume["name"] || mount["readOnly"] != true {
		t.Errorf("the mount %v does not mount the volume %v read-only", mount, volume)
	}
	if want := "--metrics-cert-path=" + nestedString(mount, "mountPath"); !hasArg(managerArgs(t, objs), want) {
		t.Errorf("args %v: want %s", managerArgs(t, objs), want)
	}

	for _, set := range []string{
		"metrics.certSecretName=metrics-tls,metrics.secure=false",
		"metrics.certSecretName=metrics-tls,metrics.enabled=false",
	} {
		if out := renderFailure(t, "--set", set); !strings.Contains(out, "metrics.certSecretName") {
			t.Errorf("%s: the refusal does not name the value:\n%s", set, out)
		}
	}
}

// The ServiceMonitor is for clusters with prometheus-operator, and off until
// asked for.
func TestRender_OperatorMetrics_ServiceMonitor(t *testing.T) {
	if got := ofKind(render(t), "ServiceMonitor"); len(got) != 0 {
		t.Fatalf("rendered %d ServiceMonitors by default: the CRD may not be there", len(got))
	}

	endpointOf := func(t *testing.T, objs []object) (monitor, endpoint object) {
		t.Helper()
		monitor = named(t, objs, "ServiceMonitor", metricsService)
		if monitor == nil {
			t.Fatal("no ServiceMonitor")
		}
		endpoints, _ := nested(monitor, "spec", "endpoints").([]any)
		if len(endpoints) != 1 {
			t.Fatalf("endpoints %v, want one", endpoints)
		}
		endpoint, _ = endpoints[0].(object)

		// It selects the metrics Service, by labels the Service has, in the
		// namespace of the release, and scrapes the port by its name there.
		service := named(t, objs, "Service", metricsService)
		labels, _ := nested(service, "metadata", "labels").(object)
		selector, _ := nested(monitor, "spec", "selector", "matchLabels").(object)
		if len(selector) < 3 {
			t.Errorf("the ServiceMonitor selects by %v", selector)
		}
		for key, value := range selector {
			if labels[key] != value {
				t.Errorf("the ServiceMonitor selects %s=%v, and the Service has %v", key, value, labels[key])
			}
		}
		namespaces := nested(monitor, "spec", "namespaceSelector", "matchNames")
		if got := namespaces; !reflect.DeepEqual(got, []any{"pgpilot-system"}) {
			t.Errorf("the ServiceMonitor looks in the namespaces %v", got)
		}
		ports, _ := nested(service, "spec", "ports").([]any)
		if port, _ := ports[0].(object); endpoint["port"] != port["name"] {
			t.Errorf("the ServiceMonitor scrapes the port %v, and the Service calls it %v", endpoint["port"], port["name"])
		}
		if endpoint["path"] != "/metrics" {
			t.Errorf("path %v", endpoint["path"])
		}
		return monitor, endpoint
	}

	t.Run("secure", func(t *testing.T) {
		_, endpoint := endpointOf(t, render(t, "--set", "metrics.serviceMonitor.enabled=true"))
		if endpoint["scheme"] != "https" {
			t.Errorf("scheme %v, want https", endpoint["scheme"])
		}
		if endpoint["bearerTokenFile"] != "/var/run/secrets/kubernetes.io/serviceaccount/token" {
			t.Errorf("the scraper presents no token: %v", endpoint)
		}
		// The certificate is the operator's own, signed by nobody.
		if got := nested(endpoint, "tlsConfig"); !reflect.DeepEqual(got, object{"insecureSkipVerify": true}) {
			t.Errorf("tlsConfig %v, want only insecureSkipVerify", got)
		}
		if endpoint["interval"] != nil || endpoint["scrapeTimeout"] != nil {
			t.Errorf("interval %v and timeout %v are set; empty leaves them to Prometheus",
				endpoint["interval"], endpoint["scrapeTimeout"])
		}
	})

	t.Run("with a certificate to check, labels and an interval", func(t *testing.T) {
		values := valuesFile(t, `
metrics:
  certSecretName: metrics-tls
  serviceMonitor:
    enabled: true
    labels:
      release: kube-prometheus-stack
      control-plane: mine
    interval: 45s
    scrapeTimeout: 20s
    tlsConfig:
      serverName: release-pgpilot-operator-metrics.pgpilot-system.svc
      ca:
        secret:
          name: metrics-tls
          key: ca.crt
`)
		monitor, endpoint := endpointOf(t, render(t, "--values", values))
		labels, _ := nested(monitor, "metadata", "labels").(object)
		if labels["release"] != "kube-prometheus-stack" {
			t.Errorf("labels %v lack the one Prometheus selects by", labels)
		}
		if labels["control-plane"] != "controller-manager" {
			t.Errorf("a label of the values replaced the chart's own: %v", labels["control-plane"])
		}
		if endpoint["interval"] != "45s" || endpoint["scrapeTimeout"] != "20s" {
			t.Errorf("interval %v, timeout %v", endpoint["interval"], endpoint["scrapeTimeout"])
		}
		tls, _ := nested(endpoint, "tlsConfig").(object)
		if tls["serverName"] != metricsService+".pgpilot-system.svc" || tls["insecureSkipVerify"] != nil ||
			nestedString(tls, "ca", "secret", "name") != "metrics-tls" {
			t.Errorf("tlsConfig %v is not the one of the values", tls)
		}
	})

	t.Run("plain", func(t *testing.T) {
		_, endpoint := endpointOf(t, render(t, "--set", "metrics.serviceMonitor.enabled=true,metrics.secure=false"))
		if endpoint["scheme"] != "http" {
			t.Errorf("scheme %v, want http", endpoint["scheme"])
		}
		if endpoint["bearerTokenFile"] != nil || endpoint["tlsConfig"] != nil {
			t.Errorf("a plain endpoint is scraped with a token or TLS settings: %v", endpoint)
		}
	})

	t.Run("the text false does not turn it on", func(t *testing.T) {
		objs := render(t, "--set-string", "metrics.serviceMonitor.enabled=false")
		if got := ofKind(objs, "ServiceMonitor"); len(got) != 0 {
			t.Errorf("rendered %d ServiceMonitors", len(got))
		}
		out := renderFailure(t, "--set-string", "metrics.serviceMonitor.enabled=on")
		if !strings.Contains(out, "metrics.serviceMonitor.enabled must be true or false") {
			t.Errorf("the refusal does not name the value:\n%s", out)
		}
	})

	t.Run("refused without an endpoint", func(t *testing.T) {
		out := renderFailure(t, "--set", "metrics.serviceMonitor.enabled=true,metrics.enabled=false")
		if !strings.Contains(out, "metrics.serviceMonitor.enabled needs metrics.enabled=true") {
			t.Errorf("the refusal does not say why:\n%s", out)
		}
	})
}

// The roles for the people who use the operator are what the kustomize
// install offers as editor and viewer roles, for both kinds at once. The
// chart binds them to nobody, and adds them to the built-in roles only when
// asked: write access to monitors is as much as creating Deployments and
// reading Secrets, and a monitor can hold a password.
func TestRender_HelperRoles(t *testing.T) {
	const (
		toAdmin = "rbac.authorization.k8s.io/aggregate-to-admin"
		toEdit  = "rbac.authorization.k8s.io/aggregate-to-edit"
		toView  = "rbac.authorization.k8s.io/aggregate-to-view"
	)
	union := func(files ...string) []string {
		var out []string
		for _, file := range files {
			for _, p := range permissions(t, kustomizeRole(t, file)) {
				if !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	aggregation := func(role object) []string {
		labels, _ := nested(role, "metadata", "labels").(object)
		var out []string
		for key, value := range labels {
			if strings.HasPrefix(key, "rbac.authorization.k8s.io/") {
				if value != "true" {
					t.Errorf("label %s has the value %v", key, value)
				}
				out = append(out, key)
			}
		}
		slices.Sort(out)
		return out
	}

	objs := render(t)
	edit := named(t, objs, "ClusterRole", releaseName+"-edit")
	view := named(t, objs, "ClusterRole", releaseName+"-view")
	if edit == nil || view == nil {
		t.Fatal("the chart renders no roles for the people who use the operator")
	}
	if want, got := union("pgpilotmonitor_editor_role.yaml", "pgpilotmetriclibrary_editor_role.yaml"),
		permissions(t, edit); !slices.Equal(want, got) {
		t.Errorf("the edit role grants\n  %v\nthe editor roles of the kustomize install\n  %v", got, want)
	}
	if want, got := union("pgpilotmonitor_viewer_role.yaml", "pgpilotmetriclibrary_viewer_role.yaml"),
		permissions(t, view); !slices.Equal(want, got) {
		t.Errorf("the view role grants\n  %v\nthe viewer roles of the kustomize install\n  %v", got, want)
	}
	if got := append(aggregation(edit), aggregation(view)...); len(got) != 0 {
		t.Errorf("by default the roles are added to the built-in ones: %v", got)
	}
	for _, kind := range []string{"ClusterRoleBinding", "RoleBinding"} {
		for _, b := range ofKind(objs, kind) {
			if name := nestedString(b, "roleRef", "name"); strings.HasSuffix(name, "-edit") || strings.HasSuffix(name, "-view") {
				t.Errorf("the chart binds %s, to %v", name, subjectsOf(b))
			}
		}
	}

	objs = render(t, "--set", "rbac.helperRoles.aggregateToEdit=true")
	editRole := named(t, objs, "ClusterRole", releaseName+"-edit")
	if got := aggregation(editRole); !slices.Equal(got, []string{toAdmin, toEdit}) {
		t.Errorf("aggregateToEdit: the edit role carries %v", got)
	}
	if got := aggregation(named(t, objs, "ClusterRole", releaseName+"-view")); len(got) != 0 {
		t.Errorf("aggregateToEdit: the view role carries %v", got)
	}

	objs = render(t, "--set", "rbac.helperRoles.aggregateToView=true")
	if got := aggregation(named(t, objs, "ClusterRole", releaseName+"-view")); !slices.Equal(got, []string{toView}) {
		t.Errorf("aggregateToView: the view role carries %v", got)
	}
	if got := aggregation(named(t, objs, "ClusterRole", releaseName+"-edit")); len(got) != 0 {
		t.Errorf("aggregateToView: the edit role carries %v", got)
	}

	for _, set := range []string{"rbac.helperRoles.create=false", "rbac.create=false"} {
		objs = render(t, "--set", set+",rbac.helperRoles.aggregateToEdit=true")
		if named(t, objs, "ClusterRole", releaseName+"-edit") != nil ||
			named(t, objs, "ClusterRole", releaseName+"-view") != nil {
			t.Errorf("%s: the roles are rendered all the same", set)
		}
	}
	// A switch is true or false; the text "false" is not a way to say true.
	objs = render(t, "--set-string",
		"rbac.helperRoles.aggregateToEdit=false,rbac.helperRoles.aggregateToView=false")
	if got := append(aggregation(named(t, objs, "ClusterRole", releaseName+"-edit")),
		aggregation(named(t, objs, "ClusterRole", releaseName+"-view"))...); len(got) != 0 {
		t.Errorf("the text \"false\" turned the aggregation on: %v", got)
	}
	if named(t, render(t, "--set-string", "rbac.helperRoles.create=false"), "ClusterRole", releaseName+"-edit") != nil {
		t.Error("the text \"false\" for rbac.helperRoles.create renders the roles")
	}
	for _, value := range []string{"aggregateToEdit", "aggregateToView", "create"} {
		out := renderFailure(t, "--set-string", "rbac.helperRoles."+value+"=yes")
		if !strings.Contains(out, "rbac.helperRoles."+value+" must be true or false") {
			t.Errorf("%s=yes: the refusal does not name the value:\n%s", value, out)
		}
	}

	// The operator's own role is there without them.
	if named(t, render(t, "--set", "rbac.helperRoles.create=false"), "ClusterRole", releaseName+"-manager") == nil {
		t.Error("rbac.helperRoles.create=false took the operator's role away")
	}
}

// Without a name the operator would run as the default ServiceAccount of the
// namespace, and the chart would bind a ClusterRole that reads Secrets
// everywhere to an account every other pod there uses.
func TestRender_ServiceAccount_AnExistingOneHasToBeNamed(t *testing.T) {
	out := renderFailure(t, "--set", "serviceAccount.create=false")
	if !strings.Contains(out, "serviceAccount.name is required when serviceAccount.create=false") {
		t.Errorf("the refusal does not say what to set:\n%s", out)
	}
	out = renderFailure(t, "--set", "serviceAccount.create=false,rbac.create=false")
	if !strings.Contains(out, "serviceAccount.name") {
		t.Errorf("without rbac.create the pod would still run as the default account:\n%s", out)
	}

	objs := render(t, "--set", "serviceAccount.create=false,serviceAccount.name=existing")
	if got := ofKind(objs, "ServiceAccount"); len(got) != 0 {
		t.Errorf("rendered %d ServiceAccounts with create=false", len(got))
	}
	pod, _ := manager(t, objs)
	if got := nestedString(pod, "spec", "serviceAccountName"); got != "existing" {
		t.Errorf("the pod runs as %q, want existing", got)
	}
	bindings := append(ofKind(objs, "ClusterRoleBinding"), ofKind(objs, "RoleBinding")...)
	if len(bindings) < 3 {
		t.Fatalf("rendered %d bindings, want those of the manager, leader election and metrics", len(bindings))
	}
	for _, b := range bindings {
		if got := subjectsOf(b); !slices.Equal(got, []string{"ServiceAccount/pgpilot-system/existing"}) {
			t.Errorf("%s is bound to %v", nestedString(b, "metadata", "name"), got)
		}
	}

	// With create the name is optional, and a given one is used everywhere.
	objs = render(t, "--set", "serviceAccount.name=mine")
	if named(t, objs, "ServiceAccount", "mine") == nil {
		t.Error("the ServiceAccount is not created under the given name")
	}
	if pod, _ := manager(t, objs); nestedString(pod, "spec", "serviceAccountName") != "mine" {
		t.Error("the pod does not run as the given ServiceAccount")
	}
}

// Several operator pods are fine with leader election: one works, the others
// wait. Without it all of them reconcile every monitor at once.
func TestRender_Replicas(t *testing.T) {
	replicas := func(args ...string) any {
		deps := ofKind(render(t, args...), "Deployment")
		return nested(deps[0], "spec", "replicas")
	}
	if got := replicas(); got != float64(1) {
		t.Errorf("default replicas %v", got)
	}
	if got := replicas("--set", "replicaCount=3"); got != float64(3) {
		t.Errorf("replicaCount=3 renders %v", got)
	}
	// A number of a values file is a float.
	if got := replicas("--values", valuesFile(t, "replicaCount: 2\n")); got != float64(2) {
		t.Errorf("replicaCount: 2 of a values file renders %v", got)
	}
	if got := replicas("--set", "replicaCount=0"); got != float64(0) {
		t.Errorf("replicaCount=0 (the operator stopped) renders %v", got)
	}
	if got := replicas("--set", "replicaCount=1,leaderElection.enabled=false"); got != float64(1) {
		t.Errorf("one replica without leader election renders %v", got)
	}

	out := renderFailure(t, "--set", "replicaCount=2,leaderElection.enabled=false")
	if !strings.Contains(out, "replicaCount above 1 needs leaderElection.enabled=true") {
		t.Errorf("the refusal does not say why:\n%s", out)
	}
	// 08 and 010: a text with a leading zero would be read as 0 and as 8.
	for _, bad := range []string{
		"replicaCount=-1", "replicaCount=1.5", "replicaCount=many", "replicaCount=101",
		"replicaCount=08", "replicaCount=010",
	} {
		if out := renderFailure(t, "--set", bad); !strings.Contains(out, "replicaCount must be a whole number") {
			t.Errorf("%s: the refusal does not name the value:\n%s", bad, out)
		}
	}
}

// The operator listens for its probes where the kubelet asks.
func TestRender_HealthProbePort(t *testing.T) {
	check := func(t *testing.T, port int, args ...string) {
		t.Helper()
		want := float64(port)
		objs := render(t, args...)
		if flag := argsWithPrefix(managerArgs(t, objs), "--health-probe-bind-address"); len(flag) != 1 ||
			flag[0] != fmt.Sprintf("--health-probe-bind-address=:%d", port) {
			t.Errorf("flag %v, want port %d", flag, port)
		}
		ports := containerPorts(t, objs)
		if ports["health"] != want {
			t.Errorf("container port health is %v, want %v", ports["health"], want)
		}
		_, container := manager(t, objs)
		for probe, path := range map[string]string{"livenessProbe": "/healthz", "readinessProbe": "/readyz"} {
			port := nested(container, probe, "httpGet", "port")
			name, isName := port.(string)
			if !isName || ports[name] != want {
				t.Errorf("%s asks the port %v, which is not the one the operator listens on (%v)", probe, port, ports)
			}
			if nested(container, probe, "httpGet", "path") != path {
				t.Errorf("%s asks %v", probe, nested(container, probe, "httpGet", "path"))
			}
		}
	}
	t.Run("default", func(t *testing.T) { check(t, 8081) })
	t.Run("set", func(t *testing.T) { check(t, 9440, "--set", "healthProbe.port=9440") })
	t.Run("from a values file", func(t *testing.T) {
		check(t, 54919, "--values", valuesFile(t, "healthProbe:\n  port: 54919\n"))
	})
	// The stored values of an earlier release carry the address it had.
	t.Run("with the address of an earlier release", func(t *testing.T) {
		check(t, 8081, "--set", "healthProbe.bindAddress=:8081")
	})

	// ... and that address says nothing about a port set now.
	t.Run("set, with the address of an earlier release", func(t *testing.T) {
		check(t, 9440, "--set", "healthProbe.bindAddress=:8081,healthProbe.port=9440")
	})

	out := renderFailure(t, "--set", "healthProbe.bindAddress=:9999")
	if !strings.Contains(out, "healthProbe.bindAddress") || !strings.Contains(out, "set healthProbe.port") ||
		!strings.Contains(out, `--set healthProbe.bindAddress=""`) {
		t.Errorf("an address the probes would not follow is not refused with what to set:\n%s", out)
	}
	// What the message says to do works: the port of the old address, and
	// for an address with a host in it the value emptied. null is what is
	// left of a value that was taken out where the chart has no default.
	t.Run("the port of the address that was stored", func(t *testing.T) {
		check(t, 9999, "--set", "healthProbe.bindAddress=:9999,healthProbe.port=9999")
	})
	t.Run("the old address emptied", func(t *testing.T) {
		check(t, 9999, "--set", "healthProbe.port=9999", "--set", "healthProbe.bindAddress=")
	})
	t.Run("the old address taken out", func(t *testing.T) {
		check(t, 8081, "--set", "healthProbe.bindAddress=null")
	})
	if out := renderFailure(t, "--set", "healthProbe.bindAddress=127.0.0.1:9999,healthProbe.port=9999"); !strings.Contains(
		out, "healthProbe.bindAddress") {
		t.Errorf("an address with a host in it is dropped without a word:\n%s", out)
	}
	if out := renderFailure(t, "--set", "healthProbe.port=8443"); !strings.Contains(out, "port of the metrics endpoint") {
		t.Errorf("the port of the metrics endpoint is not refused:\n%s", out)
	}
	metricsOff := render(t, "--set", "healthProbe.port=8443,metrics.enabled=false")
	if got := containerPorts(t, metricsOff); got["health"] != float64(8443) {
		t.Errorf("with the metrics off 8443 is free; ports %v", got)
	}
	for _, bad := range []string{
		"healthProbe.port=0", "healthProbe.port=65536", "healthProbe.port=:8081", "healthProbe.port=010000",
	} {
		if out := renderFailure(t, "--set", bad); !strings.Contains(out, "healthProbe.port must be a whole number") {
			t.Errorf("%s: the refusal does not name the value:\n%s", bad, out)
		}
	}
}

// The operator logs JSON at info level unless told otherwise.
func TestRender_Logging(t *testing.T) {
	if got := argsWithPrefix(managerArgs(t, render(t)), "--zap"); len(got) != 0 {
		t.Errorf("by default the operator's own log settings apply; got %v", got)
	}
	args := managerArgs(t, render(t, "--set", "log.level=debug,log.format=console"))
	if !hasArg(args, "--zap-log-level=debug") || !hasArg(args, "--zap-encoder=console") {
		t.Errorf("args %v: want the level and the format", args)
	}
	if args := managerArgs(t, render(t, "--set", "log.level=2")); !hasArg(args, "--zap-log-level=2") {
		t.Errorf("a verbosity is not passed on: %v", args)
	}
	for bad, name := range map[string]string{
		"log.level=verbose": "log.level", "log.level=0": "log.level", "log.format=text": "log.format",
	} {
		if out := renderFailure(t, "--set", bad); !strings.Contains(out, name+" must be") {
			t.Errorf("%s: the refusal does not name the value:\n%s", bad, out)
		}
	}
}

func TestRender_ExtraArgsEnvAndPodMetadata(t *testing.T) {
	objs := render(t)
	_, container := manager(t, objs)
	if container["env"] != nil {
		t.Errorf("by default the container has the environment %v", container["env"])
	}

	values := valuesFile(t, `
extraArgs:
  - --enable-http2
  - --zap-stacktrace-level=panic
extraEnv:
  - name: HTTPS_PROXY
    value: http://proxy.example.com:3128
podAnnotations:
  example.com/scrape: "true"
  kubectl.kubernetes.io/default-container: other
podLabels:
  team: database
  control-plane: other
  app.kubernetes.io/name: other
`)
	objs = render(t, "--values", values)
	args := managerArgs(t, objs)
	if n := len(args); n < 2 || args[n-2] != "--enable-http2" || args[n-1] != "--zap-stacktrace-level=panic" {
		t.Errorf("the extra arguments are not the last ones, in their order: %v", args)
	}
	pod, container := manager(t, objs)
	env, _ := container["env"].([]any)
	proxy := object{"name": "HTTPS_PROXY", "value": "http://proxy.example.com:3128"}
	if len(env) != 1 || !reflect.DeepEqual(env[0], proxy) {
		t.Errorf("env %v", env)
	}
	annotations, _ := nested(pod, "metadata", "annotations").(object)
	if annotations["example.com/scrape"] != "true" || annotations["kubectl.kubernetes.io/default-container"] != "manager" {
		t.Errorf("annotations %v", annotations)
	}
	// A label of the values cannot take the pod out of its Deployment's
	// selector, or out of the metrics Service.
	labels, _ := nested(pod, "metadata", "labels").(object)
	if labels["team"] != "database" {
		t.Errorf("labels %v lack the one of the values", labels)
	}
	selector, _ := nested(ofKind(objs, "Deployment")[0], "spec", "selector", "matchLabels").(object)
	for key, value := range selector {
		if labels[key] != value {
			t.Errorf("the Deployment selects %s=%v, and its pod has %v", key, value, labels[key])
		}
	}

	for _, bad := range []string{"extraArgs={enable-http2}", "extraArgs=--enable-http2"} {
		if out := renderFailure(t, "--set", bad); !strings.Contains(out, "extraArgs") {
			t.Errorf("%s: the refusal does not name the value:\n%s", bad, out)
		}
	}

	// A flag the chart writes from a value of its own cannot be given again:
	// the operator takes the last one, and the replicas, the Service, the
	// roles and the probes would still be those of the value.
	for flag, value := range map[string]string{
		"--leader-elect=false":              "leaderElection.enabled",
		"-leader-elect=false":               "leaderElection.enabled",
		"--health-probe-bind-address=:9999": "healthProbe.port",
		"--metrics-bind-address=:9090":      "metrics.enabled",
		"--metrics-secure=false":            "metrics.secure",
		"--metrics-cert-path=/tmp/x":        "metrics.certSecretName",
		"--metrics-cert-name=cert.pem":      "metrics.certSecretName",
		"--metrics-cert-key=key.pem":        "metrics.certSecretName",
		"--credentials-recheck-interval=1m": "credentials.recheckInterval",
		"--allowed-image-repositories=x/":   "collector.allowedImageRepositories",
		"--collector-run-as-user=none":      "collector.runAsUser",
		"--migrate-stored-image-tag=false":  "migrations.storedImageTag",
		"--zap-log-level=debug":             "log.level",
		"--zap-encoder=console":             "log.format",
	} {
		out := renderFailure(t, "--set-json", `extraArgs=["`+flag+`"]`)
		if !strings.Contains(out, "is a flag the chart sets itself; use "+value) {
			t.Errorf("%s: not refused with the value to use (%s):\n%s", flag, value, out)
		}
	}
}

// Whatever the values, the probes ask a port the container names, and every
// Service port leads to one.
func TestRender_PortsAreConsistentAcrossTheToggles(t *testing.T) {
	for _, set := range []string{
		"", "metrics.enabled=false", "metrics.secure=false", "healthProbe.port=9000",
		"metrics.certSecretName=c", "metrics.serviceMonitor.enabled=true", "leaderElection.enabled=false",
	} {
		var args []string
		if set != "" {
			args = []string{"--set", set}
		}
		objs := render(t, args...)
		ports := containerPorts(t, objs)
		_, container := manager(t, objs)
		for _, probe := range []string{"livenessProbe", "readinessProbe"} {
			if name, _ := nested(container, probe, "httpGet", "port").(string); ports[name] == nil {
				t.Errorf("%q: %s asks the port %q, which the container does not name (%v)", set, probe, name, ports)
			}
		}
		for _, service := range ofKind(objs, "Service") {
			servicePorts, _ := nested(service, "spec", "ports").([]any)
			for _, p := range servicePorts {
				port, _ := p.(object)
				if name, _ := port["targetPort"].(string); ports[name] == nil {
					t.Errorf("%q: Service port %v leads to %q, which the container does not name (%v)",
						set, port["name"], name, ports)
				}
			}
		}
	}
}

// The documents name values of the chart, in code spans (`log.level`,
// `log.level: "2"`, `metrics.secure=false`) and in commands (--set a.b=c);
// each of them has to be a value the chart has. The paths are told from
// other dotted names by their first part, a top-level key of values.yaml.
func TestDocs_NameValuesTheChartHas(t *testing.T) {
	values := parseYAML(t, readFile(t, filepath.Join(chartDir, "values.yaml")), "values.yaml")
	top := make([]string, 0, len(values))
	for key := range values {
		top = append(top, regexp.QuoteMeta(key))
	}
	slices.Sort(top)
	path := "((?:" + strings.Join(top, "|") + ")(?:\\.[A-Za-z]+)+)"
	named := regexp.MustCompile("(?:`|--set(?:-string|-json)? '?)" + path + "(?:`|=|: )")

	docs, err := filepath.Glob(filepath.Join(repoRoot, "docs", "*.md"))
	if err != nil || len(docs) < 5 {
		t.Fatalf("documents: %v, %v", docs, err)
	}
	// The changelog says what happened to a value that is gone.
	gone := map[string]bool{"healthProbe.bindAddress": true}
	texts := map[string]string{
		"README.md":    string(readFile(t, filepath.Join(repoRoot, "README.md"))),
		"CHANGELOG.md": unreleased(t),
	}
	for _, doc := range docs {
		texts[filepath.Base(doc)] = string(readFile(t, doc))
	}
	seen := 0
	for doc, text := range texts {
		for _, match := range named.FindAllStringSubmatch(text, -1) {
			// `metrics.yaml` is a file of the collector, and `image.*` and
			// `metrics.*` are also fields of a monitor, written without
			// "spec." in the tables of the reference.
			if match[1] == "metrics.yaml" || doc == "crd-reference.md" || gone[match[1]] {
				continue
			}
			seen++
			var at any = values
			for key := range strings.SplitSeq(match[1], ".") {
				m, ok := at.(object)
				if _, has := m[key]; !ok || !has {
					t.Errorf("%s names the chart value %s, and values.yaml has no %s", doc, match[1], key)
					break
				}
				at = m[key]
			}
		}
	}
	if seen < 25 {
		t.Errorf("only %d chart values were found in the documents: has the way they are written changed?", seen)
	}
}

// unreleased returns the newest changes the changelog describes: what is
// under "Unreleased", and in the commit of a release, where that section is
// empty, the section of the release.
func unreleased(t *testing.T) string {
	t.Helper()
	return newestChanges(t, string(readFile(t, filepath.Join(repoRoot, "CHANGELOG.md"))))
}

func newestChanges(t *testing.T, changelog string) string {
	t.Helper()
	_, rest, found := strings.Cut(changelog, "\n## Unreleased\n")
	if !found {
		t.Fatal("CHANGELOG.md has no Unreleased section")
	}
	for {
		section, after, more := strings.Cut(rest, "\n## ")
		if strings.TrimSpace(section) != "" || !more {
			return section
		}
		// The heading of the next section, and what is under it.
		_, rest, _ = strings.Cut(after, "\n")
	}
}

// The tests that read the changelog go on reading it in the commit of a
// release, where `make release-prepare` has moved everything from
// "Unreleased" to the section of the release.
func TestNewestChanges_AreTheReleaseWhenNothingIsUnreleased(t *testing.T) {
	for name, c := range map[string]struct{ changelog, want string }{
		"between releases":   {"# Changelog\n\n## Unreleased\n\n- new\n\n## v1.0.0\n\n- old\n", "\n- new\n"},
		"a release":          {"# Changelog\n\n## Unreleased\n\n## v1.1.0\n\n- new\n\n## v1.0.0\n\n- old\n", "\n- new\n"},
		"nothing but a head": {"# Changelog\n\n## Unreleased\n", ""},
	} {
		if got := newestChanges(t, c.changelog); got != c.want {
			t.Errorf("%s: newest changes %q, want %q", name, got, c.want)
		}
	}
}

// clusterRolesOf renders the chart as a release of that name and returns the
// names of its ClusterRoles.
func clusterRolesOf(t *testing.T, release string) map[string]bool {
	t.Helper()
	helm := requireHelm(t)
	trackChartFiles(t)
	out, err := exec.Command(helm, "template", release, chartDir, "--namespace", "pgpilot-system",
		"--kube-version", kubeVersion, "--set", "installCRDs=false").Output()
	if err != nil {
		t.Fatalf("helm template: %v", err)
	}
	rendered := map[string]bool{}
	for _, doc := range docSeparator.Split(string(out), -1) {
		if obj := parseYAML(t, []byte(doc), "rendered document"); nestedString(obj, "kind") == "ClusterRole" {
			rendered[nestedString(obj, "metadata", "name")] = true
		}
	}
	return rendered
}

// The quickstart installs the chart as the release pgpilot-operator, and it
// and the observability guide give commands that bind the roles of that
// release: the roles the commands name are the ones the release has.
func TestDocs_BindTheRolesOfTheRelease(t *testing.T) {
	quickstart := string(readFile(t, filepath.Join(repoRoot, "docs", "quickstart.md")))
	if !strings.Contains(quickstart, "helm install pgpilot-operator ") {
		t.Fatal("docs/quickstart.md no longer installs the release as pgpilot-operator")
	}
	rendered := clusterRolesOf(t, "pgpilot-operator")

	bound := regexp.MustCompile(`--clusterrole=(\S+)`)
	for doc, want := range map[string]string{
		"docs/quickstart.md":    "pgpilot-operator-edit",
		"docs/observability.md": "pgpilot-operator-metrics-reader",
	} {
		text := string(readFile(t, filepath.Join(repoRoot, doc)))
		commands := bound.FindAllStringSubmatch(text, -1)
		if len(commands) == 0 {
			t.Errorf("%s binds no role any more", doc)
		}
		names := make([]string, 0, len(commands))
		for _, command := range commands {
			names = append(names, command[1])
			if !rendered[command[1]] {
				t.Errorf("%s binds the ClusterRole %s, and the release pgpilot-operator has %v", doc, command[1], rendered)
			}
		}
		if !slices.Contains(names, want) {
			t.Errorf("%s binds %v, not %s", doc, names, want)
		}
	}

	// For a release of another name the documents give the rule, and the
	// rule is the chart's.
	other := clusterRolesOf(t, "pgo")
	for _, role := range []string{"edit", "view", "metrics-reader"} {
		if !other["pgo-pgpilot-operator-"+role] {
			t.Errorf("the release pgo has no ClusterRole pgo-pgpilot-operator-%s: %v", role, other)
		}
	}
	rule := "`<release name>-pgpilot-operator"
	for _, doc := range []string{"docs/quickstart.md", "docs/observability.md", "docs/security.md"} {
		if text := string(readFile(t, filepath.Join(repoRoot, doc))); !strings.Contains(text, rule) {
			t.Errorf("%s does not say what the objects of a release of another name are called", doc)
		}
	}
	// No document names an object by the release name alone.
	for _, file := range []string{
		"docs/quickstart.md", "docs/observability.md", "docs/security.md", "charts/pgpilot-operator/values.yaml",
	} {
		text := string(readFile(t, filepath.Join(repoRoot, file)))
		if wrong := regexp.MustCompile(`<release name>-(edit|view|metrics)`).FindString(text); wrong != "" {
			t.Errorf("%s calls an object %s; the chart names its objects by the full name", file, wrong)
		}
	}
}

// absentIn lists the paths of the values that defaults has and earlier does
// not, as arguments that take them out of a render: `--set path=null`.
func absentIn(earlier, defaults object, prefix string) []string {
	var out []string
	for key, value := range defaults {
		path := prefix + key
		old, has := earlier[key]
		if !has {
			out = append(out, "--set", path+"=null")
			continue
		}
		oldMap, oldIsMap := old.(object)
		newMap, newIsMap := value.(object)
		if oldIsMap && newIsMap {
			out = append(out, absentIn(oldMap, newMap, path+".")...)
		}
	}
	return out
}

// overlay puts the values of over on top of a copy of base.
func overlay(base, over object) object {
	out := object{}
	maps.Copy(out, base)
	for key, value := range over {
		baseMap, baseIsMap := out[key].(object)
		overMap, overIsMap := value.(object)
		if baseIsMap && overIsMap {
			out[key] = overlay(baseMap, overMap)
			continue
		}
		out[key] = value
	}
	return out
}

// `helm upgrade --reuse-values` renders this chart with the values of the
// release before it, which know nothing of the values added since. With the
// values of the last published chart (0.1.1, operator v1.0.1) the chart has
// to render what its defaults do: a value that is not there at all behaves
// as its default. That holds for an upgrade that changes nothing, and for
// one that sets a value of this release on top, which is what people reuse
// values for.
func TestRender_ValuesOfThePublishedReleaseRenderAsTheDefaults(t *testing.T) {
	published := filepath.Join("testdata", "values-v1.0.1.yaml")
	earlier := parseYAML(t, readFile(t, published), published)
	defaults := parseYAML(t, readFile(t, filepath.Join(chartDir, "values.yaml")), "values.yaml")
	if removed := absentIn(earlier, defaults, ""); len(removed) < 2*10 {
		t.Fatalf("only %v are new since the published release: is %s still that release's?", removed, published)
	}
	// healthProbe.bindAddress ":8081" comes with the earlier values.
	if nested(earlier, "healthProbe", "bindAddress") != ":8081" ||
		nested(defaults, "healthProbe", "bindAddress") != nil {
		t.Fatal("the earlier values are expected to carry healthProbe.bindAddress, and the chart to have dropped it")
	}

	for name, optIn := range map[string]string{
		"nothing":                    "{}",
		"a ServiceMonitor":           "metrics: {serviceMonitor: {enabled: true}}",
		"a ServiceMonitor with more": "metrics: {serviceMonitor: {enabled: true, interval: 1m, labels: {release: x}}}",
		"a certificate":              "metrics: {certSecretName: metrics-tls}",
		"plain metrics":              "metrics: {secure: false}",
		"a log level":                "log: {level: debug}",
		"a log format":               "log: {format: console}",
		"aggregated roles":           "rbac: {helperRoles: {aggregateToEdit: true}}",
		"no helper roles":            "rbac: {helperRoles: {create: false}}",
		"a health port":              "healthProbe: {port: 9440}",
		"pod labels and annotations": "{podLabels: {team: a}, podAnnotations: {example.com/a: b}}",
		"more arguments":             "{extraArgs: [--enable-http2], extraEnv: [{name: A, value: b}]}",
		"a user for the collectors":  "collector: {runAsUser: 1001}",
		"allowed image repositories": "collector: {allowedImageRepositories: [ghcr.io/]}",
		"a recheck interval":         "credentials: {recheckInterval: 1m}",
		"no inline credentials":      "credentials: {inline: false}",
		"the tag migration off":      "migrations: {storedImageTag: false}",
		"no leader election":         "leaderElection: {enabled: false}",
		"two replicas":               "replicaCount: 2",
	} {
		t.Run(name, func(t *testing.T) {
			optInFile := valuesFile(t, optIn+"\n")
			// What the release has stored after this upgrade: its earlier
			// values with the new one on top, and nothing else.
			stored := overlay(earlier, parseYAML(t, []byte(optIn), name))
			removed := absentIn(stored, defaults, "")

			want := render(t, "--values", optInFile)
			got := render(t, append([]string{"--values", published, "--values", optInFile}, removed...)...)
			if len(got) != len(want) {
				t.Fatalf("rendered %d objects, the defaults with the same value render %d", len(got), len(want))
			}
			for i := range want {
				if !reflect.DeepEqual(got[i], want[i]) {
					t.Errorf("%s %s differs from the one of the defaults:\n got %v\nwant %v",
						nestedString(want[i], "kind"), nestedString(want[i], "metadata", "name"), got[i], want[i])
				}
			}
		})
	}
}
