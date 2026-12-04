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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The image and the chart share one repository on Docker Hub, and
// docs/dockerhub.md is what that repository shows. It is read there, outside
// this repository: nothing in it may depend on where the file is.

const (
	dockerHubOverview   = "docs/dockerhub.md"
	dockerHubScript     = "hack/dockerhub-description.sh"
	dockerHubRepository = "jamalshahverdiev/pgpilot-operator"
	gitHubRepository    = "https://github.com/" + dockerHubRepository
)

// fencedBlocks returns the code blocks of a Markdown document that open with
// the given info string.
func fencedBlocks(doc, info string) []string {
	found := regexp.MustCompile("(?s)\n```"+info+"\n(.*?)\n```").FindAllStringSubmatch(doc, -1)
	blocks := make([]string, 0, len(found))
	for _, m := range found {
		blocks = append(blocks, m[1])
	}
	return blocks
}

// Every link of the page leaves it: one that is relative to the file leads
// nowhere on Docker Hub. Those into this repository name files of main that
// are there.
func TestDockerHubOverview_LinksLeadSomewhere(t *testing.T) {
	overview := readRepoFile(t, dockerHubOverview)
	// Links that the pattern below would not see.
	for what, pattern := range map[string]string{
		"an HTML link or image":       `<(a|img)\s`,
		"a reference-style link":      `(?m)^\[[^\]]+\]:`,
		"a link with an empty target": `\]\(\s*\)`,
	} {
		if found := regexp.MustCompile(pattern).FindString(overview); found != "" {
			t.Errorf("%s has %s (%q): write links as [text](https://...)", dockerHubOverview, what, found)
		}
	}
	links := regexp.MustCompile(`\]\(([^)]*)\)`).FindAllStringSubmatch(overview, -1)
	if len(links) < 8 {
		t.Fatalf("found only %d links in %s", len(links), dockerHubOverview)
	}
	inTheTree := 0
	for _, link := range links {
		target := link[1]
		if !strings.HasPrefix(target, "https://") {
			t.Errorf("the link %q is not a full address: Docker Hub cannot follow it", target)
			continue
		}
		path, inRepository := strings.CutPrefix(target, gitHubRepository)
		if !inRepository || path == "" || path == "/releases" {
			continue
		}
		file, onMain := strings.CutPrefix(path, "/blob/main/")
		if !onMain {
			t.Errorf("the link %q is into the repository, and not to a file of main", target)
			continue
		}
		inTheTree++
		file, _, _ = strings.Cut(file, "#")
		if _, err := os.Stat(filepath.Join(repoRoot, file)); err != nil {
			t.Errorf("the page links to %s, which does not exist", file)
		}
	}
	if inTheTree < 5 {
		t.Errorf("only %d links of the page lead to the documentation of the repository", inTheTree)
	}
}

