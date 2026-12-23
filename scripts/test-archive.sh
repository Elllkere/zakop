#!/bin/sh

set -eu

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
ARCHIVE="${1:-$ROOT_DIR/dist/zakop-openwrt-embedded.tar.gz}"
TMP="${TMPDIR:-/tmp}/zakop-archive-test.$$"
TEST_ROOT="$TMP"

cleanup() {
	rm -rf "$TEST_ROOT"
}
trap cleanup EXIT INT TERM

[ -f "$ARCHIVE" ] || {
	echo "archive not found: $ARCHIVE" >&2
	exit 1
}

mkdir -p "$TMP"
tar -xzf "$ARCHIVE" -C "$TMP"
if [ -d "$TMP/zakop" ]; then
	TMP="$TMP/zakop"
fi

flavor="$(cat "$TMP/zakop-build-flavor.txt")"
targets="linux-amd64 linux-arm64 linux-armv7 linux-mips-softfloat linux-mipsle-softfloat"
run_target=linux-amd64
case "$flavor" in
	xray|network-debug)
		assets="$(dirname "$ARCHIVE")"
		if [ -d "$TMP/source" ]; then
			[ -s "$TMP/source/upstream.tar.gz" ]
			[ -x "$TMP/source/build.sh" ]
			[ -s "$TMP/source/connectivity.patch" ]
			[ -s "$TMP/source/routing.patch" ]
			[ -s "$TMP/source/routing.go.in" ]
			[ -s "$TMP/source/probe/target.go" ]
			run_target="$(cat "$TMP/zakop-target.txt")"
			case " $targets " in *" $run_target "*) ;; *) exit 1 ;; esac
			[ "$(ls "$TMP/bin")" = "$run_target" ]
			targets="$run_target"
		else
			sum="$(sha256sum "$ARCHIVE")"
			if [ "$flavor" = xray ]; then
				[ "$(cat "$assets/zakop-xray-release.txt")" = "$(cat "$TMP/zakop-version.txt") ${sum%% *}" ]
				cmp "$assets/zakop-openwrt-embedded.tar.gz" "$assets/zakop-openwrt-xray.tar.gz"
			fi
			tar -tzf "$assets/zakop-xray-source.tar.gz" source/upstream.tar.gz source/build.sh source/connectivity.patch source/routing.patch source/routing.go.in source/probe/target.go >/dev/null
		fi
		;;
	*) echo "invalid build flavor" >&2; exit 1 ;;
esac
for target in $targets
do
	[ -x "$TMP/bin/$target/zakopd" ] || {
		echo "missing zakopd for $target" >&2
		exit 1
	}
	bin="$TMP/bin/$target/xray"
	read -r raw_sum gz_sum < "$bin.sha256"
	if [ ! -d "$TMP/source" ]; then
		[ ! -e "$bin" ]
		asset="$assets/zakop-xray-$target.gz"
		printf '%s  %s\n' "$gz_sum" "$asset" | sha256sum -c -
		zcat "$asset" > "$bin"
		chmod 0755 "$bin"
	fi
	printf '%s  %s\n' "$raw_sum" "$bin" | sha256sum -c -
	[ -x "$bin" ] && [ ! -e "$TMP/bin/$target/sing-box" ] &&
		grep -aq 'zakop-' "$bin" || {
			echo "invalid Xray bundle for $target" >&2
			exit 1
		}
done

[ -f "$TMP/files/etc/config/zakop" ] || {
	echo "missing default UCI config" >&2
	exit 1
}
if [ "$flavor" = network-debug ]; then
for diagnostic in dnat-stress.py test-dnat-netns.py router-network-check.sh NETWORK_AUDIT.md NETWORK_DIAGNOSTICS.md NETWORK_VALIDATION.md; do
	[ -s "$TMP/diagnostics/$diagnostic" ] || {
		echo "missing diagnostic artifact: $diagnostic" >&2
		exit 1
	}
done
[ -f "$TMP/files/etc/hotplug.d/iface/95-zakop-debug" ] || {
	echo "missing diagnostic hotplug hook" >&2
	exit 1
}
grep -q 'network-debug watch' "$TMP/files/etc/init.d/zakop"
grep -q 'debug_snapshot dns-health' "$TMP/files/usr/share/zakop/run-xray-log.sh"
else
	[ ! -d "$TMP/diagnostics" ]
	[ ! -f "$TMP/files/etc/hotplug.d/iface/95-zakop-debug" ]
	if grep -Eq 'network-debug|debug_snapshot|NETWORKDEBUG|debug_network' "$TMP/files/etc/init.d/zakop" "$TMP/files/usr/share/zakop/run-xray-log.sh"; then
		echo "production shell contains diagnostic code" >&2; exit 1
	fi
