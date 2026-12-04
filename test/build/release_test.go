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
	"regexp"
	"strings"
	"testing"
)

// A release is a tag on a commit whose files carry the version of that tag.
// hack/release.sh writes the version into the files and checks it; the tests
// run the real script on a copy of the real files, so that a file the script
// does not know of, or a document whose install command it cannot find,
// shows here and not on the day of a release.

// releaseFiles are the files the version of a release is in, and what
// release-check compares.
var releaseFiles = []string{
	"hack/release.sh",
	"charts/pgpilot-operator/Chart.yaml",
	"config/manager/kustomization.yaml",
	"CHANGELOG.md",
	"README.md",
	"docs/quickstart.md",
	"docs/dockerhub.md",
	"go.mod",
}

// installGuides are the documents with an install command, whose chart
// version `make release-prepare` writes.
var installGuides = []string{"README.md", "docs/quickstart.md", "docs/dockerhub.md"}

// releaseTree copies what the script works on into a directory of its own.
func releaseTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, file := range releaseFiles {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o755); err != nil {
			t.Fatal(err)
		}
		copyFile(t, filepath.Join(repoRoot, file), filepath.Join(dir, file))
	}
	for _, crds := range []string{"config/crd/bases", "charts/pgpilot-operator/files/crds"} {
		copyDir(t, filepath.Join(repoRoot, crds), filepath.Join(dir, crds))
	}
	return dir
}

func release(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("bash", append([]string{filepath.Join(dir, "hack", "release.sh")}, args...)...).
		CombinedOutput()
	return string(out), err
}

func readIn(t *testing.T, dir, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeIn(t *testing.T, dir, file, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// withChanges makes sure that the copy has something to release: whatever
// the tree is at, a release is made of what is under "Unreleased".
func withChanges(t *testing.T, dir string) {
	t.Helper()
	changelog := readIn(t, dir, "CHANGELOG.md")
	switch {
	case !strings.Contains(changelog, "\n## Unreleased\n"):
		changelog = strings.Replace(changelog, "\n## v", "\n## Unreleased\n\n- A change.\n\n## v", 1)
	case strings.TrimSpace(between(t, changelog, "\n## Unreleased\n", "\n## v")) == "## Unreleased":
		changelog = strings.Replace(changelog, "\n## Unreleased\n", "\n## Unreleased\n\n- A change.\n", 1)
	}
	writeIn(t, dir, "CHANGELOG.md", changelog)
}

// earlierReleaseOfTheChart is a section of the changelog that gave the chart
// version of the tests to another release.
const earlierReleaseOfTheChart = "\n## v0.0.1\n\nOperator image `v0.0.1`, Helm chart `9.9.0`.\n"

// snapshot returns the content of every file of the tree, to see whether a
// refused command changed anything.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	for _, file := range releaseFiles[1:] {
		all.WriteString(file + "\n" + readIn(t, dir, file))
	}
	return all.String()
}

// What `make release-prepare` leaves behind is a tree that is the release:
// every place the version is written says the same, and the checks of the
// release workflow pass on it.
func TestReleasePrepare_WritesTheVersionEverywhere(t *testing.T) {
	dir := releaseTree(t)
	withChanges(t, dir)
	unreleased := between(t, readIn(t, dir, "CHANGELOG.md"), "\n## Unreleased\n", "\n## v")

	out, err := release(t, dir, "prepare", "v9.8.7", "9.9.0")
	if err != nil {
		t.Fatalf("prepare failed: %v\n%s", err, out)
	}

	chart := readIn(t, dir, "charts/pgpilot-operator/Chart.yaml")
	if !strings.Contains(chart, "\nversion: 9.9.0\n") || !strings.Contains(chart, "\nappVersion: \"v9.8.7\"\n") {
		t.Errorf("Chart.yaml:\n%s", chart)
	}
	if got := readIn(t, dir, "config/manager/kustomization.yaml"); !strings.Contains(got, "  newTag: v9.8.7\n") ||
		!strings.Contains(got, "  newName: jamalshahverdiev/pgpilot-operator\n") {
		t.Errorf("kustomization.yaml:\n%s", got)
	}
	for _, doc := range installGuides {
		text := readIn(t, dir, doc)
		versions := regexp.MustCompile(`--version (\S+)`).FindAllStringSubmatch(text, -1)
		if len(versions) == 0 {
			t.Errorf("%s has no install command with a version", doc)
		}
		for _, version := range versions {
			if version[1] != "9.9.0" {
				t.Errorf("%s still installs chart %s", doc, version[1])
			}
		}
	}

	changelog := readIn(t, dir, "CHANGELOG.md")
	// The section keeps its content, under the heading of the release and
	// the line that says what the release consists of. "Unreleased" stays
	// above it, empty, for the changes that come next.
	want := "\n## Unreleased\n\n## v9.8.7\n\nOperator image `v9.8.7`, Helm chart `9.9.0`.\n" +
		strings.TrimPrefix(unreleased, "\n## Unreleased\n")
	if !strings.Contains(changelog, want) {
		t.Errorf("the section of the release is not the Unreleased section under a new heading; CHANGELOG.md begins:\n%s",
			changelog[:min(len(changelog), 600)])
	}
	if first := regexp.MustCompile(`(?m)^## v\S+`).FindString(changelog); first != "## v9.8.7" {
		t.Errorf("the newest release in CHANGELOG.md is %q", first)
	}

	// The tree is the release, and no other.
	if out, err := release(t, dir, "check", "v9.8.7"); err != nil {
		t.Errorf("the prepared tree does not pass the check of its own release: %v\n%s", err, out)
	}
	if out, err := release(t, dir, "check", "v9.8.8"); err == nil {
		t.Errorf("the tree prepared for v9.8.7 passes as v9.8.8:\n%s", out)
	}

	// The notes of the release are its section, and end where the next
	// release begins.
	notes, err := release(t, dir, "notes", "v9.8.7")
	if err != nil {
		t.Fatalf("notes: %v\n%s", err, notes)
	}
	// Its links into the tree are written out for the release page.
	wantNotes := linkIntoTheTree.ReplaceAllString(strings.TrimSpace(strings.TrimPrefix(unreleased, "\n## Unreleased\n")),
		"](https://github.com/jamalshahverdiev/pgpilot-operator/blob/v9.8.7/$1)")
	if !strings.Contains(notes, "Operator image `v9.8.7`, Helm chart `9.9.0`.") || !strings.Contains(notes, wantNotes) {
		t.Errorf("the notes are not the section of the release:\n%s", notes[:min(len(notes), 400)])
	}
	if strings.Contains(notes, "\n## ") {
		t.Errorf("the notes run into the next release")
	}

	// Prepared twice, there is nothing to release the second time.
	before := snapshot(t, dir)
	out, err = release(t, dir, "prepare", "v9.8.8", "9.9.1")
	if err == nil || !strings.Contains(out, "nothing to release") {
		t.Errorf("a second prepare with nothing new: %v\n%s", err, out)
	}
	if snapshot(t, dir) != before {
		t.Error("the refused second prepare changed files")
	}
	// With a change under "Unreleased" the next release is prepared on top.
	withChanges(t, dir)
	if out, err := release(t, dir, "prepare", "v9.8.8", "9.9.1"); err != nil {
		t.Fatalf("the release after it: %v\n%s", err, out)
	}
	changelog = readIn(t, dir, "CHANGELOG.md")
	if !strings.Contains(changelog, "\n## Unreleased\n\n## v9.8.8\n\nOperator image `v9.8.8`, Helm chart `9.9.1`.\n\n"+
		"- A change.\n\n## v9.8.7\n") {
		t.Errorf("the second release is not on top of the first; CHANGELOG.md begins:\n%s",
			changelog[:min(len(changelog), 600)])
	}
	if notes, err := release(t, dir, "notes", "v9.8.8"); err != nil || strings.Contains(notes, "v9.8.7") {
		t.Errorf("the notes of the second release: %v\n%s", err, notes)
	}
}