// What the page shows a reader to run is what the README shows, which other
// tests hold to the chart and to the API.
func TestDockerHubOverview_RepeatsTheReadme(t *testing.T) {
	overview := readRepoFile(t, dockerHubOverview)
	readme := readRepoFile(t, "README.md")
	if len(overview) > 25000 {
		t.Errorf("%s is %d bytes, and Docker Hub takes 25000", dockerHubOverview, len(overview))
	}

	// The commands: those of the README, version and all (`make
	// release-prepare` writes both), and the one that applies the manifest
	// of the latest release.
	const manifest = "kubectl apply -f " + gitHubRepository + "/releases/latest/download/install.yaml"
	inReadme := fencedBlocks(readme, "bash")
	commands := fencedBlocks(overview, "bash")
	if len(commands) != 4 {
		t.Errorf("the page has %d command blocks, want the install, the manifest, the Secret and the look",
			len(commands))
	}
	installs := 0
	for _, command := range commands {
		if command == manifest {
			continue
		}
		if !slices.Contains(inReadme, command) {
			t.Errorf("this command of the page is not one of README.md:\n%s", command)
		}
		if strings.HasPrefix(command, "helm install pgpilot-operator oci://registry-1.docker.io/"+
			dockerHubRepository+" ") {
			installs++
		}
	}
	if installs != 1 || !slices.Contains(commands, manifest) {
		t.Errorf("the page does not install the chart of %s once, and the manifest once", dockerHubRepository)
	}
	script := readRepoFile(t, "hack/release.sh")
	if !strings.Contains(script, " "+dockerHubOverview+")\n") ||
		strings.Count(script, `"${INSTALL_DOCS[@]}"`) < 3 {
		t.Errorf("hack/release.sh does not write and check the chart version of %s", dockerHubOverview)
	}

	// The monitor: the one of the README, without the annotations for a
	// scraper.
	monitors := fencedBlocks(overview, "yaml")
	if len(monitors) != 1 {
		t.Fatalf("the page shows %d YAML examples, want the one monitor", len(monitors))
	}
	examples := fencedBlocks(readme, "yaml")
	if len(examples) != 1 || !strings.HasPrefix(examples[0], monitors[0]+"\n  podMetadata:\n") {
		t.Errorf("the monitor of the page is not the one of README.md up to its podMetadata:\n%s", monitors[0])
	}

	// What it says in words is said, and held, elsewhere.
	const releasing = "docs/releasing.md"
	for said, held := range map[string]struct{ file, text string }{
		"`linux/amd64` and `linux/arm64`": {releasing, "for `linux/amd64` and `linux/arm64`"},
		"`vX.Y.Z`, the release":           {releasing, "`vX.Y.Z`, the git tag"},
		"`X.Y.Z` without a `v`":           {releasing, "plain semver without a `v`"},
		"which holds the CRDs, the roles and the\noperator": {
			releasing, "`install.yaml`, the manifests of the kustomize install",
		},
		"Kubernetes 1.28 or newer.": {"README.md", "- Kubernetes >= 1.28\n"},
		"from version 14":           {"README.md", "version 14 or newer"},
		"port 9187 of the Service\n`pgpilot-my-db`,": {
			"api/v1/pgpilotmonitor_types.go", "+kubebuilder:default=9187",
		},
		"image under\n`/licenses`": {"README.md", "in the operator image under `/licenses`"},
		"Name a version: `latest` is not a release.": {
			"Makefile", "IMG ?= " + dockerHubRepository + ":latest\n",
		},
	} {
		if !strings.Contains(overview, said) {
			t.Errorf("the page no longer says %q", said)
		}
		if !strings.Contains(readRepoFile(t, held.file), held.text) {
			t.Errorf("the page says %q, and %s no longer has %q", said, held.file, held.text)
		}
	}
}

// hubStub is a curl that answers as Docker Hub would, and writes down what
// it was called with and what it was sent.
const hubStub = `#!/usr/bin/env bash
out="" url="" config=""
printf '%s\n' "$*" >> "$STUB_DIR/curl.args"
[ -z "${STUB_CURL_EXIT:-}" ] || exit "$STUB_CURL_EXIT"
while [ $# -gt 0 ]; do
  case "$1" in
    --output) out="$2"; shift ;;
    --config) config="$(cat "$2")"; shift ;;
    http*) url="$1" ;;
  esac
  shift
done
body="$(cat)"
login='{"access_token":"the-bearer-token"}'
[ -z "${STUB_LOGIN_BODY+set}" ] || login="$STUB_LOGIN_BODY"
case "$url" in
  */v2/auth/token)
    printf '%s' "$body" > "$STUB_DIR/login.json"
    printf '%s' "$login" > "$out"
    printf '%s' "${STUB_LOGIN_STATUS:-200}" ;;
  */v2/repositories/*)
    printf '%s' "$body" > "$STUB_DIR/patch.json"
    printf '%s' "$config" > "$STUB_DIR/patch.config"
    printf '{"detail":"said by the stub"}' > "$out"
    printf '%s' "${STUB_PATCH_STATUS:-200}" ;;
  *) echo "unexpected request to $url" >&2; exit 2 ;;
esac
`

// jqStub is jq, with its arguments written down first. STUB_JQ_NO_RAWFILE
// makes it the jq of before 1.6, which does not know --rawfile.
const jqStub = `#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STUB_DIR/jq.args"
if [ -n "${STUB_JQ_NO_RAWFILE:-}" ]; then
  for arg in "$@"; do
    [ "$arg" != --rawfile ] || { echo "jq: Unknown arguments" >&2; exit 2; }
  done
fi
exec "$REAL_JQ" "$@"
`

