#!/usr/bin/env bash
# The version of a release is written in several files that have to agree,
# and a release publishes three things under it: the operator image, the Helm
# chart and the install manifest. This script does the parts of that which
# are about the files of the repository; the Makefile targets release-prepare,
# release-check, release-notes and helm-push call it, and
# .github/workflows/release.yml runs them for a pushed tag.
#
#   hack/release.sh prepare <vX.Y.Z> <chart version>
#       Write the version into the tree: Chart.yaml (version, appVersion),
#       config/manager/kustomization.yaml (newTag), the install commands of
#       README.md, docs/quickstart.md and docs/dockerhub.md, and the
#       changelog, where what is
#       under "Unreleased" becomes the section of the release. Review the
#       result, commit it, and tag that commit. Whatever it refuses, it
#       refuses before it has written anything.
#
#   hack/release.sh check <vX.Y.Z>
#       Fail unless the tree is the release the tag names: the versions
#       agree, the changelog has its section, and the chart carries the
#       generated CRDs.
#
#   hack/release.sh notes <vX.Y.Z>
#       Print the changelog section of the release, for the release page:
#       its links into the tree are made links to the files at the tag.
#
#   hack/release.sh chart-version
#       Print the version of the chart.
#
# It changes files of the working tree only (prepare) and never calls git,
# docker, helm or kubectl.
set -euo pipefail

cd "$(dirname "$0")/.."

CHART=charts/pgpilot-operator/Chart.yaml
KUSTOMIZATION=config/manager/kustomization.yaml
CHANGELOG=CHANGELOG.md
GO_MOD=go.mod
INSTALL_DOCS=(README.md docs/quickstart.md docs/dockerhub.md)

SEMVER='[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?'

die() { echo "release: $*" >&2; exit 1; }

# An image tag is the git tag, vX.Y.Z; a chart version is plain semver. The
# two share one OCI repository, where a chart version that looked like an
# image tag could be taken for one.
is_tag()           { [[ "$1" =~ ^v${SEMVER}$ ]]; }
is_chart_version() { [[ "$1" =~ ^${SEMVER}$ ]]; }

