#!/bin/sh

set -eu

ZAKOPD_BIN="${ZAKOP_ZAKOPD_BIN:-/usr/bin/zakopd}"
XRAY_RELEASES="${ZAKOP_XRAY_RELEASES:-https://github.com/elllkere/zakop/releases}"
UPGRADE_LOG="${ZAKOP_UPGRADE_LOG:-/tmp/zakop/upgrade.log}"
MODE="upgrade"
UPDATE_VIA="${ZAKOP_UPDATE_VIA:-}"
UPDATE_OUTBOUND="${ZAKOP_UPDATE_OUTBOUND:-}"

usage() {
	echo "usage: upgrade.sh [--check|--luci]" >&2
}

case "${1:-}" in
	"") ;;
	--check) MODE="check" ;;
	--luci) MODE="luci" ;;
	-h|--help)
		usage
		exit 0
		;;
	*)
		usage
		exit 1
		;;
esac

[ "$("$ZAKOPD_BIN" core 2>/dev/null)" = xray ] || {
	echo "zakop upgrade: cannot determine installed core" >&2
	exit 1
}

WORK="$(mktemp -d "${TMPDIR:-/tmp}/zakop-upgrade.XXXXXX")"
ARCHIVE_TMP="$WORK/archive.tar.gz"
TEXT_TMP="$WORK/version"
LOCK=""

cleanup() {
	rm -rf "$WORK"
	if [ -n "$LOCK" ]; then rmdir "$LOCK"; fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

if [ "$MODE" != check ]; then
	if ! mkdir "${TMPDIR:-/tmp}/zakop-xray-upgrade.lock"; then
		echo "zakop upgrade: cannot lock Xray update; another update may be running" >&2
		exit 1
	fi
	LOCK="${TMPDIR:-/tmp}/zakop-xray-upgrade.lock"
fi

if [ -z "$UPDATE_VIA" ] && command -v uci >/dev/null 2>&1; then
	UPDATE_VIA="$(uci -q get zakop.main.update_via 2>/dev/null || true)"
fi
[ -n "$UPDATE_VIA" ] || UPDATE_VIA="direct"
if [ -z "$UPDATE_OUTBOUND" ] && command -v uci >/dev/null 2>&1; then
	UPDATE_OUTBOUND="$(uci -q get zakop.main.update_outbound 2>/dev/null || true)"
fi
case "$UPDATE_VIA" in
	direct|proxy) ;;
	*)
		echo "zakop upgrade: unsupported update_via $UPDATE_VIA" >&2
		exit 1
		;;
esac

curl_usable() {
	command -v curl >/dev/null 2>&1 || return 1
	curl --version >/dev/null 2>&1
}

download_text() {
	local url="$1"
	if [ "$UPDATE_VIA" = "proxy" ]; then
		rm -f "$TEXT_TMP" "$TEXT_TMP.tmp"
		if [ -n "$UPDATE_OUTBOUND" ]; then
			"$ZAKOPD_BIN" download -url "$url" -output "$TEXT_TMP" -via proxy -outbound "$UPDATE_OUTBOUND" >/dev/null 2>&1 || return 1
		else
			"$ZAKOPD_BIN" download -url "$url" -output "$TEXT_TMP" -via proxy >/dev/null 2>&1 || return 1
		fi
		cat "$TEXT_TMP"
		rm -f "$TEXT_TMP"
		return 0
	fi

	if curl_usable; then
		curl -fsSL --connect-timeout 5 --max-time 12 "$url" 2>/dev/null && return 0
	fi
	if command -v wget >/dev/null 2>&1; then
		wget -q -T 12 -O- "$url" 2>/dev/null && return 0
	fi

	return 1
}

normalize_version() {
	printf '%s\n' "$1" | sed 's/^zakopd[[:space:]]*//; s/^v//; s/[-+].*$//'
}

release_version() {
	printf '%s\n' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'
}

version_ge() {
	awk -v a="$1" -v b="$2" 'BEGIN {
		split(a, av, ".");
		split(b, bv, ".");
		for (i = 1; i <= 3; i++) {
			ai = av[i] + 0;
			bi = bv[i] + 0;
			if (ai > bi) exit 0;
			if (ai < bi) exit 1;
		}
		exit 0;
	}'
}

check_version() {
	local current=""
	local latest=""
	local current_normalized=""
	local latest_normalized=""
	local status="available"

	current="$("$ZAKOPD_BIN" version 2>/dev/null | awk '{ print $2; exit }')"
	[ -n "$current" ] || current="unknown"
	xray_release || return 1
	latest="$XRAY_VERSION"
	current_normalized="$(normalize_version "$current")"
	latest_normalized="$(normalize_version "$latest")"
	if ! release_version "$current_normalized"; then
		echo "zakop upgrade: unknown installed version; use a local archive" >&2
		return 1
	fi
	if [ "$current_normalized" = "$latest_normalized" ]; then
		status="current"
	elif release_version "$current_normalized" &&
		release_version "$latest_normalized" &&
		version_ge "$current_normalized" "$latest_normalized"; then
		status="current"
	fi

	printf 'current=%s\nlatest=%s\nstatus=%s\n' "$current" "$latest" "$status"
}

