#!/bin/sh
# The image's smoke test, run by CI on the built image
# (.github/workflows/image.yml). The image has no shell, so this runs beside
# it: without its settings, karukan stops at once, naming the first one
# missing.
#
# Usage: smoke.sh <image>   (DOCKER=podman to run it with podman)
set -eu
image=${1:?usage: $0 <image>}
log=$(mktemp)
trap 'rm -f "$log"' EXIT
# The image built here, never one pulled for the same tag; a karukan that
# starts after all is stopped after 30 seconds.
if timeout 30 "${DOCKER:-docker}" run --rm --pull=never "$image" > "$log" 2>&1; then
  echo "karukan started without its settings" >&2
  exit 1
fi
if ! grep -q KARUKAN_DATABASE_URL "$log"; then
  cat "$log" >&2
  exit 1
fi