# The two versions of the chart, and the tag of the kustomize install. Each
# is read only from a line written the way prepare writes it, and only when
# there is one such line: helm, kustomize and this script then read the same.
tree_chart() {
  local lines
  lines="$(grep -E '^version:' "$CHART" || true)"
  [[ "$lines" =~ ^version:\ (${SEMVER})$ ]] || return 1
  echo "${BASH_REMATCH[1]}"
}
tree_app() {
  local lines
  lines="$(grep -E '^appVersion:' "$CHART" || true)"
  [[ "$lines" =~ ^appVersion:\ \"(v${SEMVER})\"$ ]] || return 1
  echo "${BASH_REMATCH[1]}"
}
tree_tag() {
  local lines
  lines="$(grep -E '^ *newTag:' "$KUSTOMIZATION" || true)"
  [[ "$lines" =~ ^\ *newTag:\ (v${SEMVER})$ ]] || return 1
  echo "${BASH_REMATCH[1]}"
}

# later <a> <b>: a is a later version than b. The three numbers decide; with
# the same numbers a version without a suffix is later than one with it
# (0.3.0 comes after 0.3.0-rc.1), and two suffixes compare as versions.
later() {
  local a="$1" b="$2" a_pre="" b_pre=""
  local a_core="${a%%-*}" b_core="${b%%-*}"
  if [[ "$a" == *-* ]]; then a_pre="${a#*-}"; fi
  if [[ "$b" == *-* ]]; then b_pre="${b#*-}"; fi
  if [ "$a_core" != "$b_core" ]; then
    if [ "$(printf '%s\n%s\n' "$a_core" "$b_core" | sort -V | tail -n 1)" = "$a_core" ]; then return 0; fi
    return 1
  fi
  if [ "$a_pre" = "$b_pre" ]; then return 1; fi
  if [ -z "$a_pre" ]; then return 0; fi
  if [ -z "$b_pre" ]; then return 1; fi
  if [ "$(printf '%s\n%s\n' "$a_pre" "$b_pre" | sort -V | tail -n 1)" = "$a_pre" ]; then return 0; fi
  return 1
}

# installed_versions <file>: every chart version an install command of the
# file names, one on a line.
installed_versions() {
  { grep -oE -- '--version +[^ ]+' "$1" || true; } | sed -E 's/^--version +//' | sort -u
}

# section <heading>: the lines of the changelog under "## <heading>", up to
# the next heading of that level.
section() {
  awk -v want="## $1" '
    $0 == want { inside = 1; next }
    inside && /^## / { exit }
    inside { print }' "$CHANGELOG"
}

has_section() { grep -qxF "## $1" "$CHANGELOG"; }

# What is not released yet, without its blank lines.
unreleased() { section Unreleased | tr -d '[:space:]'; }

# crd_problems: one line for each CRD of the chart that is not the generated
# one.
crd_problems() {
  local crd
  for crd in config/crd/bases/*.yaml; do
    cmp -s "$crd" "charts/pgpilot-operator/files/crds/$(basename "$crd")" ||
      echo "charts/pgpilot-operator/files/crds/$(basename "$crd") is not the generated CRD: run make manifests"
  done
  for crd in charts/pgpilot-operator/files/crds/*.yaml; do
    [ -f "config/crd/bases/$(basename "$crd")" ] ||
      echo "${crd} is a CRD the operator no longer has"
  done
}

prepare() {
  local tag="${1:-}" chart_version="${2:-}"

  # Everything that can be refused, before the first file is written.
  is_tag "$tag" || die "the version has to be a tag of the form vX.Y.Z, got '${tag}'"
  is_chart_version "$chart_version" ||
    die "the chart version has to be plain semver without a v, got '${chart_version}'"
  [ "$chart_version" != "${tag#v}" ] ||
    die "the chart version ${chart_version} is the image version without its v: image and chart share one repository, give the chart a version of its own"
  if has_section "$tag"; then die "${CHANGELOG} already has a section ${tag}"; fi
  has_section Unreleased || die "${CHANGELOG} has no section 'Unreleased' to release"
  [ -n "$(unreleased)" ] ||
    die "the section 'Unreleased' of ${CHANGELOG} is empty: there is nothing to release"

  local previous_chart previous_tag
  previous_chart="$(tree_chart)" ||
    die "${CHART} has no line 'version: X.Y.Z', or more than one: its version cannot be read"
  previous_tag="$(tree_app)" ||
    die "${CHART} has no line 'appVersion: \"vX.Y.Z\"', or more than one: its image version cannot be read"
  tree_tag > /dev/null ||
    die "${KUSTOMIZATION} has no line 'newTag: vX.Y.Z', or more than one: its image tag cannot be written"
  # A version that was given out is never given out again: the registry
  # would take the push, and replace what users have installed.
  later "$chart_version" "$previous_chart" ||
    die "${CHART} is at ${previous_chart}: the chart of a release needs a later version than that, not ${chart_version}"
  later "${tag#v}" "${previous_tag#v}" ||
    die "${CHART} installs ${previous_tag}: a release needs a later version than that, not ${tag}"
  # In a variable first: grep -q stops reading at its first match, and with
  # pipefail a writer that is cut off counts as a failure.
  local changelog
  changelog="$(cat "$CHANGELOG")"
  if grep -qF "Helm chart \`${chart_version}\`" <<< "$changelog"; then
    die "${CHANGELOG} names the Helm chart ${chart_version} as the chart of an earlier release"
  fi
  local doc
  for doc in "${INSTALL_DOCS[@]}"; do
    [ "$(installed_versions "$doc")" = "$previous_chart" ] ||
      die "${doc} does not install chart ${previous_chart} and nothing else: its install command cannot be updated"
  done
  local problems
  problems="$(crd_problems)"
  [ -z "$problems" ] || die "$problems"

  sed -i \
    -e "s/^version: .*/version: ${chart_version}/" \
    -e "s/^appVersion: .*/appVersion: \"${tag}\"/" "$CHART"
  sed -i "s/^\\( *newTag: \\).*/\\1${tag}/" "$KUSTOMIZATION"
  for doc in "${INSTALL_DOCS[@]}"; do
    sed -i -E "s/(--version +)[^ ]+/\\1${chart_version}/g" "$doc"
  done
  # What was unreleased goes under the heading of the release and the line
  # that says what the release consists of. The heading "Unreleased" stays,
  # empty, for what comes next.
  awk -v tag="$tag" -v chart="$chart_version" '
    $0 == "## Unreleased" && !done {
      print
      print ""
      print "## " tag
      print ""
      print "Operator image `" tag "`, Helm chart `" chart "`."
      done = 1
      next
    }
    { print }' "$CHANGELOG" > "${CHANGELOG}.tmp"
  mv "${CHANGELOG}.tmp" "$CHANGELOG"

  check "$tag"
  echo "release: the tree is ${tag} with chart ${chart_version}."
  echo "release: review the changes, commit them, and tag the commit ${tag}."
}

check() {
  local tag="${1:-}" problems=0
  is_tag "$tag" || die "the tag has to be of the form vX.Y.Z, got '${tag}'"
  problem() { echo "release: $*" >&2; problems=$((problems + 1)); }

  local app chart="" deployed
  if app="$(tree_app)"; then
    [ "$app" = "$tag" ] || problem "${CHART} has appVersion '${app}', the tag is ${tag}"
  else
    problem "${CHART} has no line 'appVersion: \"vX.Y.Z\"', or more than one"
  fi
  chart="$(tree_chart)" ||
    problem "${CHART} has no line 'version: X.Y.Z' with a plain semver version, or more than one"
  if deployed="$(tree_tag)"; then
    [ "$deployed" = "$tag" ] ||
      problem "${KUSTOMIZATION} deploys the image tag '${deployed}', the tag is ${tag}"
  else
    problem "${KUSTOMIZATION} has no line 'newTag: vX.Y.Z', or more than one"
  fi

  if ! has_section "$tag"; then
    problem "${CHANGELOG} has no section '## ${tag}'"
  else
    # Into variables first: grep -q stops reading at its first match, and
    # with pipefail a writer that is cut off counts as a failure.
    local body changelog
    body="$(section "$tag")"
    changelog="$(cat "$CHANGELOG")"
    if [ -n "$chart" ]; then
      grep -qF "Helm chart \`${chart}\`" <<< "$body" ||
        problem "the section ${tag} of ${CHANGELOG} does not name the Helm chart \`${chart}\`"
      # A chart version belongs to one release.
      [ "$(grep -cF "Helm chart \`${chart}\`" <<< "$changelog")" -le 1 ] ||
        problem "${CHANGELOG} names the Helm chart \`${chart}\` for more than one release"
    fi
    # The section of the release is the newest one.
    [ "$(grep -m1 -E '^## v[0-9]' <<< "$changelog")" = "## ${tag}" ] ||
      problem "${tag} is not the newest release in ${CHANGELOG}"
  fi
  if [ -n "$(unreleased)" ]; then
    problem "${CHANGELOG} still has changes under 'Unreleased': they would be published without being in the notes of ${tag}"
  fi
  local doc
  if [ -n "$chart" ]; then
    for doc in "${INSTALL_DOCS[@]}"; do
      [ "$(installed_versions "$doc")" = "$chart" ] ||
        problem "${doc} does not install chart ${chart} and nothing else"
    done
  fi

  # The chart carries a copy of the generated CRDs.
  local line
  while IFS= read -r line; do
    [ -z "$line" ] || problem "$line"
  done <<< "$(crd_problems)"

  [ "$problems" -eq 0 ] || die "${problems} problem(s): the tree is not the release ${tag}"
}

# repository_url prints where the repository is browsed, from the module path
# of go.mod: https://github.com/<owner>/<name>.
repository_url() {
  local module
  module="$(sed -n -E 's#^module (github\.com/[^/ ]+/[^/ ]+)$#\1#p' "$GO_MOD")"
  [ -n "$module" ] || return 1
  printf 'https://%s\n' "$module"
}

# The notes are read on the release page, where a link into the tree leads
# nowhere: "](docs/x.md#y)" becomes a link to that file as the tag has it. A
# link with a scheme, and one to a heading of the notes themselves, stay. What
# is taken for a link into the tree is what looks like a path of it; a test
# holds every such place of the changelog to a file that exists.
notes() {
  local tag="${1:-}" base
  is_tag "$tag" || die "the tag has to be of the form vX.Y.Z, got '${tag}'"
  has_section "$tag" || die "${CHANGELOG} has no section '## ${tag}'"
  base="$(repository_url)" ||
    die "${GO_MOD} names no module on github.com: the links of the notes cannot be written"
  section "$tag" | sed -E "s|\]\(([A-Za-z0-9][A-Za-z0-9_./-]*(#[A-Za-z0-9_.-]*)?)\)|](${base}/blob/${tag}/\1)|g"
}

case "${1:-}" in
  prepare) shift; prepare "$@" ;;
  check)   shift; check "$@"; echo "release: the tree is the release ${1}." ;;
  notes)   shift; notes "$@" ;;
  chart-version)
    tree_chart || die "${CHART} has no line 'version: X.Y.Z' with a plain semver version, or more than one" ;;
  *) die "usage: hack/release.sh prepare <vX.Y.Z> <chart version> | check <vX.Y.Z> | notes <vX.Y.Z> | chart-version" ;;
esac
