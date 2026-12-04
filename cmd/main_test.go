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

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fakediscovery "k8s.io/client-go/discovery/fake"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func clusterServing(groupVersions ...string) *fakediscovery.FakeDiscovery {
	resources := make([]*metav1.APIResourceList, 0, len(groupVersions))
	for _, gv := range groupVersions {
		resources = append(resources, &metav1.APIResourceList{GroupVersion: gv})
	}
	return &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: resources}}
}

// What the command line says has to arrive in the settings the controllers
// are started with. Each flag is set to something other than its default
// here, so that one that is read and then left out shows.
func TestControllerOptionsFor(t *testing.T) {
	kubernetes := clusterServing("v1", "apps/v1")
	openShift := clusterServing("v1", "apps/v1", "security.openshift.io/v1")

	options, err := controllerOptionsFor(commandLine{
		credentialsRecheck:    7 * time.Minute,
		migrateStoredImageTag: false,
		collectorRunAsUser:    "1001",
		inlineCredentials:     false,
	}, true, kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	if !options.ServiceMonitorEnabled || options.CredentialsRecheck != 7*time.Minute || !options.KeepStoredImageTag ||
		!options.InlineCredentialsDisabled {
		t.Errorf("options %+v", options)
	}
	if uid := options.CollectorRunAsUser.RunAsUserIn("team"); uid == nil || *uid != 1001 {
		t.Errorf("--collector-run-as-user=1001 gives the collectors the user %v", uid)
	}

	// The defaults of the flags.
	defaults := commandLine{migrateStoredImageTag: true, collectorRunAsUser: "auto", inlineCredentials: true}
	options, err = controllerOptionsFor(defaults, false, kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	if options.ServiceMonitorEnabled || options.CredentialsRecheck != 0 || options.KeepStoredImageTag ||
		options.InlineCredentialsDisabled {
		t.Errorf("options %+v", options)
	}
	if uid := options.CollectorRunAsUser.RunAsUserIn("team"); uid == nil || *uid != 65534 {
		t.Errorf("by default the collectors run as %v", uid)
	}

	// The cluster is asked, and its answer used.
	options, err = controllerOptionsFor(commandLine{collectorRunAsUser: "auto"}, false, openShift)
	if err != nil {
		t.Fatal(err)
	}
	if uid := options.CollectorRunAsUser.RunAsUserIn("team"); uid != nil {
		t.Errorf("on OpenShift the collectors are given the user %d", *uid)
	}
	options, err = controllerOptionsFor(commandLine{collectorRunAsUser: "none"}, false, kubernetes)
	if err != nil || options.CollectorRunAsUser.RunAsUserIn("team") != nil {
		t.Errorf("--collector-run-as-user=none: %+v, %v", options, err)
	}

	// The list of allowed repositories arrives as a policy.
	withList := commandLine{
		collectorRunAsUser:       "auto",
		allowedImageRepositories: "registry.example.com/mirror/, ghcr.io/acme/pgwatch",
	}
	options, err = controllerOptionsFor(withList, false, kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	if got := options.ImagePolicy.String(); got != "ghcr.io/acme/pgwatch, registry.example.com/mirror/" {
		t.Errorf("--allowed-image-repositories gives the policy %q", got)
	}
	if options, err = controllerOptionsFor(defaults, false, kubernetes); err != nil || options.ImagePolicy.Restricts() {
		t.Errorf("without the flag: policy %q, %v", options.ImagePolicy.String(), err)
	}
	withTag := commandLine{collectorRunAsUser: "auto", allowedImageRepositories: "ghcr.io/acme/pgwatch:6.2.0"}
	if _, err := controllerOptionsFor(withTag, false, kubernetes); err == nil ||
		!strings.Contains(err.Error(), "--allowed-image-repositories") {
		t.Errorf("a list with a tag in it: %v", err)
	}

	// What cannot be run with is refused before anything is started.
	for name, flags := range map[string]commandLine{
		"a user that is none":            {collectorRunAsUser: "root"},
		"root":                           {collectorRunAsUser: "0"},
		"a recheck interval of a second": {credentialsRecheck: time.Second, collectorRunAsUser: "auto"},
	} {
		if _, err := controllerOptionsFor(flags, false, kubernetes); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := controllerOptionsFor(commandLine{collectorRunAsUser: "0"}, false, kubernetes); err == nil ||
		!strings.Contains(err.Error(), "which user the collectors run as") {
		t.Errorf("got %v", err)
	}
}

// logged returns what the operator writes for one info line, one debug line
// and one error, started with the given --zap flags.
func logged(t *testing.T, flags ...string) string {
	t.Helper()
	opts := logOptions()
	fs := flag.NewFlagSet("manager", flag.ContinueOnError)
	opts.BindFlags(fs)
	if err := fs.Parse(flags); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	logger := zap.New(zap.UseFlagOptions(&opts), zap.WriteTo(&out))
	logger.Info("reconciled", "monitor", "team-a/orders")
	logger.V(1).Info("looked at the pods")
	logger.Error(errors.New("refused"), "apply failed")
	return out.String()
}

// In a cluster the operator logs for a log pipeline: one JSON object a line,
// nothing below info level, and no stack trace for an ordinary line.
func TestLogOptions_ProductionByDefault(t *testing.T) {
	lines := strings.Split(strings.TrimSpace(logged(t)), "\n")
	if len(lines) != 2 {
		t.Fatalf("logged %d lines, want the info line and the error:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("a log line is not JSON: %v\n%s", err, line)
		}
		msg, _ := entry["msg"].(string)
		level, _ := entry["level"].(string)
		if msg == "" || level == "" || entry["ts"] == nil {
			t.Errorf("a log line lacks its message, level or time: %s", line)
		}
	}
	if !strings.Contains(lines[0], `"level":"info"`) || !strings.Contains(lines[0], `"monitor":"team-a/orders"`) ||
		strings.Contains(lines[0], "stacktrace") {
		t.Errorf("the info line is %s", lines[0])
	}
	if !strings.Contains(lines[1], `"level":"error"`) || !strings.Contains(lines[1], `"error":"refused"`) {
		t.Errorf("the error line is %s", lines[1])
	}
}

// `make run` and the chart's log values go through the --zap flags.
func TestLogOptions_FlagsChangeThem(t *testing.T) {
	devel := logged(t, "--zap-devel")
	if !strings.Contains(devel, "looked at the pods") || strings.HasPrefix(strings.TrimSpace(devel), "{") {
		t.Errorf("--zap-devel: want the debug line, written for a terminal:\n%s", devel)
	}
	if debug := logged(t, "--zap-log-level=debug"); !strings.Contains(debug, "looked at the pods") ||
		!strings.HasPrefix(debug, "{") {
		t.Errorf("--zap-log-level=debug: want the debug line, in JSON:\n%s", debug)
	}
	if console := logged(t, "--zap-encoder=console"); strings.HasPrefix(console, "{") ||
		strings.Contains(console, "looked at the pods") {
		t.Errorf("--zap-encoder=console: want the info level, not in JSON:\n%s", console)
	}
	if quiet := logged(t, "--zap-log-level=error"); strings.Contains(quiet, "reconciled") ||
		!strings.Contains(quiet, "apply failed") {
		t.Errorf("--zap-log-level=error: want the error only:\n%s", quiet)
	}
}

// commandLineInMain reads main.go: the fields of commandLine, and the body of
// func main.
func commandLineInMain(t *testing.T) (fields []string, body *ast.BlockStmt) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, isType := spec.(*ast.TypeSpec)
				if !isType || ts.Name.Name != "commandLine" {
					continue
				}
				for _, field := range ts.Type.(*ast.StructType).Fields.List {
					for _, name := range field.Names {
						fields = append(fields, name.Name)
					}
				}
			}
		case *ast.FuncDecl:
			if d.Name.Name == "main" && d.Recv == nil {
				body = d.Body
			}
		}
	}
	if len(fields) < 5 || body == nil {
		t.Fatalf("main.go: commandLine has the fields %v, func main found: %v", fields, body != nil)
	}
	return fields, body
}