// A version is given out once and in order: the registry takes a push under
// a version that is there already, and replaces what users have installed.
func TestReleasePrepare_OnlyGoesForward(t *testing.T) {
	// Versions no release of the repository has: the copy has the changelog
	// of the tree.
	for _, c := range []struct {
		fromTag, fromChart, tag, chart string
		ok                             bool
	}{
		{"v9.0.2", "8.1.2", "v9.1.0", "8.2.0", true},
		{"v9.0.2", "8.1.2", "v9.0.3", "8.1.10", true},
		{"v9.0.2", "8.9.0", "v9.0.3", "8.10.0", true},
		{"v9.0.2", "8.1.2", "v9.1.0", "8.1.2", false},
		{"v9.0.2", "8.1.2", "v9.1.0", "8.1.1", false},
		{"v9.0.2", "8.1.10", "v9.1.0", "8.1.9", false},
		{"v9.0.2", "8.1.2", "v0.9.9", "8.2.0", false},
		{"v9.0.10", "8.1.2", "v9.0.9", "8.2.0", false},
		// A release candidate comes before its release, and one candidate
		// before the next.
		{"v9.1.0-rc.1", "8.2.0-rc.1", "v9.1.0", "8.2.0", true},
		{"v9.1.0-rc.1", "8.2.0-rc.1", "v9.1.0-rc.2", "8.2.0-rc.2", true},
		{"v9.1.0-rc.2", "8.2.0-rc.2", "v9.1.0-rc.10", "8.2.0-rc.10", true},
		{"v9.0.2", "8.1.2", "v9.1.0-rc.1", "8.2.0-rc.1", true},
		{"v9.1.0", "8.2.0", "v9.1.1", "8.2.0-rc.1", false},
		{"v9.1.0", "8.2.0", "v9.1.0-rc.1", "8.2.1", false},
		{"v9.1.0-rc.2", "8.2.0-rc.2", "v9.1.0", "8.2.0-rc.1", false},
	} {
		dir := releaseTree(t)
		withChanges(t, dir)
		chart := readIn(t, dir, "charts/pgpilot-operator/Chart.yaml")
		chart = regexp.MustCompile(`(?m)^version: .*$`).ReplaceAllString(chart, "version: "+c.fromChart)
		chart = regexp.MustCompile(`(?m)^appVersion: .*$`).ReplaceAllString(chart, `appVersion: "`+c.fromTag+`"`)
		writeIn(t, dir, "charts/pgpilot-operator/Chart.yaml", chart)
		for _, doc := range installGuides {
			guide := regexp.MustCompile(`--version \S+`).ReplaceAllString(readIn(t, dir, doc), "--version "+c.fromChart)
			writeIn(t, dir, doc, guide)
		}
		before := snapshot(t, dir)
		out, err := release(t, dir, "prepare", c.tag, c.chart)
		switch {
		case c.ok && err != nil:
			t.Errorf("from %s / %s to %s / %s: %v\n%s", c.fromTag, c.fromChart, c.tag, c.chart, err, out)
		case !c.ok && (err == nil || !strings.Contains(out, "needs a later version")):
			t.Errorf("from %s / %s to %s / %s is not refused as a step back: %v\n%s",
				c.fromTag, c.fromChart, c.tag, c.chart, err, out)
		case !c.ok && snapshot(t, dir) != before:
			t.Errorf("from %s / %s to %s / %s was refused and changed files", c.fromTag, c.fromChart, c.tag, c.chart)
		}
	}
}

