#!/bin/sh
# Build a separate evaluation binary. Never modify a source checkout or an installed core.
set -eu
here="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
version=26.11.9
digest=d5a47bed1b85e1cdfe3cb2f88a02e2db7144f0f8bee541d20b84fafa8fdf6c8d
out="${1:?usage: build.sh OUTPUT [SOURCE.tar.gz]}"
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
source="${2:-$work/source.tar.gz}"
if [ "$#" -lt 2 ] || [ "$1" = --download ]; then
	curl -fsSL "https://codeload.github.com/XTLS/Xray-core/tar.gz/refs/tags/v$version" -o "$source"
fi
printf '%s  %s\n' "$digest" "$source" | sha256sum -c -
[ "$1" != --download ] || exit 0
tar -xzf "$source" -C "$work"
cd "$work/Xray-core-$version"
patch -p1 --fuzz=0 < "$here/fakedns.patch"
patch -p1 --fuzz=0 < "$here/connectivity.patch"
patch -p1 --fuzz=0 < "$here/routing.patch"
cp "$here/routing.go.in" app/router/zakop.go
mkdir -p common/zakop/probe
cp "$here/probe/target.go" common/zakop/probe/
cp "$here/cache.go.in" common/cache/zakop.go
cp "$here/state.go.in" app/dns/fakedns/zakop.go
cp "$here/doh.go.in" infra/conf/zakop.go
export CGO_ENABLED=0
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.27.3}"
go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w -X github.com/xtls/xray-core/core.build=zakop-$version" -o "$out" ./main
