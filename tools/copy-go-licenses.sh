#!/bin/sh
# Copy the Go toolchain and the license files of modules used by the given commands.
set -eu

output=$1
shift
toolchain=$(go env GOROOT)
mkdir -p "$output/go"
cp "$toolchain/LICENSE" "$toolchain/PATENTS" "$output/go/"
cp LICENSE "$output/PROJECT-LICENSE"

modules=$(go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' "$@")
printf '%s\n' "$modules" | sort -u | while IFS=' ' read -r module directory; do
    [ -n "$module" ] || continue
    for notice in "$directory"/LICENSE* "$directory"/LICENCE* "$directory"/COPYING* "$directory"/NOTICE*; do
        [ -f "$notice" ] || continue
        mkdir -p "$output/$module"
        cp "$notice" "$output/$module/"
    done
done
