# Releasing

For maintainers. A release is a tag `vX.Y.Z` on a commit of `main` whose
files carry that version, and three things published under it:

| What | Where | Named |
|------|-------|-------|
| the operator image, for `linux/amd64` and `linux/arm64` | `jamalshahverdiev/pgpilot-operator` on Docker Hub | `vX.Y.Z`, the git tag |
| the Helm chart | the same repository, as an OCI artifact | its own version, plain semver without a `v` |
| `install.yaml`, the manifests of the kustomize install | the GitHub release of the tag | |

Image and chart share one repository, which is why a chart version never
looks like an image tag, and why the two are not the same number.

## The version is in five places

`make release-prepare` writes it into all of them, and `make release-check`
compares them with a tag:

- `charts/pgpilot-operator/Chart.yaml`: `version` (the chart) and
  `appVersion` (the image tag the chart installs by default)
- `config/manager/kustomization.yaml`: `newTag`
- `README.md` and `docs/quickstart.md`: the `--version` of the install
  command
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
   the release in the changelog (`make release-notes`). Only then it
   publishes: the image (`make docker-buildx`), the chart
   (`make helm-push`), and the GitHub release with `install.yaml` and the
   chart package.

   A tag with a suffix, such as `v1.2.3-rc.1`, is published the same way
   and marked as a pre-release on GitHub.

   A run that failed can be started again: the image and the chart are
   pushed again under the same names, the files of an existing GitHub
   release are replaced, and its title and notes are written again from the
   changelog. Notes that were edited on GitHub are lost by that.

5. Check what was published:

   ```bash
   docker buildx imagetools inspect jamalshahverdiev/pgpilot-operator:v1.2.3
   helm show chart oci://registry-1.docker.io/jamalshahverdiev/pgpilot-operator --version 0.3.0
   ```

## The first release from this tree

The last release that was tagged and published is v1.0.1. The tree carries
v1.0.2 with chart 0.1.2, and the changelog has a section `## v1.0.2`, but
that version was never tagged: no image and no chart of it exist. The first
release therefore needs later versions than those, and one step by hand,
or its notes leave out what v1.0.2 was to bring. In the pull request of the
release, after `make release-prepare`, delete from `CHANGELOG.md`

- the heading `## v1.0.2`,
- the line ``Operator image `v1.0.2`, Helm chart `0.1.2`.`` under it,
- and the sentence that follows it,

so that the parts of that section become the end of the section of the
release, and delete this section of this document in the same change: a
test holds the two together. `make release-check` passes on the result.

## What the workflow needs

Two secrets of the repository, used by the publishing job only:

- `DOCKERHUB_USERNAME`
- `DOCKERHUB_TOKEN`: an access token with write access to
  `jamalshahverdiev/pgpilot-operator`

Without them the workflow stops before it pushes anything.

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
```

## A new pgwatch release

Moving the collectors to a newer pgwatch is a change like any other, with a
procedure of its own: see "A new pgwatch release" in
[AGENTS.md](../AGENTS.md).
