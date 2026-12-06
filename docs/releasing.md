# Releasing

For maintainers. A release is a tag `vX.Y.Z` on a commit of `main` whose
files carry that version, and three things published under it:

| What | Where | Named |
|------|-------|-------|
| the operator image, for `linux/amd64` and `linux/arm64` | `jamalshahverdiev/pgpilot-operator` on Docker Hub | `vX.Y.Z`, the git tag |
| the Helm chart | the same repository, as an OCI artifact | its own version, plain semver without a `v` |
| `install.yaml`, the manifests of the kustomize install | the GitHub release of the tag | |

Image and chart share one repository, which is why a chart version never
looks like an image tag, and why the two are not the same number. What that
repository shows on Docker Hub is [dockerhub.md](dockerhub.md), which the
release writes there as well.

## The version is in five places

`make release-prepare` writes it into all of them, and `make release-check`
compares them with a tag:

- `charts/pgpilot-operator/Chart.yaml`: `version` (the chart) and
  `appVersion` (the image tag the chart installs by default)
- `config/manager/kustomization.yaml`: `newTag`
- `README.md`, `docs/quickstart.md` and `docs/dockerhub.md`: the
  `--version` of the install command
- `CHANGELOG.md`: the heading of the release and the line under it,
  ``Operator image `vX.Y.Z`, Helm chart `A.B.C`.``

Between releases the changes collect in the changelog under `## Unreleased`,
and the other four places keep the version the tree was last prepared for.

## Steps

1. On `main`, with everything merged that the release is to have:

   ```bash
   make release-prepare VERSION=v1.2.3 CHART_VERSION=0.3.0
   ```

   It moves what is under `## Unreleased` into the section of the release,
   leaves that heading in place for the changes that come next, and writes
   the two versions into the files above. It refuses

   - a version that is not of the right form, or a chart version that is the
     image version without its `v`,
   - an image or a chart version that is not later than the one the tree
     has, or a chart version the changelog names for another release: the
     registry takes a push under a version that exists, and replaces what
     users have installed,
   - an empty `Unreleased` section,
   - a guide whose install command names another chart version than the
     tree, and a chart whose CRDs are not the generated ones.

   Whatever it refuses, it refuses before it has written anything. It
   changes files only; it does not commit, tag or publish.

2. Read the section of the release in `CHANGELOG.md` once more as a user
   would, and [upgrading.md](upgrading.md) if the release needs steps of its
   own. Commit the result through a pull request, as any change: its checks
   run on the tree as the release will have it.

3. When the pull request is merged and `main` is green, tag the merge commit
   and push the tag:

   ```bash
   VERSION=v1.2.3
   git switch main && git pull
   make release-check TAG="$VERSION"
   git tag -a "$VERSION" -m "$VERSION"
   git push origin "$VERSION"
   ```

4. The tag starts [`.github/workflows/release.yml`](../.github/workflows/release.yml).
   It checks that the tag is on `main` and that the tree is that release
   (`make release-check`), and runs the tests. Then it builds what does not
   need the registry: `install.yaml` (`make build-installer`), the chart
   package (`make helm-package`) and the notes, which are the section of
   the release in the changelog, with its links into the repository written
   as links to the files at the tag (`make release-notes`). Only then it
   publishes: the image (`make docker-buildx`), the chart
   (`make helm-push`), and the GitHub release with `install.yaml` and the
   chart package. Last it writes the description of the repository on
   Docker Hub (`make dockerhub-description`).

   A tag with a suffix, such as `v1.2.3-rc.1`, is published the same way
   and marked as a pre-release on GitHub. A pre-release leaves the page as it is
   on Docker Hub: its install command stays that of the last release.

   A run that failed can be started again: the image and the chart are
   pushed again under the same names, the files of an existing GitHub
   release are replaced, and its title and notes are written again from the
   changelog. Notes that were edited on GitHub are lost by that.

   Where only the last step failed, the description on Docker Hub, do not
   start the run again: everything is published. Correct what the step
   names, usually the scope of the token, and start the workflow
   "Docker Hub description" (see below).

