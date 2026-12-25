#!/bin/sh
# Validate the consolidated CAPKK chart, clusterctl inputs and optional release output.
set -eu

if [ "$#" -gt 1 ] || { [ "$#" -eq 1 ] && [ -z "$1" ]; }; then
    printf 'Usage: %s [infrastructure-components.yaml]\n' "$0" >&2
    exit 2
fi

# Resolve relative paths before changing to the repository root.
components=${1-}
case "$components" in
    ''|/*) ;;
    *) components="$PWD/$components" ;;
esac

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$repo"
# Share the typed manifest checks with the Go test suite. The script integration
# test has a different name so running the verifier cannot recurse.
CAPKK_VERIFY_COMPONENTS="$components" go test -count=1 -v -run '^TestCAPKKReleaseManifests$' ./test/capkk