// The credentials of the tests, and the token the stub hands out for them.
var (
	hubCredentials = map[string]string{"DOCKERHUB_USERNAME": "the-user", "DOCKERHUB_TOKEN": "the-secret-token"}
	hubSecrets     = []string{"the-user", "the-secret-token", "the-bearer-token"}
)

// hubRun runs the script in a copy of what it needs, against the stubs, with
// the credentials of the tests unless env says otherwise. Whatever the run
// does, no secret may be in its output, in an argument of a command it
// started, or in a file it left.
func hubRun(t *testing.T, env map[string]string, edit func(dir string)) (out, stub string, err error) {
	t.Helper()
	realJQ, lookErr := exec.LookPath("jq")
	if lookErr != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("jq is required in CI but was not found: %v", lookErr)
		}
		t.Skip("jq not found in PATH")
	}
	dir, tmp := t.TempDir(), t.TempDir()
	stub = t.TempDir()
	for _, file := range []string{dockerHubScript, dockerHubOverview} {
		if mkErr := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o755); mkErr != nil {
			t.Fatal(mkErr)
		}
		copyFile(t, filepath.Join(repoRoot, file), filepath.Join(dir, file))
	}
	if edit != nil {
		edit(dir)
	}
	for name, body := range map[string]string{"curl": hubStub, "jq": jqStub} {
		if wErr := os.WriteFile(filepath.Join(stub, name), []byte(body), 0o755); wErr != nil {
			t.Fatal(wErr)
		}
	}
	cmd := exec.Command("bash", filepath.Join(dir, dockerHubScript))
	cmd.Env = []string{
		"PATH=" + stub + string(os.PathListSeparator) + os.Getenv("PATH"),
		"STUB_DIR=" + stub, "REAL_JQ=" + realJQ, "TMPDIR=" + tmp,
	}
	merged := maps.Clone(hubCredentials)
	maps.Copy(merged, env)
	for key, value := range merged {
		if value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	raw, err := cmd.CombinedOutput()
	out = string(raw)

	seen := out + stubFile(stub, "curl.args") + stubFile(stub, "jq.args")
	for _, secret := range hubSecrets {
		if strings.Contains(seen, secret) {
			t.Errorf("%q is in the output of the script, or in the arguments of curl or jq:\n%s", secret, seen)
		}
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("the script left %d files in its temporary directory, the first %s", len(left), left[0].Name())
	}
	return out, stub, err
}

func stubFile(stub, name string) string {
	data, err := os.ReadFile(filepath.Join(stub, name))
	if err != nil {
		return ""
	}
	return string(data)
}

