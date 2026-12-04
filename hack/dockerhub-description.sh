#!/usr/bin/env bash
# Writes the page of the repository on Docker Hub: the short description
# below, and docs/dockerhub.md as its overview. The image and the chart share
# that repository, and neither push says anything about what they are.
#
#   DOCKERHUB_USERNAME, DOCKERHUB_TOKEN   an account that may change the
#       repository; a personal access token needs the scope Read, Write &
#       Delete, which is what Docker Hub asks for to change a description
#   IMAGE_REPOSITORY                      defaults to the repository below
#
# The page is for the last release. Where docs/dockerhub.md installs a
# pre-release (a chart version with a suffix), nothing is written.
#
# `make dockerhub-description` calls it, the release workflow after it has
# published, and .github/workflows/dockerhub-description.yml when asked to.
# It needs curl and jq 1.6 or newer.

# The script handles a password: a trace of it would print it.
set +x
set -euo pipefail
umask 077

cd "$(dirname "$0")/.."

REPOSITORY="${IMAGE_REPOSITORY:-jamalshahverdiev/pgpilot-operator}"
OVERVIEW=docs/dockerhub.md
SHORT='Kubernetes operator for declarative PostgreSQL monitoring with pgwatch'
HUB=https://hub.docker.com
# What Docker Hub takes: more is cut off without a word.
MAX_OVERVIEW=25000
MAX_SHORT=100
# A request is tried again when Docker Hub is busy or the connection fails:
# this is the last step of a release, and a second run of the whole release
# is a high price for one answer that did not come.
CURL=(curl --silent --show-error --retry 3 --retry-delay 5 --max-time 60)

die() {
  echo "dockerhub-description: $*" >&2
  exit 1
}

[ -n "${DOCKERHUB_USERNAME:-}" ] && [ -n "${DOCKERHUB_TOKEN:-}" ] ||
  die "DOCKERHUB_USERNAME and DOCKERHUB_TOKEN are not set"
[ -s "$OVERVIEW" ] || die "${OVERVIEW} is missing or empty"
size="$(wc -c < "$OVERVIEW" | tr -d ' ')"
[ "$size" -le "$MAX_OVERVIEW" ] ||
  die "${OVERVIEW} is ${size} bytes, and Docker Hub takes ${MAX_OVERVIEW}"
[ "$(printf '%s' "$SHORT" | wc -c | tr -d ' ')" -le "$MAX_SHORT" ] ||
  die "the short description is longer than ${MAX_SHORT} bytes"
# Without this a jq that cannot build the request would leave curl to send
# an empty one.
jq -n --rawfile probe /dev/null '$probe' > /dev/null 2>&1 ||
  die "jq 1.6 or newer is needed"

if grep -Eq -- '--version +[0-9]+\.[0-9]+\.[0-9]+-' "$OVERVIEW"; then
  echo "dockerhub-description: ${OVERVIEW} installs a pre-release; the page of ${REPOSITORY} keeps the last release."
  exit 0
fi

# The answers are kept in a directory of their own, which goes when the
# script ends: a curl that outlives the script cannot write into it any more.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
answer="${work}/answer"

# The credentials and the token reach jq through the environment and curl
# through its standard input or a file descriptor: an argument of a command
# can be read by every process of the machine.
status="$(jq -n '{identifier: env.DOCKERHUB_USERNAME, secret: env.DOCKERHUB_TOKEN}' |
  "${CURL[@]}" --output "$answer" --write-out '%{http_code}' \
    --request POST --header 'Content-Type: application/json' --data-binary @- \
    "${HUB}/v2/auth/token")" || die "Docker Hub could not be reached"
[ "$status" = 200 ] || die "Docker Hub refused the login (HTTP ${status})"
token="$(jq -r '(.access_token? | strings) // empty' "$answer" 2> /dev/null)" ||
  die "Docker Hub answered the login with something that is not JSON"
[ -n "$token" ] || die "Docker Hub answered the login without a token"
# It is written into a line of configuration for curl, where a quote, a
# backslash or a line break would mean something.
case "$token" in
  *[!A-Za-z0-9._~+/=-]*) die "Docker Hub answered the login with a token of an unexpected form" ;;
esac

status="$(jq -n --arg short "$SHORT" --rawfile overview "$OVERVIEW" \
  '{description: $short, full_description: $overview}' |
  "${CURL[@]}" --output "$answer" --write-out '%{http_code}' \
    --request PATCH --header 'Content-Type: application/json' \
    --config <(printf 'header = "Authorization: Bearer %s"\n' "$token") --data-binary @- \
    "${HUB}/v2/repositories/${REPOSITORY}")" || die "Docker Hub could not be reached"
case "$status" in
  200) ;;
  401 | 403)
    die "Docker Hub refused to change ${REPOSITORY} (HTTP ${status}): the account has to be able to" \
      "administer the repository, and a personal access token needs the scope Read, Write & Delete" ;;
  *) die "Docker Hub answered HTTP ${status}: $(head -c 300 "$answer")" ;;
esac
echo "dockerhub-description: ${REPOSITORY} now shows ${OVERVIEW} (${size} bytes)."
