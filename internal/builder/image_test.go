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

package builder

import (
	"errors"
	"strings"
	"testing"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

func monitorWithImage(repository, tag string) *pgpilotv1.PgpilotMonitor {
	monitor := newTestMonitor()
	monitor.Spec.Image.Repository, monitor.Spec.Image.Tag = repository, tag
	return monitor
}

func mustPolicy(t *testing.T, entries ...string) ImagePolicy {
	t.Helper()
	policy, err := ParseImagePolicy(entries)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestParseImagePolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		entries []string
		want    string // as String() gives it; "" for an error
		isErr   string
	}{
		"nothing":                     {nil, "any", ""},
		"only blanks":                 {[]string{"", "  "}, "any", ""},
		"a repository":                {[]string{"registry.example.com/mirror/pgwatch"}, "registry.example.com/mirror/pgwatch", ""},
		"everything below a path":     {[]string{"registry.example.com/mirror/"}, "registry.example.com/mirror/", ""},
		"everything of a registry":    {[]string{"registry.example.com/"}, "registry.example.com/", ""},
		"a registry with a port":      {[]string{"registry.example.com:5000/pgwatch"}, "registry.example.com:5000/pgwatch", ""},
		"Docker Hub, the short way":   {[]string{"cybertecpostgresql/pgwatch"}, "docker.io/cybertecpostgresql/pgwatch", ""},
		"Docker Hub, an official one": {[]string{"postgres"}, "docker.io/library/postgres", ""},
		"Docker Hub, an organisation": {[]string{"acme/"}, "docker.io/acme/", ""},
		"Docker Hub, by its old name": {[]string{"index.docker.io/acme/pgwatch"}, "docker.io/acme/pgwatch", ""},
		"blanks around entries": {
			[]string{" ghcr.io/acme/pgwatch ", "", "quay.io/acme/"}, "ghcr.io/acme/pgwatch, quay.io/acme/", "",
		},

		"a tag":                  {[]string{"ghcr.io/acme/pgwatch:6.2.0"}, "", "names a tag or a digest"},
		"a digest":               {[]string{"ghcr.io/acme/pgwatch@sha256:" + strings.Repeat("a", 64)}, "", "names a tag or a digest"},
		"upper case in the path": {[]string{"ghcr.io/Acme/pgwatch"}, "", "has upper-case letters"},
		// Accepted as written, it would match nothing: names are lower case.
		"upper case in the registry":   {[]string{"Registry.Example.com/mirror/"}, "", "has upper-case letters"},
		"all of Docker Hub":            {[]string{"docker.io/"}, "docker.io/", ""},
		"all of it, by the old name":   {[]string{"index.docker.io/"}, "docker.io/", ""},
		"Docker Hub's official images": {[]string{"library/"}, "docker.io/library/", ""},
		"a registry on a port":         {[]string{"localhost:5000/"}, "localhost:5000/", ""},
		"an organisation with a host":  {[]string{"docker.io/acme"}, "docker.io/library/acme", ""},
		// A registry without the slash reads as a repository of Docker
		// Hub's that is called like it, and the list would match nothing.
		"a registry alone":            {[]string{"ghcr.io"}, "", `"ghcr.io" is a registry, not a repository; for every repository of it write "ghcr.io/"`},
		"Docker Hub alone":            {[]string{"docker.io"}, "", `write "docker.io/"`},
		"localhost alone":             {[]string{"localhost"}, "", `write "localhost/"`},
		"a registry on a port, alone": {[]string{"registry.example.com:5000"}, "", `write "registry.example.com:5000/"`},
		"a host on a port, alone":     {[]string{"internal:5000"}, "", `write "internal:5000/"`},
		"a wildcard":                  {[]string{"ghcr.io/acme/*"}, "", "is not a repository name"},
		"a blank in it":               {[]string{"ghcr.io/acme /pgwatch"}, "", "is not a repository name"},
		"a URL":                       {[]string{"https://ghcr.io/acme/pgwatch"}, "", "is not a repository name"},
		"two slashes at the end":      {[]string{"ghcr.io/acme//"}, "", "is not the beginning of a repository name"},
		"a slash alone":               {[]string{"/"}, "", "is not the beginning of a repository name"},
		"a prefix with a tag":         {[]string{"ghcr.io/acme:1/"}, "", "is not the beginning of a repository name"},
		"one bad among good":          {[]string{"ghcr.io/acme/", "bad name"}, "", `"bad name" is not a repository name`},
	} {
		t.Run(name, func(t *testing.T) {
			policy, err := ParseImagePolicy(tc.entries)
			if tc.isErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.isErr) {
					t.Fatalf("got %v, %v; want an error with %q", policy, err, tc.isErr)
				}
				return
			}
			if err != nil || policy.String() != tc.want || policy.Restricts() != (tc.want != "any") {
				t.Errorf("got %q (restricts: %v), %v; want %q", policy.String(), policy.Restricts(), err, tc.want)
			}
		})
	}
}