// A version that cannot be released is refused before a file is touched.
func TestReleasePrepare_RefusesWhatCannotBeReleased(t *testing.T) {
	current := regexp.MustCompile(`(?m)^version: (\S+)`).FindStringSubmatch(
		readRepoFile(t, "charts/pgpilot-operator/Chart.yaml"))[1]
	released := regexp.MustCompile(`(?m)^## (v\S+)`).FindStringSubmatch(readRepoFile(t, "CHANGELOG.md"))[1]

	for name, c := range map[string]struct {
		args []string
		want string
		edit func(t *testing.T, dir string)
	}{
		"no version":               {[]string{}, "tag of the form vX.Y.Z", nil},
		"a tag without its v":      {[]string{"9.8.7", "9.9.0"}, "tag of the form vX.Y.Z", nil},
		"a tag of two parts":       {[]string{"v9.8", "9.9.0"}, "tag of the form vX.Y.Z", nil},
		"a chart version with a v": {[]string{"v9.8.7", "v9.9.0"}, "plain semver without a v", nil},
		"no chart version":         {[]string{"v9.8.7"}, "plain semver without a v", nil},
		"chart version = image":    {[]string{"v9.8.7", "9.8.7"}, "share one repository", nil},
		"a chart version in use":   {[]string{"v9.8.7", current}, "needs a later version than that, not " + current, nil},
		"an earlier chart version": {[]string{"v9.8.7", "0.0.9"}, "needs a later version than that, not 0.0.9", nil},
		"an earlier release":       {[]string{"v0.0.1", "9.9.0"}, "needs a later version than that, not v0.0.1", nil},
		"a release that is there":  {[]string{released, "9.9.0"}, "already has a section " + released, nil},
		"nothing under Unreleased": {[]string{"v9.8.7", "9.9.0"}, "nothing to release", func(t *testing.T, dir string) {
			changelog := readIn(t, dir, "CHANGELOG.md")
			section := between(t, changelog, "\n## Unreleased\n", "\n## v")
			writeIn(t, dir, "CHANGELOG.md", strings.Replace(changelog, section, "\n## Unreleased\n\n", 1))
		}},
		"no section Unreleased": {[]string{"v9.8.7", "9.9.0"}, "no section 'Unreleased'", func(t *testing.T, dir string) {
			changelog := readIn(t, dir, "CHANGELOG.md")
			writeIn(t, dir, "CHANGELOG.md", strings.Replace(changelog, "\n## Unreleased\n", "\n## Next\n", 1))
		}},
		"a guide that installs another chart": {[]string{"v9.8.7", "9.9.0"}, "README.md does not install chart",
			func(t *testing.T, dir string) {
				readme := readIn(t, dir, "README.md")
				writeIn(t, dir, "README.md", strings.ReplaceAll(readme, "--version "+current, "--version 0.0.1"))
			}},
		// The second guide is looked at before the first is written.
		"the other guide installs a longer version": {[]string{"v9.8.7", "9.9.0"},
			"docs/quickstart.md does not install chart", func(t *testing.T, dir string) {
				guide := readIn(t, dir, "docs/quickstart.md")
				writeIn(t, dir, "docs/quickstart.md", strings.ReplaceAll(guide, "--version "+current, "--version "+current+"-rc.1"))
			}},
		"a guide that installs two charts": {[]string{"v9.8.7", "9.9.0"}, "docs/quickstart.md does not install chart",
			func(t *testing.T, dir string) {
				writeIn(t, dir, "docs/quickstart.md", readIn(t, dir, "docs/quickstart.md")+"\nhelm upgrade x y --version 0.0.1\n")
			}},
		"a guide without an install command": {[]string{"v9.8.7", "9.9.0"}, "README.md does not install chart",
			func(t *testing.T, dir string) {
				writeIn(t, dir, "README.md", strings.ReplaceAll(readIn(t, dir, "README.md"), "--version ", "--chart-version "))
			}},
		"a chart version the changelog gave out": {[]string{"v9.8.7", "9.9.0"}, "as the chart of an earlier release",
			func(t *testing.T, dir string) {
				writeIn(t, dir, "CHANGELOG.md", readIn(t, dir, "CHANGELOG.md")+earlierReleaseOfTheChart)
			}},
		"a chart version that is not on a line of its own": {[]string{"v9.8.7", "9.9.0"}, "its version cannot be read",
			func(t *testing.T, dir string) {
				chart := readIn(t, dir, "charts/pgpilot-operator/Chart.yaml")
				writeIn(t, dir, "charts/pgpilot-operator/Chart.yaml",
					strings.Replace(chart, "\nversion: "+current+"\n", "\nversion: "+current+" # the chart\n", 1))
			}},
		"two image tags in the kustomization": {[]string{"v9.8.7", "9.9.0"}, "its image tag cannot be written",
			func(t *testing.T, dir string) {
				file := "config/manager/kustomization.yaml"
				writeIn(t, dir, file, readIn(t, dir, file)+"- name: other\n  newTag: v0.0.1\n")
			}},
		"a chart that carries an old CRD": {[]string{"v9.8.7", "9.9.0"}, "is not the generated CRD",
			func(t *testing.T, dir string) {
				file := "charts/pgpilot-operator/files/crds/pgpilot.io_pgpilotmonitors.yaml"
				writeIn(t, dir, file, readIn(t, dir, file)+"# changed\n")
			}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := releaseTree(t)
			withChanges(t, dir)
			if c.edit != nil {
				c.edit(t, dir)
			}
			before := snapshot(t, dir)
			out, err := release(t, dir, append([]string{"prepare"}, c.args...)...)
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("prepare %v: want a refusal with %q, got %v:\n%s", c.args, c.want, err, out)
			}
			if snapshot(t, dir) != before {
				t.Errorf("prepare %v was refused and changed files all the same", c.args)
			}
		})
	}
}