// flagVariables returns the variables that flags are bound to in body, with
// the name of the flag: flag.XxxVar(&variable, "flag", ...).
func flagVariables(body *ast.BlockStmt) map[string]string {
	bound := map[string]string{}
	ast.Inspect(body, func(n ast.Node) bool {
		call, isCall := n.(*ast.CallExpr)
		if !isCall || len(call.Args) < 2 {
			return true
		}
		sel, isSel := call.Fun.(*ast.SelectorExpr)
		if !isSel || !strings.HasSuffix(sel.Sel.Name, "Var") {
			return true
		}
		if pkg, isIdent := sel.X.(*ast.Ident); !isIdent || pkg.Name != "flag" {
			return true
		}
		addr, isAddr := call.Args[0].(*ast.UnaryExpr)
		name, isLit := call.Args[1].(*ast.BasicLit)
		if isAddr && isLit {
			if variable, isIdent := addr.X.(*ast.Ident); isIdent {
				bound[variable.Name] = strings.Trim(name.Value, `"`)
			}
		}
		return true
	})
	return bound
}

// commandLineLiteral returns what the one commandLine literal of body sets:
// field -> variable.
func commandLineLiteral(t *testing.T, body *ast.BlockStmt) map[string]string {
	t.Helper()
	set := map[string]string{}
	literals := 0
	ast.Inspect(body, func(n ast.Node) bool {
		literal, isLiteral := n.(*ast.CompositeLit)
		if !isLiteral {
			return true
		}
		if typ, isIdent := literal.Type.(*ast.Ident); !isIdent || typ.Name != "commandLine" {
			return true
		}
		literals++
		for _, element := range literal.Elts {
			pair, isPair := element.(*ast.KeyValueExpr)
			if !isPair {
				t.Errorf("main sets a field of commandLine by position")
				continue
			}
			value, isIdent := pair.Value.(*ast.Ident)
			if !isIdent {
				t.Errorf("main sets commandLine.%s to something other than the variable of a flag", pair.Key)
				continue
			}
			set[pair.Key.(*ast.Ident).Name] = value.Name
		}
		return true
	})
	if literals != 1 {
		t.Fatalf("main builds %d commandLine literals, want the one it hands to controllerOptionsFor", literals)
	}
	return set
}

