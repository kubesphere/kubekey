#!/bin/sh
# Assemble the project used by the CAPKK executor image and local tests.
set -eu

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

[ "$#" -eq 1 ] || fail "Usage: $0 <output-dir> | --verify-only"

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
core_roles="$repo/builtin/core/roles"
capkk_roles="$repo/builtin/capkk/roles"
capkk_playbooks="$repo/builtin/capkk/playbooks"

if [ -e "$capkk_roles" ] || [ -L "$capkk_roles" ]; then
    [ -d "$capkk_roles" ] && [ ! -L "$capkk_roles" ] || fail "CAPKK roles path is not a directory: $capkk_roles"
    for entry in "$capkk_roles"/* "$capkk_roles"/.[!.]* "$capkk_roles"/..?*; do
        [ -e "$entry" ] || [ -L "$entry" ] || continue
        [ "$entry" = "$capkk_roles/capkk" ] || fail "Unexpected CAPKK role entry: roles/${entry##*/}"
    done
    if [ -e "$capkk_roles/capkk" ] || [ -L "$capkk_roles/capkk" ]; then
        [ -d "$capkk_roles/capkk" ] && [ ! -L "$capkk_roles/capkk" ] || fail "CAPKK role path is not a directory: roles/capkk"
    fi
fi
[ -d "$core_roles" ] || fail "Missing core roles: $core_roles"
[ -d "$capkk_playbooks" ] || fail "Missing CAPKK playbooks: $capkk_playbooks"

# Permit directory merges, but catch file and directory conflicts before copying.
if [ -d "$capkk_roles/capkk" ]; then
    find "$capkk_roles/capkk" -exec sh -c '
        capkk_roles=$1
        core_roles=$2
        shift 2
        for entry do
            rel=${entry#"$capkk_roles/"}
            dest="$core_roles/$rel"
            [ -e "$dest" ] || [ -L "$dest" ] || continue
            if [ -d "$dest" ] && [ ! -L "$dest" ] && [ -d "$entry" ] && [ ! -L "$entry" ]; then
                continue
            fi
            printf "Project file collision: roles/%s\n" "$rel" >&2
            exit 1
        done
    ' sh "$capkk_roles" "$core_roles" {} +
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
if [ -d "$capkk_roles/capkk" ]; then
    mkdir -p "$project/roles/capkk"
    cp -R "$capkk_roles/capkk/." "$project/roles/capkk/"
fi
cp -R "$capkk_playbooks" "$project/playbooks"

# Move the completed directory into place. An existing nonempty output cannot be replaced.
mv -- "$project" "$parent/"