// What is judged is the image the pod would name, read as a container
// runtime reads it. The cases that only look like an allowed image are the
// reason the check does not compare strings.
func TestImagePolicy_Check(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("0123456789abcdef", 4)
	policy := mustPolicy(t, "registry.example.com/mirror/", "ghcr.io/acme/pgwatch", "internal:5000/")

	for name, tc := range map[string]struct {
		repository, tag string
		allowed         bool
	}{
		// The operator's own choice is not the monitor's to be refused for.
		"nothing named":                      {"", "", true},
		"only a tag":                         {"", "5.1.0", true},
		"the default, said out loud":         {"cybertecpostgresql/pgwatch", "6.1.0", true},
		"the default, with its registry":     {"docker.io/cybertecpostgresql/pgwatch", "", true},
		"the default, by the old name":       {"index.docker.io/cybertecpostgresql/pgwatch", "", true},
		"the default, pinned to a digest":    {"", "6.2.0" + digest, true},
		"below the allowed path":             {"registry.example.com/mirror/pgwatch", "", true},
		"deeper below it":                    {"registry.example.com/mirror/team/pgwatch", "6.2.0", true},
		"below it, pinned to a digest":       {"registry.example.com/mirror/pgwatch", "6.2.0" + digest, true},
		"the allowed repository":             {"ghcr.io/acme/pgwatch", "latest", true},
		"anything of the registry on a port": {"internal:5000/whatever/it/is", "", true},
		// Repository and tag are one reference in the pod, whichever of
		// the two fields a part of it was written into: this one is an
		// image of the allowed registry, and runs.
		"the port written into the tag": {"internal", "5000/whatever:1", true},

		"another repository":                        {"evil.example.com/miner", "latest", false},
		"another of Docker Hub's":                   {"cybertecpostgresql/pgwatch-demo", "", false},
		"the default's name in another registry":    {"evil.example.com/cybertecpostgresql/pgwatch", "", false},
		"a path that only begins like the allowed":  {"registry.example.com/mirrors/pgwatch", "", false},
		"a path next to the allowed":                {"registry.example.com/other/pgwatch", "", false},
		"a registry that only begins like it":       {"registry.example.com.evil.io/mirror/pgwatch", "", false},
		"the allowed registry on another port":      {"registry.example.com:8443/mirror/pgwatch", "", false},
		"the allowed path inside another registry":  {"evil.io/registry.example.com/mirror/pgwatch", "", false},
		"a repository that only begins like one":    {"ghcr.io/acme/pgwatch-evil", "", false},
		"a repository below an allowed repository":  {"ghcr.io/acme/pgwatch/evil", "", false},
		"a repository below the default":            {"cybertecpostgresql/pgwatch/evil", "", false},
		"the same, with its registry":               {"docker.io/cybertecpostgresql/pgwatch/evil", "", false},
		"a tag that makes no reference":             {"", "v1/x", false},
		"a tag with a blank at its end":             {"", "6.2.0 ", false},
		"the registry on a port, without the port":  {"internal/whatever", "", false},
		"a tag that names another image":            {"registry.example.com", "5000/mirror/pgwatch:1", false},
		"a tag with a path in it":                   {"registry.example.com/mirror/pgwatch", "1/../../evil", false},
		"a digest where the repository goes":        {"registry.example.com/mirror/pgwatch" + digest, "", false},
		"upper case":                                {"registry.example.com/Mirror/pgwatch", "", false},
		"a blank":                                   {"registry.example.com/mirror/pg watch", "", false},
		"a line break before the allowed":           {"evil.io/x\nregistry.example.com/mirror/pgwatch", "", false},
		"an at sign that hides the registry":        {"registry.example.com/mirror/@evil.io/x", "", false},
		"userinfo in front of the allowed registry": {"evil.io@registry.example.com/mirror/pgwatch", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			monitor := monitorWithImage(tc.repository, tc.tag)
			image, err := policy.Check(monitor)
			if (err == nil) != tc.allowed {
				t.Fatalf("image %q: got %v, want allowed=%v", containerImage(monitor), err, tc.allowed)
			}
			if err == nil {
				// What is put into the pod names its registry, and is the
				// same image: a runtime that reads a name without one
				// differently is not asked.
				first, _, _ := strings.Cut(image, "/")
				again, err := policy.Allows(image)
				if !strings.ContainsAny(first, ".:") || again != image || err != nil {
					t.Errorf("image %q is to run as %q (judged again: %q, %v)", containerImage(monitor), image, again, err)
				}
				return
			}
			if image != "" {
				t.Errorf("a refused image is still handed on: %q", image)
			}
			if !errors.Is(err, ErrImageNotAllowed) {
				t.Errorf("the error is not ErrImageNotAllowed: %v", err)
			}
			// It says what was refused and what would be accepted.
			for _, part := range []string{
				"registry.example.com/mirror/, internal:5000/", "ghcr.io/acme/pgwatch", "docker.io/cybertecpostgresql/pgwatch",
			} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("the error does not name %q: %v", part, err)
				}
			}
		})
	}

	// Without a policy nothing is read, and nothing refused: not even what
	// no runtime could pull. The image stays as it was written.
	for _, monitor := range []*pgpilotv1.PgpilotMonitor{
		monitorWithImage("evil.example.com/miner", "latest"), monitorWithImage("Not An Image", "x y"), newTestMonitor(),
	} {
		if image, err := (ImagePolicy{}).Check(monitor); err != nil || image != "" {
			t.Errorf("no policy, image %q: %q, %v", containerImage(monitor), image, err)
		}
		if image, err := mustPolicy(t).Check(monitor); err != nil || image != "" {
			t.Errorf("an empty list, image %q: %q, %v", containerImage(monitor), image, err)
		}
	}
}