fi
for target in $targets; do
	if grep -aqE 'internal/singbox|clashAPI|skip-singbox-check' "$TMP/bin/$target/zakopd"; then
		echo "legacy core code in zakopd: $target" >&2; exit 1
	fi
	if [ "$flavor" != network-debug ]; then
		if grep -aqE 'debug_tproxy_success|debug_dnat_marked|network-debug|internal/netdebug' "$TMP/bin/$target/zakopd"; then
			echo "production binary contains diagnostic code: $target" >&2; exit 1
		fi
	else
		grep -aq 'debug_tproxy_success' "$TMP/bin/$target/zakopd"
		grep -aq 'internal/netdebug' "$TMP/bin/$target/zakopd"
	fi
done
[ -x "$TMP/install.sh" ] || {
	echo "missing install.sh" >&2
	exit 1
}
[ -x "$TMP/uninstall.sh" ] || {
	echo "missing uninstall.sh" >&2
	exit 1
}
[ -x "$TMP/upgrade.sh" ] || {
	echo "missing upgrade.sh" >&2
	exit 1
}
[ -s "$TMP/zakop-version.txt" ] || {
	echo "missing zakop-version.txt" >&2
	exit 1
}
[ -s "$TMP/zakop-ui-cache.txt" ] || {
	echo "missing LuCI cache namespace" >&2
	exit 1
}
ui_namespace="$(sed -n '1{s/[[:space:]]//g;p;}' "$TMP/zakop-ui-cache.txt")"
case "$ui_namespace" in
	zakop_[0-9]*) ;;
	*)
		echo "invalid LuCI cache namespace: $ui_namespace" >&2
		exit 1
		;;
esac
[ -f "$TMP/files/www/luci-static/resources/view/$ui_namespace/outbounds.js" ] || {
	echo "missing versioned LuCI outbounds view" >&2
	exit 1
}
[ -f "$TMP/files/www/luci-static/resources/$ui_namespace/i18n.js" ] || {
	echo "missing versioned LuCI helper modules" >&2
	exit 1
}
[ -s "$TMP/files/www/luci-static/resources/zakop-assets/TwemojiCountryFlags-0.1.8.woff2" ] || {
	echo "missing LuCI country flag emoji font" >&2
	exit 1
}
[ -s "$TMP/files/www/luci-static/resources/zakop-assets/LICENSE.md" ] || {
	echo "missing LuCI country flag emoji font license" >&2
	exit 1
}
grep -Fq "\"path\": \"$ui_namespace/outbounds\"" \
	"$TMP/files/usr/share/luci/menu.d/luci-app-zakop.json" || {
	echo "LuCI menu does not reference versioned outbounds view" >&2
	exit 1
}
expected_version="$(sed -n '1{s/[[:space:]]//g;p;}' "$TMP/zakop-version.txt")"
run_binary() {
	if [ -n "${TARGET_RUNNER:-}" ]; then
		"$TARGET_RUNNER" "$@"
	else
		"$@"
	fi
}
bin_dir="$TMP/bin/$run_target"
grep -q '/usr/libexec/zakop/xray' "$TMP/files/usr/share/rpcd/acl.d/luci-app-zakop.json"
[ "$(run_binary "$bin_dir/zakopd" core)" = xray ]
run_binary "$bin_dir/zakopd" compile -config "$TMP/files/etc/config/zakop" -out-dir "$TMP/test-runtime"
run_binary "$bin_dir/xray" run -test -config "$TMP/test-runtime/xray.json"
actual_version="$(run_binary "$bin_dir/zakopd" version | awk '{ print $2; exit }')"
[ "$actual_version" = "$expected_version" ] || {
	echo "archive version mismatch: manifest=$expected_version zakopd=$actual_version" >&2
	exit 1
}
[ -x "$TMP/files/usr/share/zakop/check-version.sh" ] || {
	echo "missing check-version.sh" >&2
	exit 1
}

echo "archive ok"