5. Check what was published:

   ```bash
   docker buildx imagetools inspect jamalshahverdiev/pgpilot-operator:v1.2.3
   helm show chart oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator --version 0.3.0
   ```

## What the workflow needs

Two secrets of the repository, used by the publishing job, and by the
workflow that writes the page on Docker Hub:

- `DOCKERHUB_USERNAME`
- `DOCKERHUB_TOKEN`: an access token for
  `jamalshahverdiev/pgpilot-operator` with the scope Read, Write & Delete.
  Read & Write is enough to push the image and the chart; Docker Hub asks
  for the wider scope to change the description of a repository, which is
  the last step of the workflow. With the narrower one that step fails,
  after everything else has been published.

Without them the workflow stops before it pushes anything.

## After a release: pin it

The tests keep what the last release rendered for a set of monitors, and
hold the tree to it, so that an upgrade replaces no collector and changes no
stored monitor without the changelog saying so
(`internal/controller/pinned_rendering_test.go`). Once a release is out, the
next one is measured against it:

1. In a checkout of the tag, copy `config/crd/bases/` to
   `internal/controller/testdata/crds-vX.Y.Z/`, remove
   `crds-<the release before>/` unless a test of a migration still names
   it, and move `internal/controller/testdata/monitors-<the release
   before>/` to `monitors-vX.Y.Z/`.
2. Set `pinnedRelease` in the test to the new version.
3. Add a manifest for what the release made possible, so that it is held
   from now on.
4. Write the renderings there, where they are those of the release:
   `UPDATE_PINNED_RENDERING=1 make test`, which ends in a failure that says
   the files were written, then `make test`.
5. Bring the result to `main` as a pull request. Where `main` has moved on
   since the tag, the files are still those of the tag: that is their point.

## The page on Docker Hub

The repository of the image and the chart shows a short description and
[dockerhub.md](dockerhub.md) as its overview. Its links are written out in
full, because nothing on Docker Hub is relative to this repository, and its
install command carries the chart version, which `make release-prepare`
writes. A release puts the file there. To do that for a change of the text
in between, start the workflow "Docker Hub description"
([`dockerhub-description.yml`](../.github/workflows/dockerhub-description.yml))
on `main` by hand, or run

```bash
DOCKERHUB_USERNAME=... DOCKERHUB_TOKEN=... make dockerhub-description
```

in a checkout of `main`. Not between `make release-prepare` and the tag:
`main` then names a chart version that is not published yet, and the release
writes the page anyway. The script needs `curl` and `jq` 1.6 or newer.

## By hand

The workflow calls Makefile targets and `gh`, so a release can be made from
a machine that is logged in to the registry (`docker login`,
`helm registry login registry-1.docker.io`) and to GitHub (`gh auth login`),
on the commit of the tag:

```bash
VERSION=v1.2.3
make release-check TAG="$VERSION"
make build-installer IMG="jamalshahverdiev/pgpilot-operator:$VERSION"   # dist/install.yaml
make release-notes TAG="$VERSION" > dist/release-notes.md
make docker-buildx IMG="jamalshahverdiev/pgpilot-operator:$VERSION"     # builds and pushes
make helm-push                                                          # packages into dist/ and pushes
gh release create "$VERSION" dist/install.yaml "dist/pgpilot-operator-$(hack/release.sh chart-version).tgz" \
  --verify-tag --title "$VERSION" --notes-file dist/release-notes.md
DOCKERHUB_USERNAME=... DOCKERHUB_TOKEN=... make dockerhub-description    # the page on Docker Hub
```

## A new pgwatch release

Moving the collectors to a newer pgwatch is a change like any other, with a
procedure of its own: see "A new pgwatch release" in
[AGENTS.md](../AGENTS.md).
