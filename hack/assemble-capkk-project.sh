#!/bin/sh
# Assemble the project used by the CAPKK executor image and local tests.
#
# All roles are shared with the core project; CAPKK only owns its playbooks.
set -eu

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

[ "$#" -eq 1 ] || fail "Usage: $0 <output-dir> | --verify-only"

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
core_roles="$repo/builtin/roles"
capkk_playbooks="$repo/builtin/playbooks/capkk"

[ -d "$core_roles" ] || fail "Missing core roles: $core_roles"
[ -d "$capkk_playbooks" ] || fail "Missing CAPKK playbooks: $capkk_playbooks"
if [ -e "$core_roles/capkk" ] || [ -L "$core_roles/capkk" ]; then
    fail "CAPKK must not have private roles: roles/capkk"
fi

[ "$1" != --verify-only ] || exit 0
[ -n "$1" ] || fail "An output directory is required"
case "$1" in
    /*) output=$1 ;;
    *) output="$PWD/$1" ;;
esac
parent=$(dirname -- "$output")
name=$(basename -- "$output")
output="$parent/$name"

if [ -e "$output" ] || [ -L "$output" ]; then
    [ -d "$output" ] && [ ! -L "$output" ] || fail "Output is not a directory: $output"
    for entry in "$output"/* "$output"/.[!.]* "$output"/..?*; do
        [ -e "$entry" ] || [ -L "$entry" ] || continue
        fail "Output directory must be empty. Found: $entry"
    done
fi

mkdir -p -- "$parent"
stage=$(mktemp -d "$parent/.capkk-project.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM

project="$stage/$name"
mkdir "$project"
cp -R "$core_roles" "$project/roles"
cp -R "$capkk_playbooks" "$project/playbooks"

# Move the completed directory into place. An existing nonempty output cannot be replaced.
mv -- "$project" "$parent/"