// The release workflow publishes only what passes this check: each place
// the version is written is compared with the tag, one message for each
// that differs.
func TestReleaseCheck_NamesEveryPlaceThatDisagrees(t *testing.T) {
	prepared := func(t *testing.T) string {
		t.Helper()
		dir := releaseTree(t)
		withChanges(t, dir)
		if out, err := release(t, dir, "prepare", "v9.8.7", "9.9.0"); err != nil {
			t.Fatalf("prepare: %v\n%s", err, out)
		}
		return dir
	}
	replace := func(file, old, new string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			text := readIn(t, dir, file)
			if !strings.Contains(text, old) {
				t.Fatalf("%s has no %q", file, old)
			}
			writeIn(t, dir, file, strings.Replace(text, old, new, 1))
		}
	}

	for name, c := range map[string]struct {
		edit func(t *testing.T, dir string)
		want string
	}{
		"the chart is for another image": {
			replace("charts/pgpilot-operator/Chart.yaml", `appVersion: "v9.8.7"`, `appVersion: "v9.8.6"`),
			"has appVersion 'v9.8.6', the tag is v9.8.7",
		},
		"kustomize deploys another image": {
			replace("config/manager/kustomization.yaml", "newTag: v9.8.7", "newTag: v9.8.6"),
			"deploys the image tag 'v9.8.6', the tag is v9.8.7",
		},
		"the changelog has no section": {
			replace("CHANGELOG.md", "\n## v9.8.7\n", "\n## v9.8.6\n"),
			"has no section '## v9.8.7'",
		},
		"the section names another chart": {
			replace("CHANGELOG.md", "Helm chart `9.9.0`", "Helm chart `9.8.0`"),
			"does not name the Helm chart `9.9.0`",
		},
		"changes were added after the release was prepared": {
			replace("CHANGELOG.md", "\n## Unreleased\n", "\n## Unreleased\n\n- One more change.\n"),
			"still has changes under 'Unreleased'",
		},
		"a guide installs another chart": {
			replace("docs/quickstart.md", "--version 9.9.0", "--version 9.8.0"),
			"docs/quickstart.md does not install chart 9.9.0",
		},
		"the other guide installs another chart": {
			replace("README.md", "--version 9.9.0", "--version 9.8.0"),
			"README.md does not install chart 9.9.0",
		},
		"the page on Docker Hub installs another chart": {
			replace("docs/dockerhub.md", "--version 9.9.0", "--version 9.8.0"),
			"docs/dockerhub.md does not install chart 9.9.0",
		},
		// A version that only begins like the one of the chart.
		"a guide installs a release candidate of the chart": {
			replace("README.md", "--version 9.9.0", "--version 9.9.0-rc.1"),
			"README.md does not install chart 9.9.0",
		},
		"a guide installs a longer version": {
			replace("README.md", "--version 9.9.0", "--version 9.9.01"),
			"README.md does not install chart 9.9.0",
		},
		"one command of a guide installs another chart": {
			func(t *testing.T, dir string) {
				writeIn(t, dir, "README.md", readIn(t, dir, "README.md")+"\nhelm upgrade x y --version 9.8.0\n")
			},
			"README.md does not install chart 9.9.0",
		},
		// helm reads a quoted version; the name of the package file is made
		// from the line as it is written.
		"the chart version is not written the way it is read": {
			replace("charts/pgpilot-operator/Chart.yaml", "\nversion: 9.9.0\n", "\nversion: \"9.9.0\"\n"),
			"has no line 'version: X.Y.Z'",
		},
		"the chart version of another release": {
			func(t *testing.T, dir string) {
				writeIn(t, dir, "CHANGELOG.md", readIn(t, dir, "CHANGELOG.md")+earlierReleaseOfTheChart)
			},
			"names the Helm chart `9.9.0` for more than one release",
		},
		"the release is not the newest": {
			replace("CHANGELOG.md", "\n## Unreleased\n",
				"\n## Unreleased\n\n## v9.9.9\n\nOperator image `v9.9.9`, Helm chart `9.9.9`.\n"),
			"v9.8.7 is not the newest release",
		},
		"the chart carries an old CRD": {
			func(t *testing.T, dir string) {
				file := "charts/pgpilot-operator/files/crds/pgpilot.io_pgpilotmonitors.yaml"
				writeIn(t, dir, file, readIn(t, dir, file)+"# changed\n")
			},
			"pgpilot.io_pgpilotmonitors.yaml is not the generated CRD",
		},
		"the chart carries a CRD that is gone": {
			func(t *testing.T, dir string) {
				writeIn(t, dir, "charts/pgpilot-operator/files/crds/pgpilot.io_old.yaml", "kind: CustomResourceDefinition\n")
			},
			"pgpilot.io_old.yaml is a CRD the operator no longer has",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := prepared(t)
			c.edit(t, dir)
			out, err := release(t, dir, "check", "v9.8.7")
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("want the check to fail with %q, got %v:\n%s", c.want, err, out)
			}
			if !strings.Contains(out, "1 problem(s)") {
				t.Errorf("one thing is wrong and the check reports:\n%s", out)
			}
		})
	}

	// Several at once are all named.
	dir := prepared(t)
	replace("charts/pgpilot-operator/Chart.yaml", `appVersion: "v9.8.7"`, `appVersion: "v9.8.6"`)(t, dir)
	replace("config/manager/kustomization.yaml", "newTag: v9.8.7", "newTag: v9.8.6")(t, dir)
	if out, err := release(t, dir, "check", "v9.8.7"); err == nil || !strings.Contains(out, "2 problem(s)") ||
		!strings.Contains(out, "appVersion") || !strings.Contains(out, "newTag") && !strings.Contains(out, "image tag") {
		t.Errorf("two things are wrong and the check reports: %v\n%s", err, out)
	}
}