func TestDockerHubDescription_WritesTheOverviewAndKeepsTheTokenOutOfSight(t *testing.T) {
	out, stub, err := hubRun(t, nil, nil)
	if err != nil {
		t.Fatalf("the script failed: %v\n%s", err, out)
	}

	var login map[string]string
	if jsonErr := json.Unmarshal([]byte(stubFile(stub, "login.json")), &login); jsonErr != nil ||
		login["identifier"] != "the-user" || login["secret"] != "the-secret-token" || len(login) != 2 {
		t.Errorf("the login sent %q (%v)", stubFile(stub, "login.json"), jsonErr)
	}
	var patch map[string]string
	if jsonErr := json.Unmarshal([]byte(stubFile(stub, "patch.json")), &patch); jsonErr != nil {
		t.Fatalf("the update sent %q: %v", stubFile(stub, "patch.json"), jsonErr)
	}
	if patch["full_description"] != readRepoFile(t, dockerHubOverview) {
		t.Errorf("the overview that was sent is not %s", dockerHubOverview)
	}
	short := patch["description"]
	if short == "" || len(short) > 100 || len(patch) != 2 {
		t.Errorf("the short description is %q (%d bytes, Docker Hub takes 100); fields sent: %d",
			short, len(short), len(patch))
	}
	// The page opens with what the listing shows.
	plain := strings.ReplaceAll(readRepoFile(t, dockerHubOverview),
		"[pgwatch](https://github.com/cybertec-postgresql/pgwatch)", "pgwatch")
	if !strings.Contains(plain, "\n\n"+short+".\n") {
		t.Errorf("%s does not open with the short description, %q", dockerHubOverview, short)
	}
	if got := stubFile(stub, "patch.config"); got != `header = "Authorization: Bearer the-bearer-token"` {
		t.Errorf("the update was authorized with %q", got)
	}

	// The two requests, with nothing in their arguments but what is here:
	// the body comes on standard input, the token through a descriptor.
	const common = "--silent --show-error --retry 3 --retry-delay 5 --max-time 60 --output <file> " +
		"--write-out %{http_code} "
	want := []string{
		common + "--request POST --header Content-Type: application/json --data-binary @- " +
			"https://hub.docker.com/v2/auth/token",
		common + "--request PATCH --header Content-Type: application/json --config <fd> --data-binary @- " +
			"https://hub.docker.com/v2/repositories/" + dockerHubRepository,
	}
	args := regexp.MustCompile(`--output \S+`).ReplaceAllString(stubFile(stub, "curl.args"), "--output <file>")
	args = regexp.MustCompile(`--config /\S+`).ReplaceAllString(args, "--config <fd>")
	if got := strings.Split(strings.TrimSpace(args), "\n"); !slices.Equal(got, want) {
		t.Errorf("curl was called with\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(out, dockerHubRepository+" now shows "+dockerHubOverview) {
		t.Errorf("the script does not say what it did:\n%s", out)
	}

	// A trace of the script would print the password, whoever asks for it.
	script := readRepoFile(t, dockerHubScript)
	if !strings.Contains(script, "\nset +x\nset -euo pipefail\numask 077\n") || strings.Contains(script, "set -x") {
		t.Error("the script no longer turns tracing off, stops at the first failure and keeps its files to itself")
	}
}

func TestDockerHubDescription_SaysWhatIsInTheWay(t *testing.T) {
	overwrite := func(content string) func(dir string) {
		return func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, dockerHubOverview), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tc := range map[string]struct {
		env      map[string]string
		edit     func(dir string)
		want     string
		requests int
	}{
		"no credentials": {
			env:  map[string]string{"DOCKERHUB_USERNAME": "", "DOCKERHUB_TOKEN": ""},
			want: "DOCKERHUB_USERNAME and DOCKERHUB_TOKEN are not set",
		},
		"no token": {env: map[string]string{"DOCKERHUB_TOKEN": ""}, want: "are not set"},
		"an overview that is too long": {
			edit: overwrite(strings.Repeat("x", 25001)), want: "bytes, and Docker Hub takes 25000",
		},
		"an empty overview": {edit: overwrite(""), want: "is missing or empty"},
		"no overview": {
			want: "is missing or empty",
			edit: func(dir string) { _ = os.Remove(filepath.Join(dir, dockerHubOverview)) },
		},
		// It would build no request, and curl would send an empty one.
		"a jq that cannot read the overview": {
			env: map[string]string{"STUB_JQ_NO_RAWFILE": "yes"}, want: "jq 1.6 or newer is needed",
		},
		"a Docker Hub that cannot be reached": {
			env: map[string]string{"STUB_CURL_EXIT": "6"}, want: "Docker Hub could not be reached", requests: 1,
		},
		"a login that is refused": {
			env: map[string]string{"STUB_LOGIN_STATUS": "401"}, want: "refused the login (HTTP 401)", requests: 1,
		},
		"a login without a token": {
			env: map[string]string{"STUB_LOGIN_BODY": "{}"}, want: "answered the login without a token", requests: 1,
		},
		"a login answered by something else": {
			env:  map[string]string{"STUB_LOGIN_BODY": "<html>a portal</html>"},
			want: "answered the login with something that is not JSON", requests: 1,
		},
		// It would be written into a line of configuration for curl.
		"a token that is no token": {
			env:  map[string]string{"STUB_LOGIN_BODY": `{"access_token":"x\"\nwrite-out = \"y"}`},
			want: "a token of an unexpected form", requests: 1,
		},
		// What a token with Read & Write gets: enough to push, not enough
		// for this.
		"a token that may not change the repository": {
			env:  map[string]string{"STUB_PATCH_STATUS": "403"},
			want: "needs the scope Read, Write & Delete", requests: 2,
		},
		"a token that is not accepted": {
			env:  map[string]string{"STUB_PATCH_STATUS": "401"},
			want: "needs the scope Read, Write & Delete", requests: 2,
		},
		"another answer": {
			env:  map[string]string{"STUB_PATCH_STATUS": "500"},
			want: `answered HTTP 500: {"detail":"said by the stub"}`, requests: 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, stub, err := hubRun(t, tc.env, tc.edit)
			if err == nil || !strings.Contains(out, "dockerhub-description: ") || !strings.Contains(out, tc.want) {
				t.Errorf("got %v:\n%s\nwant a failure of the script that says %q", err, out, tc.want)
			}
			if strings.Contains(out, "now shows") {
				t.Errorf("the script reports success:\n%s", out)
			}
			if got := strings.Count(stubFile(stub, "curl.args"), "\n"); got != tc.requests {
				t.Errorf("%d requests were sent, want %d:\n%s", got, tc.requests, stubFile(stub, "curl.args"))
			}
		})
	}
}