// Under a list the pod names the registry of its image. Runtimes do not agree
// on a name without one: containerd takes it for Docker Hub's, CRI-O asks
// the registries of its configuration in turn. What was judged is what runs.
func TestImagePolicy_TheImageIsWrittenOutInFull(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("0123456789abcdef", 4)
	policy := mustPolicy(t, "registry.example.com/mirror/", "acme/")
	for name, tc := range map[string]struct{ repository, tag, want string }{
		"the default":              {"", "", "docker.io/cybertecpostgresql/pgwatch:6.2.0"},
		"the default, another tag": {"", "5.1.0", "docker.io/cybertecpostgresql/pgwatch:5.1.0"},
		"tag and digest":           {"", "6.2.0" + digest, "docker.io/cybertecpostgresql/pgwatch:6.2.0" + digest},
		"an organisation":          {"acme/pgwatch", "1", "docker.io/acme/pgwatch:1"},
		"by the old name":          {"index.docker.io/acme/pgwatch", "1", "docker.io/acme/pgwatch:1"},
		"a registry of its own":    {"registry.example.com/mirror/pgwatch", "", "registry.example.com/mirror/pgwatch:6.2.0"},
	} {
		monitor := monitorWithImage(tc.repository, tc.tag)
		image, err := policy.Check(monitor)
		if err != nil || image != tc.want {
			t.Errorf("%s: %q, %v; want %q", name, image, err, tc.want)
		}
		// And that is what the pod is given.
		pod := BuildDeployment(monitor, MergedMetrics{Preset: "basic"}, PodTemplateVersions{Config: "h"}, Image(image))
		if got := pod.Spec.Template.Spec.Containers[0].Image; got != tc.want {
			t.Errorf("%s: the pod names %q", name, got)
		}
	}
	// Without the option, and with an empty one, the image is the monitor's
	// as it is written: nothing changes for an operator without a list.
	monitor := monitorWithImage("acme/pgwatch", "1")
	for _, options := range [][]PodOption{nil, {Image("")}} {
		dep := BuildDeployment(monitor, MergedMetrics{Preset: "basic"}, PodTemplateVersions{Config: "h"}, options...)
		if got := dep.Spec.Template.Spec.Containers[0].Image; got != "acme/pgwatch:1" {
			t.Errorf("the pod names %q", got)
		}
	}
}

// "docker.io/" is all of Docker Hub, not its official images alone.
func TestImagePolicy_AllOfDockerHub(t *testing.T) {
	policy := mustPolicy(t, "docker.io/")
	for image, allowed := range map[string]bool{
		"acme/pgwatch": true, "docker.io/acme/pgwatch": true, "postgres": true, "a/b/c": true,
		"ghcr.io/acme/pgwatch": false, "docker.io.evil.example.com/acme/pgwatch": false,
	} {
		if _, err := policy.Allows(image + ":1"); (err == nil) != allowed {
			t.Errorf("%s: %v, want allowed=%v", image, err, allowed)
		}
	}
}

// The default repository is compared in its full form; were it ever not a
// repository name, every monitor that names no image would be refused.
func TestImagePolicy_TheDefaultRepositoryIsAName(t *testing.T) {
	if got := defaultRepositoryName(); got != "docker.io/"+DefaultImageRepository {
		t.Errorf("the default repository reads as %q", got)
	}
}