// The tree as it is committed is either a release or on its way to one: the
// newest versioned section of the changelog is the version of the chart and
// of the kustomize manifests, and what came after it is under "Unreleased".
func TestRelease_TheTreeIsConsistentWithItsChangelog(t *testing.T) {
	changelog := readRepoFile(t, "CHANGELOG.md")
	newest := regexp.MustCompile(`(?m)^## (v\S+)`).FindStringSubmatch(changelog)
	if newest == nil {
		t.Fatal("CHANGELOG.md has no release")
	}
	out, err := release(t, releaseTree(t), "check", newest[1])
	if !strings.Contains(changelog, "\n## Unreleased\n") {
		t.Fatal(`CHANGELOG.md has no section "Unreleased": it stays, empty, when a release is prepared`)
	}
	unreleased := strings.TrimSpace(between(t, changelog, "\n## Unreleased\n", "\n## v")) != "## Unreleased"
	switch {
	case unreleased && (err == nil || !strings.Contains(out, "1 problem(s)") || !strings.Contains(out, "Unreleased")):
		t.Errorf("with changes under Unreleased the only thing between the tree and %s is those changes; "+
			"the check says: %v\n%s",
			newest[1], err, out)
	case !unreleased && err != nil:
		t.Errorf("the tree is not the release %s its changelog begins with: %v\n%s", newest[1], err, out)
	}
}

// docs/releasing.md is the procedure of a release, and docs/upgrading.md what
// a user does with one. Both name things of the repository: the targets, the
// secrets and the places of the version in the one, sections and commands of
// the changelog in the other.
func TestReleaseDocs_DescribeWhatTheRepositoryDoes(t *testing.T) {
	releasing := readRepoFile(t, "docs/releasing.md")
	makefile := readRepoFile(t, "Makefile")
	workflow := readRepoFile(t, ".github/workflows/release.yml")

	targets := regexp.MustCompile(`make ([a-z][a-z0-9-]+)`).FindAllStringSubmatch(releasing, -1)
	if len(targets) < 8 {
		t.Fatalf("docs/releasing.md names only %d make targets", len(targets))
	}
	for _, target := range targets {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(target[1]) + `:`).MatchString(makefile) {
			t.Errorf("docs/releasing.md tells the maintainer to run make %s, and the Makefile has no such target", target[1])
		}
	}
	// The targets the workflow runs are the ones the document says it runs.
	for _, target := range []string{"release-check", "docker-buildx", "helm-push", "build-installer", "release-notes"} {
		if !strings.Contains(workflow, "make "+target) && !strings.Contains(workflow, " "+target+" TAG=") {
			t.Errorf("the release workflow does not run make %s", target)
		}
		if !strings.Contains(releasing, "make "+target) {
			t.Errorf("docs/releasing.md does not mention make %s, which the release workflow runs", target)
		}
	}
	for _, secret := range regexp.MustCompile(`secrets\.([A-Z_]+)`).FindAllStringSubmatch(workflow, -1) {
		if !strings.Contains(releasing, "`"+secret[1]+"`") {
			t.Errorf("docs/releasing.md does not say that the release needs the secret %s", secret[1])
		}
	}
	// Every file hack/release.sh writes the version into is named.
	script := readRepoFile(t, "hack/release.sh")
	for _, file := range []string{
		"charts/pgpilot-operator/Chart.yaml", "config/manager/kustomization.yaml", "README.md", "docs/quickstart.md",
		"docs/dockerhub.md", "CHANGELOG.md",
	} {
		if !strings.Contains(script, file) {
			t.Errorf("hack/release.sh no longer works on %s", file)
		}
		if !strings.Contains(releasing, "`"+file+"`") {
			t.Errorf("docs/releasing.md does not name %s among the places of the version", file)
		}
	}
	repository := regexp.MustCompile(`(?m)^  IMAGE_REPOSITORY: (\S+)$`).FindStringSubmatch(workflow)
	if repository == nil || !strings.Contains(releasing, "`"+repository[1]+"`") {
		t.Errorf("docs/releasing.md does not name the repository the release pushes to (%v)", repository)
	}

	upgrading := readRepoFile(t, "docs/upgrading.md")
	changelog := readRepoFile(t, "CHANGELOG.md")
	// The sections of the changelog it sends the reader to.
	sections := regexp.MustCompile(`(?:under|section|Changelog:) "([^"]+)"`).FindAllStringSubmatch(upgrading, -1)
	if len(sections) < 4 {
		t.Fatalf("docs/upgrading.md names only %d sections of the changelog", len(sections))
	}
	for _, section := range sections {
		if section[1] == "Upgrade notes" {
			continue
		}
		if !strings.Contains(changelog, "\n### "+section[1]+"\n") {
			t.Errorf("docs/upgrading.md sends the reader to the section %q, which CHANGELOG.md does not have", section[1])
		}
	}
	// The commands it repeats are the ones of the changelog, to the letter.
	for _, command := range []string{
		"kubectl annotate pgpilotmonitor <name> -n <namespace> pgpilot.io/keep-image-tag=true",
		`awk 'length($2) > 55 || $2 ~ /\./'`,
		`-o jsonpath='{range .items[?(@.metadata.finalizers)]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}'`,
		"-o custom-columns='NAMESPACE:.metadata.namespace,NAME:.metadata.name," +
			"REPOSITORY:.spec.image.repository,TAG:.spec.image.tag'",
		"kubectl get pgpilotmonitors,pgpilotmetriclibraries -A -o json | jq -r '",
	} {
		if !strings.Contains(upgrading, command) || !strings.Contains(changelog, command) {
			t.Errorf("docs/upgrading.md and CHANGELOG.md no longer share the command %s", command)
		}
	}
	// What it says of the pgwatch release and of the names is what the code has.
	version := strings.TrimSpace(readRepoFile(t, "internal/builder/pgwatchdata/VERSION"))
	if !strings.Contains(upgrading, "cybertecpostgresql/pgwatch:"+version) {
		t.Errorf("docs/upgrading.md does not name the collector image of this release, pgwatch %s", version)
	}
	for said, in := range map[string]string{
		"pgpilot.io/finalizer":               "internal/controller/finalizer_release.go",
		"pgpilot.io/keep-image-tag":          "internal/controller/image_migration.go",
		"55 characters":                      "internal/builder/labels.go",
		"collector.allowedImageRepositories": "charts/pgpilot-operator/values.yaml",
	} {
		probe := said
		if said == "55 characters" {
			// 63, the longest name of a Service, less "pgpilot-".
			probe = `validation.DNS1035LabelMaxLength - len(ResourceName(""))`
		}
		if said == "collector.allowedImageRepositories" {
			probe = "allowedImageRepositories"
		}
		if !strings.Contains(upgrading, said) || !strings.Contains(readRepoFile(t, in), probe) {
			t.Errorf("docs/upgrading.md says %q, and %s no longer has it", said, in)
		}
	}
	checkUpgradeCommands(t, upgrading)
	checkReleaseProcedure(t, releasing, workflow)
	// The guides are found from where a reader starts.
	for file, link := range map[string]string{"README.md": "docs/upgrading.md", "docs/releasing.md": "upgrading.md"} {
		if !strings.Contains(readRepoFile(t, file), link) {
			t.Errorf("%s does not link to %s", file, link)
		}
	}
}

