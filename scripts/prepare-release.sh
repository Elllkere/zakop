#!/bin/sh
# Stage the same assets locally and in CI. Publishing is a separate step.
set -eu
cd "$(dirname "$0")/.."
case "${ZAKOP_VERSION:-}" in
	""|*[!v0-9.]*) echo "expected ZAKOP_VERSION=vX.Y.Z" >&2; exit 1 ;;
esac
printf '%s\n' "$ZAKOP_VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || {
	echo "expected ZAKOP_VERSION=vX.Y.Z" >&2
	exit 1
}
export OUT_DIR="${OUT_DIR:-$PWD/dist/release}"
mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"
./embedded/pack.sh
./embedded/pack.sh --network-debug
for flavor in embedded xray network-debug; do
	./scripts/test-archive.sh "$OUT_DIR/zakop-openwrt-$flavor.tar.gz"
done
(
	cd "$OUT_DIR"
	printf '%s-xray\n' "$ZAKOP_VERSION" > zakop-version.txt
	read -r version sum < zakop-xray-release.txt
	[ "$version" = "$ZAKOP_VERSION-xray" ]
	printf '%s  zakop-openwrt-xray.tar.gz\n' "$sum" | sha256sum -c -
	for flavor in embedded xray network-debug; do
		archive="zakop-openwrt-$flavor.tar.gz"
		sha256sum "$archive" > "$archive.sha256"
	done
	sha256sum zakop-openwrt-embedded.tar.gz zakop-openwrt-xray.tar.gz \
		zakop-openwrt-network-debug.tar.gz \
		zakop-xray-linux-amd64.gz zakop-xray-linux-arm64.gz zakop-xray-linux-armv7.gz \
		zakop-xray-linux-mips-softfloat.gz zakop-xray-linux-mipsle-softfloat.gz \
		zakop-xray-source.tar.gz zakop-version.txt zakop-xray-release.txt > SHA256SUMS
	sha256sum -c SHA256SUMS
)