download() {
	local url="$1"
	local dest="$2"
	local tmp="$dest.tmp"
	local attempts=""

	rm -f "$tmp"
	if [ "$UPDATE_VIA" = "proxy" ]; then
		if [ -n "$UPDATE_OUTBOUND" ]; then
			"$ZAKOPD_BIN" download -url "$url" -output "$dest" -via proxy -outbound "$UPDATE_OUTBOUND" && return 0
		else
			"$ZAKOPD_BIN" download -url "$url" -output "$dest" -via proxy && return 0
		fi
		echo "zakop upgrade: failed to download $url through outbound ${UPDATE_OUTBOUND:-missing}" >&2
		return 1
	fi
	if curl_usable; then
		attempts="$attempts curl"
		if curl -fsSL --connect-timeout 10 --max-time 300 "$url" -o "$tmp"; then
			mv "$tmp" "$dest" || return 1
			return 0
		fi
		rm -f "$tmp"
	elif command -v curl >/dev/null 2>&1; then
		attempts="$attempts broken-curl"
	fi
	if command -v wget >/dev/null 2>&1; then
		attempts="$attempts wget"
		if wget -T 20 -O "$tmp" "$url"; then
			mv "$tmp" "$dest" || return 1
			return 0
		fi
		rm -f "$tmp"
	fi

	echo "zakop upgrade: failed to download $url; attempted:${attempts:- none}" >&2
	return 1
}

# The regular version marker and GitHub's latest tag do not guarantee that
# this release contains the patched Xray build. Never fall back to either.
xray_release() {
	local marker
	marker="$(download_text "$XRAY_RELEASES/latest/download/zakop-xray-release.txt")" || {
		echo "zakop upgrade: Xray release unavailable" >&2
		return 1
	}
	XRAY_VERSION="${marker%% *}"
	XRAY_SUM="${marker#* }"
	[ "$(printf '%s' "$marker" | wc -l)" -eq 0 ] &&
		printf '%s\n' "$marker" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+-xray [0-9a-f]{64}$' || {
		echo "zakop upgrade: invalid Xray release marker" >&2
		return 1
	}
}

upgrade_xray() {
	local base sum current
	xray_release || return 1
	current="$("$ZAKOPD_BIN" version | awk '{ print $2; exit }')"
	current="$(normalize_version "$current")"
	release_version "$current" || {
		echo "zakop upgrade: unknown installed version; use a local archive" >&2
		return 1
	}
	if version_ge "$current" "$(normalize_version "$XRAY_VERSION")"; then
		echo "zakop upgrade: no newer Xray release"
		return 0
	fi
	base="$XRAY_RELEASES/download/${XRAY_VERSION%-xray}"
	download "$base/zakop-openwrt-xray.tar.gz" "$ARCHIVE_TMP" || return 1
	sum="$(sha256sum "$ARCHIVE_TMP")" || return 1
	[ "${sum%% *}" = "$XRAY_SUM" ] || {
		echo "zakop upgrade: Xray archive checksum mismatch" >&2
		return 1
	}
	tar -xzf "$ARCHIVE_TMP" -C "$WORK" zakop/install.sh zakop/zakop-version.txt zakop/zakop-build-flavor.txt || return 1
	[ "$(cat "$WORK/zakop/zakop-build-flavor.txt")" = xray ] &&
		[ "$(cat "$WORK/zakop/zakop-version.txt")" = "$XRAY_VERSION" ] || {
		echo "zakop upgrade: Xray archive flavor or version mismatch" >&2
		return 1
	}
	ZAKOP_EXPECT_VERSION="$XRAY_VERSION" ZAKOP_XRAY_BASE_URL="$base" \
		ZAKOP_UPDATE_VIA="$UPDATE_VIA" ZAKOP_UPDATE_OUTBOUND="$UPDATE_OUTBOUND" \
		sh "$WORK/zakop/install.sh" --local "$ARCHIVE_TMP" || return 1
	[ "$("$ZAKOPD_BIN" core)" = xray ] &&
		[ "$("$ZAKOPD_BIN" version | awk '{ print $2; exit }')" = "$XRAY_VERSION" ] || {
		echo "zakop upgrade: installed Xray version mismatch" >&2
		return 1
	}
	echo "zakop upgrade: verified installed version $XRAY_VERSION"
}

if [ "$MODE" = "check" ]; then
	check_version
	exit 0
fi

if [ "$MODE" = "luci" ]; then
	mkdir -p "$(dirname "$UPGRADE_LOG")"
	if upgrade_xray >"$UPGRADE_LOG" 2>&1; then
		cat "$UPGRADE_LOG"
	else
		code="$?"
		cat "$UPGRADE_LOG" >&2
		exit "$code"
	fi
else
	upgrade_xray
fi