// checkUpgradeCommands compares the commands of the upgrade guide with what
// they work on: the release the install guide creates, the labels the
// operator puts on what it generates, and the messages a reader is told to
// look for.
func checkUpgradeCommands(t *testing.T, upgrading string) {
	t.Helper()
	// Every helm command is about the release, the chart and the namespace
	// of the install guide.
	install := regexp.MustCompile(`helm install (\S+) (\S+) \\\n(?:.*\\\n)*?.*--namespace (\S+)`).
		FindStringSubmatch(readRepoFile(t, "docs/quickstart.md"))
	if install == nil {
		t.Fatal("docs/quickstart.md has no helm install command with a namespace")
	}
	upgrades := regexp.MustCompile(`(?m)^helm upgrade .*$`).FindAllString(upgrading, -1)
	if len(upgrades) < 3 {
		t.Errorf("docs/upgrading.md has %d helm upgrade commands, want one for each way the CRDs are looked after",
			len(upgrades))
	}
	for _, upgrade := range upgrades {
		if want := "helm upgrade " + install[1] + " " + install[2] + ` \`; upgrade != want {
			t.Errorf("docs/upgrading.md upgrades with\n%s\nand docs/quickstart.md installed\n%s", upgrade, want)
		}
	}
	namespaces := regexp.MustCompile(`helm [a-z ]+(?:.*\\\n)*?.*--namespace (\S+)`).FindAllStringSubmatch(upgrading, -1)
	if len(namespaces) < len(upgrades) {
		t.Errorf("docs/upgrading.md: %d helm commands name a namespace, of %d upgrades", len(namespaces), len(upgrades))
	}
	for _, namespace := range namespaces {
		if namespace[1] != install[3] {
			t.Errorf("docs/upgrading.md works on the namespace %s, docs/quickstart.md installs into %s",
				namespace[1], install[3])
		}
	}
	// A value that is carried over is taken out in a way that works: with
	// the stored values kept, null removes one.
	for _, upgrade := range regexp.MustCompile("(?s)```bash\\nhelm upgrade .*?```").FindAllString(upgrading, -1) {
		if !strings.Contains(upgrade, "--reset-then-reuse-values --set image.tag=null") {
			t.Errorf("an upgrade command of docs/upgrading.md keeps the image tag of the old release:\n%s", upgrade)
		}
	}
	if strings.Contains(upgrading, "--reuse-values --set") {
		t.Error("docs/upgrading.md sets a value next to --reuse-values, where null does not remove a stored value")
	}

	// Label selectors: the labels of the collectors' objects, and the one of
	// the operator's own Deployment.
	labels := readRepoFile(t, "internal/builder/labels.go")
	manager := readRepoFile(t, "config/manager/manager.yaml")
	selectors := regexp.MustCompile(`-l ([a-z./-]+)=(\S+?)[\x60\s]`).FindAllStringSubmatch(upgrading, -1)
	if len(selectors) < 3 {
		t.Errorf("docs/upgrading.md selects by %d labels, want the collectors, a monitor and the operator", len(selectors))
	}
	for _, selector := range selectors {
		key, value := selector[1], selector[2]
		switch {
		case value == "pgpilot-operator":
			if !strings.Contains(manager, "    "+key+": "+value+"\n") {
				t.Errorf("docs/upgrading.md selects the operator by %s=%s, which config/manager/manager.yaml does not set",
					key, value)
			}
		case strings.HasPrefix(value, "<"):
			if !strings.Contains(labels, `"`+key+`"`) {
				t.Errorf("docs/upgrading.md selects by the label %s, which the operator does not set", key)
			}
		default:
			if !strings.Contains(labels, `"`+key+`"`) || !strings.Contains(labels, `"`+value+`"`) {
				t.Errorf("docs/upgrading.md selects by %s=%s, which the operator does not set", key, value)
			}
		}
	}

	// Names and messages it quotes.
	for said, in := range map[string]string{
		"pgpilot-<monitor>-credentials":                                  "internal/builder/credentials.go",
		"the installed PgpilotMonitor CRD still defaults spec.image.tag": "internal/controller/image_migration.go",
		"--collector-run-as-user=65534":                                  "cmd/main.go",
		`--set healthProbe.bindAddress=""`:                               "charts/pgpilot-operator/templates/_helpers.tpl",
	} {
		source := readRepoFile(t, in)
		probes := []string{said}
		switch said {
		case "pgpilot-<monitor>-credentials":
			probes = []string{`ResourceName(monitorName) + "-credentials"`}
		case "the installed PgpilotMonitor CRD still defaults spec.image.tag":
			probes = []string{"the installed PgpilotMonitor CRD", "still defaults spec.image.tag"}
		case "--collector-run-as-user=65534":
			probes = []string{`"collector-run-as-user"`}
		case `--set healthProbe.bindAddress=""`:
			probes = []string{`--set healthProbe.bindAddress=\"\"`}
		}
		if !strings.Contains(strings.Join(strings.Fields(upgrading), " "), said) {
			t.Errorf("docs/upgrading.md no longer says %q", said)
		}
		for _, probe := range probes {
			if !strings.Contains(source, probe) {
				t.Errorf("docs/upgrading.md says %q, and %s no longer has %s", said, in, probe)
			}
		}
	}
	// The command that tells the CRDs of this release from the ones before
	// looks for a default that only the old ones have.
	const oldDefault = "default: 5.1.0"
	if !strings.Contains(upgrading, "grep -c '"+oldDefault+"'") {
		t.Errorf("docs/upgrading.md no longer tells the CRDs apart by %q", oldDefault)
	}
	if strings.Contains(readRepoFile(t, "config/crd/bases/pgpilot.io_pgpilotmonitors.yaml"), oldDefault) {
		t.Errorf("the PgpilotMonitor CRD of this release has %q: the check of docs/upgrading.md would call it an old one",
			oldDefault)
	}
	const before = "internal/controller/testdata/crds-v1.0.2/pgpilot.io_pgpilotmonitors.yaml"
	if !strings.Contains(readRepoFile(t, before), oldDefault) {
		t.Errorf("the PgpilotMonitor CRD of the release before has no %q: the check of docs/upgrading.md finds nothing",
			oldDefault)
	}
}