// The page is for the last release. A pre-release is published like any
// release, and must not put its chart version into the install command that
// everyone who finds the repository copies.
func TestDockerHubDescription_APreReleaseLeavesThePageAlone(t *testing.T) {
	out, stub, err := hubRun(t, nil, func(dir string) {
		file := filepath.Join(dir, dockerHubOverview)
		text, readErr := os.ReadFile(file)
		if readErr != nil {
			t.Fatal(readErr)
		}
		changed := regexp.MustCompile(`--version \S+`).ReplaceAllString(string(text), "--version 9.9.0-rc.1")
		if changed == string(text) {
			t.Fatalf("%s has no install command with a version", dockerHubOverview)
		}
		if writeErr := os.WriteFile(file, []byte(changed), 0o644); writeErr != nil {
			t.Fatal(writeErr)
		}
	})
	if err != nil ||
		!strings.Contains(out, "installs a pre-release; the page of "+dockerHubRepository+" keeps the last release") {
		t.Errorf("got %v:\n%s", err, out)
	}
	if sent := stubFile(stub, "curl.args"); sent != "" {
		t.Errorf("Docker Hub was called for a pre-release:\n%s", sent)
	}
}

// descriptionStep returns the one step of a workflow job that runs the make
// target, and the place it has among the steps.
func descriptionStep(t *testing.T, file, job string) (step map[string]any, at, steps int) {
	t.Helper()
	jobs, _ := parseRepoYAML(t, file)["jobs"].(map[string]any)
	theJob, _ := jobs[job].(map[string]any)
	all, _ := theJob["steps"].([]any)
	at = -1
	for i, s := range all {
		candidate, _ := s.(map[string]any)
		if run, _ := candidate["run"].(string); strings.TrimSpace(run) == "make dockerhub-description" {
			if step != nil {
				t.Fatalf("%s: the job %s writes the description twice", file, job)
			}
			step, at = candidate, i
		}
	}
	if step == nil {
		t.Fatalf("%s: no step of the job %s runs `make dockerhub-description` and nothing else", file, job)
	}
	return step, at, len(all)
}

// expectStartedByHandOnly holds the workflow for a change of the page in
// between: started by hand and by nothing else, one job with the rights and
// the limits of the checks, on the ref it was started for.
func expectStartedByHandOnly(t *testing.T, byHand string) {
	t.Helper()
	doc := parseRepoYAML(t, byHand)
	on, ok := doc["on"].(map[string]any)
	if !ok {
		on, _ = doc["true"].(map[string]any) // YAML 1.1 reads the key `on` as true
	}
	if _, started := on["workflow_dispatch"]; !started || len(on) != 1 {
		t.Errorf("%s is started by %v, want by hand only", byHand, on)
	}
	if perms, _ := doc["permissions"].(map[string]any); len(perms) != 1 || perms["contents"] != "read" {
		t.Errorf("%s: permissions = %v, want exactly {contents: read}", byHand, doc["permissions"])
	}
	if conc, _ := doc["concurrency"].(map[string]any); conc["group"] == nil || conc["cancel-in-progress"] != false {
		t.Errorf("%s: concurrency = %v, want a group that is not cut off", byHand, doc["concurrency"])
	}
	jobs, _ := doc["jobs"].(map[string]any)
	if len(jobs) != 1 {
		t.Fatalf("%s has %d jobs", byHand, len(jobs))
	}
	for name, j := range jobs {
		job, _ := j.(map[string]any)
		if minutes, isNumber := job["timeout-minutes"].(float64); !isNumber || minutes <= 0 || minutes > 15 {
			t.Errorf("job %s: timeout-minutes = %v", name, job["timeout-minutes"])
		}
		if job["permissions"] != nil {
			t.Errorf("job %s overrides the workflow permissions", name)
		}
		if strings.TrimSpace(jobScripts(job)) != "make dockerhub-description" {
			t.Errorf("job %s runs:\n%s", name, jobScripts(job))
		}
		all, _ := job["steps"].([]any)
		for _, s := range all {
			if step, _ := s.(map[string]any); step["uses"] != nil && step["with"] != nil {
				t.Errorf("job %s: the step %v is given %v: the workflow writes the file of the ref it is started on",
					name, step["uses"], step["with"])
			}
		}
	}
}