// main hands the flags the controllers go by to controllerOptionsFor in one
// literal. A field left out of it is the zero value whatever the flag says:
// for a flag that is on by default that is the opposite of the default. Every
// field has to be set there, from the variable its own flag is bound to.
func TestMain_HandsEveryFlagOfTheControllersOn(t *testing.T) {
	fields, body := commandLineInMain(t)
	bound, set := flagVariables(body), commandLineLiteral(t, body)
	seen := map[string]string{}
	for _, field := range fields {
		variable, isSet := set[field]
		switch {
		case !isSet:
			t.Errorf("main does not set commandLine.%s: the flag for it would change nothing", field)
		case bound[variable] == "":
			t.Errorf("main sets commandLine.%s from %s, which no flag is bound to", field, variable)
		case seen[variable] != "":
			t.Errorf("main sets commandLine.%s and commandLine.%s from the same flag, --%s",
				field, seen[variable], bound[variable])
		}
		seen[variable] = field
	}
	if bound[set["inlineCredentials"]] != "inline-credentials" ||
		bound[set["migrateStoredImageTag"]] != "migrate-stored-image-tag" {
		t.Errorf("the two flags that are on by default arrive as %q and %q",
			bound[set["inlineCredentials"]], bound[set["migrateStoredImageTag"]])
	}
}