// checkReleaseProcedure compares what docs/releasing.md says the workflow
// does, and what it says to do by hand, with the workflow.
func checkReleaseProcedure(t *testing.T, releasing, workflow string) {
	t.Helper()
	// The order of the workflow: everything is built before the first push.
	order := []string{"make release-check", "make build-installer", "make helm-package", "make release-notes",
		"make docker-buildx", "make helm-push"}
	_, steps, found := strings.Cut(releasing, "release.yml).\n")
	steps, _, _ = strings.Cut(steps, "\n5. ")
	if !found {
		t.Fatal("docs/releasing.md no longer has the step that describes the workflow")
	}
	inDocument, inWorkflow := 0, 0
	for _, target := range order {
		next := strings.Index(steps[inDocument:], "`"+target+"`")
		if next < 0 {
			t.Errorf("docs/releasing.md does not name %s in the order the workflow runs it", target)
			break
		}
		inDocument += next
		next = strings.Index(workflow[inWorkflow:], strings.TrimPrefix(target, "make "))
		if next < 0 {
			t.Errorf("the release workflow does not run %s in the order docs/releasing.md has it", target)
			break
		}
		inWorkflow += next
	}
	// By hand, the release is created the way the workflow creates it.
	create := regexp.MustCompile(
		`gh release create "\$TAG" dist/install\.yaml dist/\*\.tgz \\\n\s+(--verify-tag .*) "\$\{flags`).
		FindStringSubmatch(workflow)
	if create == nil {
		t.Fatal("the release workflow no longer creates the GitHub release with the flags the test knows")
	}
	if byHand := strings.ReplaceAll(create[1], "$TAG", "$VERSION"); !strings.Contains(releasing, byHand) {
		t.Errorf("docs/releasing.md does not create the release by hand with %s", byHand)
	}
	for _, said := range []string{"pre-release", "refuses before it has written anything", "`## Unreleased`"} {
		if !strings.Contains(releasing, said) {
			t.Errorf("docs/releasing.md no longer says %q", said)
		}
	}
	// What it says of a version that was never published holds as long as
	// the changelog has that section; with it gone, the paragraph goes too.
	changelog := readRepoFile(t, "CHANGELOG.md")
	if strings.Contains(releasing, "## The first release from this tree") != strings.Contains(changelog, "\n## v1.0.2\n") {
		t.Error(`docs/releasing.md has "The first release from this tree" exactly as long as CHANGELOG.md ` +
			`has a section v1.0.2`)
	}
}

