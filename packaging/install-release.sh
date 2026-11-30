#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
    echo "usage: install-release.sh STAGE VERSION" >&2
    exit 2
fi
stage=$1
version=$2
printf '%s\n' "$version" | grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' || { echo "invalid release version" >&2; exit 2; }
[ "$(id -u)" -eq 0 ] || { echo "must run as root" >&2; exit 1; }
for binary in panel-agent panel-web novapanelctl; do
    [ -f "$stage/$binary" ] || { echo "missing $stage/$binary" >&2; exit 1; }
done
base=/opt/novapanel
install -d -o root -g root -m 0755 "$base"
[ ! -e "$base/current" ] && [ ! -L "$base/current" ] || { echo "release tree is already bootstrapped" >&2; exit 1; }
target=$base/$version
[ ! -e "$target" ] && [ ! -L "$target" ] || { echo "release already exists: $target" >&2; exit 1; }
tmp=$(mktemp -d "$base/.install-XXXXXX")
link=$base/.current.$$
cleanup() { rm -rf "$tmp"; rm -f "$link"; }
trap cleanup EXIT HUP INT TERM
for binary in panel-agent panel-web novapanelctl; do
    install -o root -g root -m 0755 "$stage/$binary" "$tmp/$binary"
done
mv "$tmp" "$target"
ln -s "$target" "$link"
mv -Tf "$link" "$base/current"
trap - EXIT HUP INT TERM
