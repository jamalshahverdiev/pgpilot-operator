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
	"fmt"
	"slices"
	"strings"

	"github.com/distribution/reference"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

// ImagePolicy says which repositories the image of a collector may come
// from. The zero value allows every image.
//
// A monitor names its image, and the operator runs it: without a policy,
// permission to write a monitor is permission to run any image in the
// namespace. With one, the image has to be the operator's default or come
// from a repository the policy names.
type ImagePolicy struct {
	// repositories and prefixes hold the entries in their full form, with
	// the registry: "docker.io/cybertecpostgresql/pgwatch", and
	// "registry.example.com/mirror/" for everything below it.
	repositories []string
	prefixes     []string
}

// ErrImageNotAllowed is what errors.Is finds in what ImagePolicy.Check
// returns.
var ErrImageNotAllowed = errors.New("image not allowed")

// imageNotAllowedError says why an image may not be run, in a sentence that
// can stand in a status as it is.
type imageNotAllowedError struct{ why string }

func (e *imageNotAllowedError) Error() string        { return e.why }
func (e *imageNotAllowedError) Is(target error) bool { return target == ErrImageNotAllowed }

// ParseImagePolicy reads the entries of --allowed-image-repositories. An
// entry is a repository, without tag ("registry.example.com/mirror/pgwatch"),
// or ends in "/" and allows every repository below it
// ("registry.example.com/mirror/", "ghcr.io/"). In an entry a name without a
// registry is Docker Hub's. No entries: no policy.
//
// An entry that would be read as something other than what was meant is
// refused. The collector of a monitor whose image is not on the list is
// removed, so a list that matches nothing is not a harmless mistake.
func ParseImagePolicy(entries []string) (ImagePolicy, error) {
	var policy ImagePolicy
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		// A repository name is lower case, and so is every name it is
		// compared with: an entry with a capital in its registry would be
		// accepted and match nothing.
		if entry != strings.ToLower(entry) {
			return ImagePolicy{}, fmt.Errorf("%q has upper-case letters; repository names are lower case", entry)
		}
		if below, isPrefix := strings.CutSuffix(entry, "/"); isPrefix {
			// Read as a runtime would read a repository under it, so that
			// "mirror/" and "docker.io/mirror/" are the same entry. Two
			// levels under it: one level under Docker Hub itself is its
			// "library", and "docker.io/" would allow nothing else.
			const probe = "x/x"
			named, err := reference.ParseNormalizedNamed(below + "/" + probe)
			if err != nil || !reference.IsNameOnly(named) {
				return ImagePolicy{}, fmt.Errorf("%q is not the beginning of a repository name", entry)
			}
			policy.prefixes = append(policy.prefixes, strings.TrimSuffix(named.Name(), probe))
			continue
		}
		// A registry alone, without the slash that makes it a beginning,
		// reads as a repository of Docker Hub that is called like it.
		if !strings.Contains(entry, "/") && (strings.ContainsAny(entry, ".:") || entry == "localhost") {
			return ImagePolicy{}, fmt.Errorf(
				"%q is a registry, not a repository; for every repository of it write %q", entry, entry+"/")
		}
		named, err := reference.ParseNormalizedNamed(entry)
		switch {
		case err != nil:
			return ImagePolicy{}, fmt.Errorf("%q is not a repository name: %w", entry, err)
		case !reference.IsNameOnly(named):
			return ImagePolicy{}, fmt.Errorf("%q names a tag or a digest; name the repository alone", entry)
		}
		policy.repositories = append(policy.repositories, named.Name())
	}
	return policy, nil
}

// Restricts reports whether the policy rules anything out.
func (p ImagePolicy) Restricts() bool {
	return len(p.repositories)+len(p.prefixes) > 0
}

// Check judges the image of the collector of a monitor: see Allows.
func (p ImagePolicy) Check(monitor *pgpilotv1.PgpilotMonitor) (string, error) {
	return p.Allows(containerImage(monitor))
}

// Allows judges an image as a pod names it. For one that may not be run it
// returns an error that is ErrImageNotAllowed and says why not. For one that
// may, it returns the image to put into the pod: empty without a policy,
// which leaves the image as it was written, and with a policy the reference
// in full, with its registry.
//
// What is judged is the whole reference, read the way a container runtime
// reads it: the repository a monitor names is only part of it, and a tag can
// be written so that the two together point somewhere else
// ("registry.example.com" and "5000/other/image:1"). The operator's default
// repository is always allowed: a monitor that names none has chosen
// nothing.
//
// The registry is written out because runtimes do not agree on a name
// without one. containerd takes it for Docker Hub's, as the comparison here
// does; CRI-O asks the registries of its configuration in turn and runs the
// first that has the image. What was judged has to be what is pulled.
func (p ImagePolicy) Allows(image string) (string, error) {
	if !p.Restricts() {
		return "", nil
	}
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return "", &imageNotAllowedError{fmt.Sprintf(
			"Image %q is not an image reference a container runtime can read (%v): repository and tag "+
				"together have to be one. Only images of the operator's default repository (%s) and of the "+
				"repositories it is allowed to run (%s) are run", image, err, defaultRepositoryName(), p)}
	}
	repository := named.Name()
	allowed := repository == defaultRepositoryName() || slices.Contains(p.repositories, repository)
	for _, prefix := range p.prefixes {
		allowed = allowed || strings.HasPrefix(repository, prefix)
	}
	if !allowed {
		return "", &imageNotAllowedError{fmt.Sprintf(
			"Image %q is of repository %s, which is neither the operator's default (%s) nor one of the "+
				"repositories it is allowed to run (%s)", image, repository, defaultRepositoryName(), p)}
	}
	return named.String(), nil
}

// String lists the entries as they are compared, for a message.
func (p ImagePolicy) String() string {
	if !p.Restricts() {
		return "any"
	}
	return strings.Join(slices.Concat(p.repositories, p.prefixes), ", ")
}

// defaultRepositoryName is DefaultImageRepository with its registry.
func defaultRepositoryName() string {
	named, err := reference.ParseNormalizedNamed(DefaultImageRepository)
	if err != nil {
		// A constant of this package; TestImagePolicy holds it to a name.
		return DefaultImageRepository
	}
	return named.Name()
}