// The chart is packaged under the version of its Chart.yaml and pushed to
// the repository the image is in: the install command of the guides finds it
// there.
func TestHelmPush_PackagesTheChartAndPushesItNextToTheImage(t *testing.T) {
	w := newWorkspace(t)
	chart := filepath.Join(w.dir, "charts", "pgpilot-operator")
	if err := os.MkdirAll(chart, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(repoRoot, "charts", "pgpilot-operator", "Chart.yaml"), filepath.Join(chart, "Chart.yaml"))
	withReleaseScript(t, w.dir)
	version := regexp.MustCompile(`(?m)^version: (\S+)`).FindStringSubmatch(
		readRepoFile(t, "charts/pgpilot-operator/Chart.yaml"))[1]

	out, err := w.make(t, makeRun{}, "helm-push")
	expectSuccess(t, out, err)
	want := []string{
		"package charts/pgpilot-operator --destination dist",
		"push dist/pgpilot-operator-" + version + ".tgz oci://registry-1.docker.io/jamalshahverdiev",
	}
	if got := w.calls(t, "helm.args"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("helm calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Elsewhere, when asked.
	w = newWorkspace(t)
	chart = filepath.Join(w.dir, "charts", "pgpilot-operator")
	if err := os.MkdirAll(chart, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(repoRoot, "charts", "pgpilot-operator", "Chart.yaml"), filepath.Join(chart, "Chart.yaml"))
	withReleaseScript(t, w.dir)
	out, err = w.make(t, makeRun{}, "helm-push", "CHART_REGISTRY=oci://registry.example.com/team")
	expectSuccess(t, out, err)
	if got := w.calls(t, "helm.args"); len(got) != 2 || !strings.HasSuffix(got[1], " oci://registry.example.com/team") {
		t.Errorf("helm calls with another CHART_REGISTRY: %q", got)
	}

	// A version helm reads and the name of the package would not have:
	// nothing is pushed.
	w = newWorkspace(t)
	chart = filepath.Join(w.dir, "charts", "pgpilot-operator")
	if err := os.MkdirAll(chart, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIn(t, w.dir, "charts/pgpilot-operator/Chart.yaml", strings.Replace(
		readRepoFile(t, "charts/pgpilot-operator/Chart.yaml"), "\nversion: "+version+"\n", "\nversion: \""+version+"\"\n", 1))
	withReleaseScript(t, w.dir)
	out, err = w.make(t, makeRun{}, "helm-push")
	expectFailure(t, out, err)
	if !strings.Contains(out, "has no line 'version: X.Y.Z'") {
		t.Errorf("output does not explain the failure:\n%s", out)
	}
	for _, call := range w.calls(t, "helm.args") {
		if strings.HasPrefix(call, "push") {
			t.Errorf("helm was called with %q", call)
		}
	}

	// Without helm it says so.
	w = newWorkspace(t)
	out, err = w.make(t, makeRun{}, "helm-package", "HELM="+filepath.Join(w.fakeBin, "no-such-helm"))
	expectFailure(t, out, err)
	if !strings.Contains(out, "helm is not installed") {
		t.Errorf("output does not explain the failure:\n%s", out)
	}
}

// withReleaseScript puts hack/release.sh into a workspace: the Makefile asks
// it for the version of the chart.
func withReleaseScript(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "hack"), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(repoRoot, "hack", "release.sh"), filepath.Join(dir, "hack", "release.sh"))
	if err := os.Chmod(filepath.Join(dir, "hack", "release.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The labels of a release reach the build, and nothing is added without them.
func TestDockerBuildx_TakesFurtherArguments(t *testing.T) {
	w := newWorkspace(t)
	out, err := w.make(t, makeRun{}, "docker-buildx", "IMG="+testImage,
		"BUILDX_ARGS=--label org.opencontainers.image.version=v9.9.9")
	expectSuccess(t, out, err)
	want := "buildx build --push --platform=linux/arm64,linux/amd64 --label org.opencontainers.image.version=v9.9.9 " +
		"--tag " + testImage + " -f Dockerfile.cross ."
	if got := w.calls(t, "docker.args"); len(got) != 4 || got[2] != want {
		t.Errorf("docker calls:\n%s\nwant the build:\n%s", strings.Join(got, "\n"), want)
	}
}

// linkIntoTheTree is what `release-notes` takes for a link of the changelog
// to a file of the repository: "](docs/upgrading.md#with-helm)".
var linkIntoTheTree = regexp.MustCompile(`\]\(([A-Za-z0-9][A-Za-z0-9_./-]*(#[A-Za-z0-9_.-]*)?)\)`)

// The notes of a release are shown on its page on GitHub, where a link that
// is relative to the changelog leads nowhere. `release-notes` writes each as
// a link to the file at the tag, and leaves every other link as it is.
func TestReleaseNotes_LinkIntoTheTreeAtTheTag(t *testing.T) {
	const repository = "https://github.com/jamalshahverdiev/pgpilot-operator"
	if !strings.Contains(readRepoFile(t, "go.mod"), "module "+strings.TrimPrefix(repository, "https://")+"\n") {
		t.Fatalf("go.mod no longer names the module %s", repository)
	}
	dir := releaseTree(t)
	changelog := readIn(t, dir, "CHANGELOG.md")
	section := strings.Join([]string{
		"", "## v9.9.9", "", "Operator image `v9.9.9`, Helm chart `9.9.9`.", "",
		"- See [the guide](docs/upgrading.md), [`docs/security.md`](docs/security.md#what-a-collector-exposes)",
		"  and [the script](hack/release.sh).",
		"- [Elsewhere](https://example.com/a(b)), [by mail](mailto:someone@example.com), [above](#v999).",
		"- A jq filter: `select(.x[0](.y))`, and text in brackets [as it is] (and in parentheses).",
		"",
	}, "\n")
	writeIn(t, dir, "CHANGELOG.md", strings.Replace(changelog, "\n## v", section+"\n## v", 1))

	notes, err := release(t, dir, "notes", "v9.9.9")
	if err != nil {
		t.Fatalf("notes: %v\n%s", err, notes)
	}
	at := repository + "/blob/v9.9.9/"
	for _, want := range []string{
		"[the guide](" + at + "docs/upgrading.md)",
		"[`docs/security.md`](" + at + "docs/security.md#what-a-collector-exposes)",
		"[the script](" + at + "hack/release.sh)",
		"[Elsewhere](https://example.com/a(b))", "[by mail](mailto:someone@example.com)", "[above](#v999)",
		"`select(.x[0](.y))`", "[as it is] (and in parentheses)",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes have no %s:\n%s", want, notes)
		}
	}

	// A module that is not on github.com has no page to link to.
	writeIn(t, dir, "go.mod", strings.Replace(readIn(t, dir, "go.mod"), "module github.com/", "module example.com/", 1))
	out, err := release(t, dir, "notes", "v9.9.9")
	if err == nil || !strings.Contains(out, "names no module on github.com") {
		t.Errorf("notes without a repository to link to: %v\n%s", err, out)
	}
}

// Every link of the changelog into the tree names a file that is there: the
// notes of a release send its readers to them.
func TestChangelog_LinksIntoTheTreeNameFilesThatExist(t *testing.T) {
	links := linkIntoTheTree.FindAllStringSubmatch(readRepoFile(t, "CHANGELOG.md"), -1)
	if len(links) < 5 {
		t.Fatalf("found only %d links into the tree in CHANGELOG.md", len(links))
	}
	for _, link := range links {
		file, _, _ := strings.Cut(link[1], "#")
		if _, err := os.Stat(filepath.Join(repoRoot, file)); err != nil {
			t.Errorf("CHANGELOG.md links to %s, which does not exist", link[1])
		}
	}
}