// The description is written where the image and the chart are pushed, by
// the same make target wherever it is written from.
func TestDockerHubDescription_IsWrittenByTheReleaseAndOnRequest(t *testing.T) {
	const (
		release = ".github/workflows/release.yml"
		byHand  = ".github/workflows/" + descriptionWorkflow
	)
	makefile := readRepoFile(t, "Makefile")
	if !regexp.MustCompile(`(?m)^dockerhub-description:[^\n]*\n\t@hack/dockerhub-description\.sh$`).
		MatchString(makefile) {
		t.Error("the Makefile has no target dockerhub-description that runs the script")
	}
	account, _, _ := strings.Cut(dockerHubRepository, "/")
	if !strings.Contains(readRepoFile(t, dockerHubScript), `REPOSITORY="${IMAGE_REPOSITORY:-`+dockerHubRepository+`}"`) ||
		!strings.Contains(readRepoFile(t, release), "IMAGE_REPOSITORY: "+dockerHubRepository+"\n") ||
		!strings.Contains(makefile, "CHART_REGISTRY ?= oci://registry-1.docker.io/"+account+"\n") {
		t.Errorf("the script, the release workflow and the Makefile no longer agree on the repository %s",
			dockerHubRepository)
	}

	// Both hand the script the two secrets through its environment, and
	// nothing else; neither lets a failure pass.
	secrets := map[string]any{
		"DOCKERHUB_USERNAME": "${{ secrets.DOCKERHUB_USERNAME }}",
		"DOCKERHUB_TOKEN":    "${{ secrets.DOCKERHUB_TOKEN }}",
	}
	inRelease, at, steps := descriptionStep(t, release, "publish")
	onRequest, _, _ := descriptionStep(t, byHand, "update")
	for file, step := range map[string]map[string]any{release: inRelease, byHand: onRequest} {
		if !reflect.DeepEqual(step["env"], secrets) {
			t.Errorf("%s: the step has the environment %v, want the two secrets", file, step["env"])
		}
		if step["if"] != nil || step["continue-on-error"] != nil {
			t.Errorf("%s: the step has a condition, or goes on after a failure", file)
		}
	}
	// The release: after everything else is published, before the logout.
	releaseJobs, _ := parseRepoYAML(t, release)["jobs"].(map[string]any)
	publishJob, _ := releaseJobs["publish"].(map[string]any)
	publish := jobScripts(publishJob)
	if create := strings.Index(publish, "gh release create"); create < 0 ||
		strings.Index(publish, "make dockerhub-description") < create || at != steps-2 {
		t.Error("the release does not write the description after the GitHub release, as its last step but the logout")
	}

	expectStartedByHandOnly(t, byHand)

	// And docs/releasing.md says which token that takes, and what to do
	// when the step is all that failed.
	releasing := readRepoFile(t, "docs/releasing.md")
	for _, said := range []string{
		"Read, Write & Delete", "`make dockerhub-description`", "(dockerhub.md)", descriptionWorkflow,
		"do not start the run again", "A pre-release leaves the page as it is",
	} {
		if !strings.Contains(oneLine(releasing), said) {
			t.Errorf("docs/releasing.md does not say %q", said)
		}
	}
	// By hand, in the order of the workflow.
	create := strings.Index(releasing, "\ngh release create ")
	if update := strings.Index(releasing, "make dockerhub-description    #"); create < 0 || update < create {
		t.Error("docs/releasing.md does not write the description after the release, when it is done by hand")
	}
}
