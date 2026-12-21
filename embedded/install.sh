#!/bin/sh

set -eu

BASE_URL="${ZAKOP_BASE_URL:-https://github.com/elllkere/zakop/releases/latest/download}"
ARCHIVE_NAME="zakop-openwrt-embedded.tar.gz"
INSTALL_ROOT=""
WORK_DIR=""
BUILD_FLAVOR=""
MANAGED_XRAY="/usr/libexec/zakop/xray"
XRAY_BIN=""
LOCAL_ARCHIVE=""
DRY_RUN=0
VERBOSE=0
LANGUAGE_CHOICE=""
EXISTING_INSTALL=0
LEGACY_NETO_INSTALL=0
ROLLBACK_BIN=""
STAGED_FILE=""
ROLLBACK_PENDING=0
SERVICE_TOUCHED=0
VERIFIED_STARTS=0
WAS_RUNNING=0
WAS_ENABLED=0

usage() {
	cat >&2 <<'EOF'
usage: install.sh [--local ARCHIVE.tar.gz] [--dry-run] [--verbose] [--language en|ru]
EOF
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--local)
			[ "$#" -ge 2 ] || {
				usage
				exit 1
			}
			LOCAL_ARCHIVE="$2"
			shift 2
			;;
		--dry-run)
			DRY_RUN=1
			shift
			;;
		--verbose)
			VERBOSE=1
			shift
			;;
		--language)
			[ "$#" -ge 2 ] || {
				usage
				exit 1
			}
			case "$2" in
				en|ru)
					LANGUAGE_CHOICE="$2"
					;;
				*)
					usage
					exit 1
					;;
			esac
			shift 2
			;;
		--no-ui-restart)
			# Accepted for compatibility with the v1.4.9 LuCI updater. LuCI
			# resources and ACLs now always require a cache clear and UI restart.
			shift
			;;
		-h|--help)
			usage
			exit 0
			;;
		*)
			usage
			exit 1
			;;
	esac
done

[ "$VERBOSE" -eq 1 ] && set -x

cleanup() {
	local rc="$?"
	trap - EXIT
	trap '' HUP INT TERM
	set +e
	if [ -n "$STAGED_FILE" ]; then rm -f "$STAGED_FILE"; fi
	if [ "$ROLLBACK_PENDING" -eq 1 ]; then
		if ! rollback_update; then
			log "rollback incomplete; check service and backups in $INSTALL_ROOT/previous and $ROLLBACK_BIN" >&2
			exit 1
		fi
	fi
	if [ -n "$ROLLBACK_BIN" ]; then rm -rf "$ROLLBACK_BIN"; fi
	if [ -n "$INSTALL_ROOT" ]; then rm -rf "$INSTALL_ROOT"; fi
	exit "$rc"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

die() {
	echo "zakop install: $*" >&2
	exit 1
}

log() {
	echo "zakop install: $*"
}

dry_log() {
	if [ "$DRY_RUN" -eq 1 ]; then
		log "dry-run: $*"
	fi
}

atomic_install() {
	local src="$1"
	local dest="$2"
	local mode="${3:-0755}"
	local tmp="${dest}.zakop-new.$$"

	STAGED_FILE="$tmp"
	rm -f "$tmp"
	if ! cp "$src" "$tmp"; then
		rm -f "$tmp"
		die "failed to stage $dest"
	fi
	if ! chmod "$mode" "$tmp"; then
		rm -f "$tmp"
		die "failed to set permissions on $dest"
	fi
	if ! mv -f "$tmp" "$dest"; then
		rm -f "$tmp"
		die "failed to replace $dest"
	fi
	STAGED_FILE=""
}

need_cmd() {
	command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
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

openwrt_version() {
	. /etc/openwrt_release
	echo "${DISTRIB_RELEASE:-0}"
}

distro_id() {
	local id
	id="${DISTRIB_ID:-${ID:-unknown}}"
	echo "$id"
}

is_supported_distro() {
	case "${DISTRIB_ID:-}" in
		OpenWrt|openwrt|ImmortalWrt|immortalwrt) return 0 ;;
	esac
	case "${ID:-}" in
		openwrt|OpenWrt|immortalwrt|ImmortalWrt) return 0 ;;
	esac
	case " ${ID_LIKE:-} " in
		*" openwrt "*|*" lede "*) return 0 ;;
	esac
	return 1
}

detect_pkg_manager() {
	local ver
	ver="$(openwrt_version)"
	if version_ge "$ver" "25.12" && command -v apk >/dev/null 2>&1; then
		echo "apk"
		return
	fi
	if command -v opkg >/dev/null 2>&1; then
		echo "opkg"
		return
	fi
	if command -v apk >/dev/null 2>&1; then
		echo "apk"
		return
	fi
	die "could not find apk or opkg"
}

pkg_update() {
	case "$1" in
		apk) return 0 ;;
		opkg) opkg update ;;
		*) die "unknown package manager: $1" ;;
	esac
}

pkg_install() {
	local pm="$1"
	shift
	case "$pm" in
		apk) apk add "$@" ;;
		opkg) opkg install "$@" ;;
		*) die "unknown package manager: $pm" ;;
	esac
}

collect_arch_hints() {
	{
		uname -m 2>/dev/null || true
		if command -v opkg >/dev/null 2>&1; then
			opkg print-architecture 2>/dev/null | awk '{ print $2 }' || true
		fi
		if [ -r /etc/apk/arch ]; then
			cat /etc/apk/arch
		fi
		if command -v apk >/dev/null 2>&1; then
			apk --print-arch 2>/dev/null || true
		fi
		if [ -r /etc/openwrt_release ]; then
			cat /etc/openwrt_release
		fi
		if command -v ubus >/dev/null 2>&1; then
			ubus call system board 2>/dev/null || true
		fi
	} | tr '[:upper:]' '[:lower:]'
}

detect_arch() {
	if [ -n "${ZAKOP_ARCH:-}" ]; then
		echo "$ZAKOP_ARCH"
		return
	fi

	local hints
	hints="$(collect_arch_hints)"

	case "$hints" in
		*x86_64*|*amd64*) echo "linux-amd64"; return ;;
	esac
	case "$hints" in
		*aarch64*|*arm64*) echo "linux-arm64"; return ;;
	esac
	case "$hints" in
		*armv7l*|*armv7*|*arm_cortex-a*) echo "linux-armv7"; return ;;
	esac
	case "$hints" in
		*mipsel*|*mipsle*) echo "linux-mipsle-softfloat"; return ;;
	esac
	case "$hints" in
		*mips*) echo "linux-mips-softfloat"; return ;;
	esac

	die "unsupported CPU architecture; hints: $(echo "$hints" | tr '\n' ' ')"
}

extract_archive() {
	local archive="$1" target="$2" root="$3"
	# Only materialize the selected binaries in tmpfs. The other targets
	# and the Xray source bundle are for distribution, not installation.
	tar -xzf "$archive" -C "$root" \
		zakop/install.sh zakop/upgrade.sh zakop/uninstall.sh \
		zakop/zakop-version.txt zakop/zakop-build-flavor.txt \
		zakop/files "zakop/bin/$target" || return 1
	[ -x "$root/zakop/bin/$target/zakopd" ] || return 1
	BUILD_FLAVOR="$(cat "$root/zakop/zakop-build-flavor.txt")" || return 1
	case "$BUILD_FLAVOR" in
		xray|network-debug) [ -s "$root/zakop/bin/$target/xray.sha256" ] ;;
		*) return 1 ;;
	esac
}

matches_sha256() {
	local actual
	[ -f "$1" ] || return 1
	actual="$(sha256sum "$1")" || return 1
	[ "${actual%% *}" = "$2" ]
}

prepare_xray_core() {
	local target="$1" raw_sum gz_sum extra tag base asset compressed
	local bin="$WORK_DIR/bin/$target/xray"
	local via="${ZAKOP_UPDATE_VIA:-}" outbound="${ZAKOP_UPDATE_OUTBOUND:-}"
	need_cmd sha256sum
	read -r raw_sum gz_sum extra < "$bin.sha256" || die "missing Xray checksums"
	case "$raw_sum$gz_sum$extra" in *[!0-9a-f]*) die "invalid Xray checksums" ;; esac
	[ "${#raw_sum}" -eq 64 ] && [ "${#gz_sum}" -eq 64 ] && [ -z "$extra" ] || die "invalid Xray checksums"
	if [ -x "$MANAGED_XRAY" ] && matches_sha256 "$MANAGED_XRAY" "$raw_sum"; then
		log "reusing verified Xray for $target"
		XRAY_BIN="$MANAGED_XRAY"
		return 0
	fi

	if [ ! -f "$bin" ]; then
		need_cmd zcat
		asset="zakop-xray-$target.gz"
		if [ -n "$LOCAL_ARCHIVE" ] && [ -f "$(dirname "$LOCAL_ARCHIVE")/$asset" ]; then
			compressed="$(dirname "$LOCAL_ARCHIVE")/$asset"
			log "using local $asset"
		else
			tag="$(cat "$WORK_DIR/zakop-version.txt")"
			case "$tag" in *-xray) tag="${tag%-xray}" ;; *) die "missing Xray release tag" ;; esac
			[ "${BUILD_FLAVOR:-}" != network-debug ] || tag="${tag%-network-debug}"
			case "$tag" in ""|.|..|*[!A-Za-z0-9._-]*) die "invalid Xray release tag" ;; esac
			base="${ZAKOP_XRAY_BASE_URL:-https://github.com/elllkere/zakop/releases/download/$tag}"
			compressed="$WORK_DIR/$asset"
			log "downloading $asset for $tag"
			# v2.5 passes --local and an expected version for proxied
			# upgrades, but does not export its UCI route to this script.
			if [ -n "${ZAKOP_EXPECT_VERSION:-}" ] && [ -n "$LOCAL_ARCHIVE" ]; then
				[ -n "$via" ] || via="$(uci -q get zakop.main.update_via 2>/dev/null || true)"
				if [ "$via" = proxy ] && [ -z "$outbound" ]; then
					outbound="$(uci -q get zakop.main.update_outbound 2>/dev/null || true)"
				fi
			fi
			case "${via:-direct}" in
				proxy)
					"${ZAKOP_ZAKOPD_BIN:-/usr/bin/zakopd}" download -url "${base%/}/$asset" \
						-output "$compressed" -via proxy -outbound "$outbound" ||
						die "failed to download Xray through the selected proxy"
					;;
				direct) download "${base%/}/$asset" "$compressed" ;;
				*) die "invalid Xray update route" ;;
			esac
		fi
		matches_sha256 "$compressed" "$gz_sum" || die "Xray download checksum mismatch for $target"
		zcat "$compressed" > "$bin" || die "cannot decompress Xray for $target"
		if [ "$compressed" = "$WORK_DIR/$asset" ]; then rm -f "$compressed"; fi
	fi
	matches_sha256 "$bin" "$raw_sum" || die "Xray binary checksum mismatch for $target"
	chmod 0755 "$bin"
	XRAY_BIN="$bin"
}

download() {
	local url="$1"
	local dest="$2"
	local tmp="$dest.tmp"
	local attempts=""

	rm -f "$tmp"
	if curl_usable; then
		attempts="$attempts curl"
		if curl -fsSL --connect-timeout 10 --max-time 300 "$url" -o "$tmp"; then
			mv "$tmp" "$dest"
			return 0
		fi
		rm -f "$tmp"
	elif command -v curl >/dev/null 2>&1; then
		attempts="$attempts broken-curl"
	fi
	if command -v wget >/dev/null 2>&1; then
		attempts="$attempts wget"
		if wget -T 20 -O "$tmp" "$url"; then
			mv "$tmp" "$dest"
			return 0
		fi
		rm -f "$tmp"
	fi

	die "failed to download $url; attempted:${attempts:- none}"
}

curl_usable() {
	command -v curl >/dev/null 2>&1 || return 1
	curl --version >/dev/null 2>&1
}

check_runtime_curl() {
	if curl_usable; then
		return 0
	fi
	if command -v curl >/dev/null 2>&1; then
		log "warning: /usr/bin/curl is installed but cannot start"
		log "warning: zakop will install using wget where possible, but provider and subscription updates need a working curl"
	else
		log "warning: curl is not installed; provider and subscription updates need curl"
	fi
}

legacy_neto_detected() {
	local path

	for path in \
		/etc/config/neto \
		/etc/init.d/neto \
		/etc/rc.d/S*neto \
		/etc/rc.d/K*neto \
		/usr/bin/netod \
		/usr/libexec/neto \
		/usr/share/neto \
		/usr/share/luci/menu.d/luci-app-neto.json \
		/usr/share/rpcd/acl.d/luci-app-neto.json \
		/www/luci-static/resources/neto \
		/www/luci-static/resources/neto_* \
		/www/luci-static/resources/view/neto \
		/www/luci-static/resources/view/neto_* \
		/etc/neto \
		/var/lib/neto \
		/tmp/neto \
		/tmp/neto-import.txt \
		/tmp/neto-cron.* \
		/tmp/neto-cron-lines.* \
		/tmp/neto-install.* \
		/tmp/neto-upgrade.* \
		/tmp/neto-upgrade-archive.* \
		/tmp/neto-upgrade-text.* \
		/tmp/neto-archive-test.* \
		/tmp/neto-go-cache \
		/tmp/neto-test \
		/tmp/dnsmasq.d/neto.conf \
		/etc/dnsmasq.d/neto.conf
	do
		[ -e "$path" ] || [ -L "$path" ] || continue
		return 0
	done
	if [ -f /etc/crontabs/root ] && grep -Eq \
		'(^# neto subscriptions (begin|end)$|/usr/bin/netod([[:space:]]|$)|/etc/init\.d/neto([[:space:]]|$)|/usr/share/neto(/|[[:space:]]|$))' \
		/etc/crontabs/root; then
		return 0
	fi
	if command -v pidof >/dev/null 2>&1 && pidof netod >/dev/null 2>&1; then
		return 0
	fi
	if command -v nft >/dev/null 2>&1 && nft list table inet neto >/dev/null 2>&1; then
		return 0
	fi
	return 1
}

remove_legacy_neto_cron() {
	local cron_file="/etc/crontabs/root"
	local tmp="/tmp/zakop-legacy-cron.$$"

	[ -f "$cron_file" ] || return 0
	awk '
		$0 == "# neto subscriptions begin" { skip = 1; next }
		$0 == "# neto subscriptions end" { skip = 0; next }
		!skip && $0 ~ /\/usr\/bin\/netod([[:space:]]|$)/ { next }
		!skip && $0 ~ /\/etc\/init\.d\/neto([[:space:]]|$)/ { next }
		!skip && $0 ~ /\/usr\/share\/neto(\/|[[:space:]]|$)/ { next }
		!skip { print }
	' "$cron_file" >"$tmp"
	cat "$tmp" >"$cron_file"
	rm -f "$tmp"
}

prepare_legacy_neto_migration() {

	[ "$LEGACY_NETO_INSTALL" -eq 1 ] || return 0
	log "legacy neto installation detected; migrating it to zakop"

	if [ -x /etc/init.d/neto ]; then
		/etc/init.d/neto stop >/dev/null 2>&1 || true
		/etc/init.d/neto disable >/dev/null 2>&1 || true
	fi
	if command -v killall >/dev/null 2>&1; then
		killall netod >/dev/null 2>&1 || true
	fi
	if command -v nft >/dev/null 2>&1; then
		nft delete table inet neto >/dev/null 2>&1 || true
	fi
	remove_legacy_neto_cron

	mkdir -p "$WORK_DIR"
	mkdir -p /etc/zakop
	if [ -d /etc/neto ]; then
		cp -R /etc/neto/. /etc/zakop/
	fi
	if [ -d /usr/share/neto ]; then
		mkdir -p /usr/share/zakop
		cp -R /usr/share/neto/. /usr/share/zakop/
	fi
	if [ -d /var/lib/neto/providers ]; then
		mkdir -p /etc/zakop/provider-cache
		cp -R /var/lib/neto/providers/. /etc/zakop/provider-cache/
	fi
	if [ ! -f /etc/config/zakop ] && [ -f /etc/config/neto ]; then
		cp /etc/config/neto /etc/config/zakop
	fi
	if [ -f /etc/config/zakop ]; then
		sed -i \
			-e 's#/usr/libexec/neto/#/usr/libexec/zakop/#g' \
			-e 's#/usr/share/neto/#/usr/share/zakop/#g' \
			-e 's#/etc/neto/#/etc/zakop/#g' \
			-e 's#/var/lib/neto/providers/#/etc/zakop/provider-cache/#g' \
			/etc/config/zakop
	fi

	log "legacy configuration and provider data prepared for zakop"
}

cleanup_legacy_neto_installation() {
	local path

	[ "$LEGACY_NETO_INSTALL" -eq 1 ] || return 0
	if command -v killall >/dev/null 2>&1; then
		killall netod >/dev/null 2>&1 || true
	fi
	if command -v nft >/dev/null 2>&1; then
		nft delete table inet neto >/dev/null 2>&1 || true
	fi
	remove_legacy_neto_cron
	rm -f /etc/init.d/neto /etc/rc.d/S*neto /etc/rc.d/K*neto /usr/bin/netod
	rm -rf /usr/libexec/neto /usr/share/neto
	rm -f /usr/share/luci/menu.d/luci-app-neto.json
	rm -f /usr/share/rpcd/acl.d/luci-app-neto.json
	for path in \
		/www/luci-static/resources/neto \
		/www/luci-static/resources/neto_* \
		/www/luci-static/resources/view/neto \
		/www/luci-static/resources/view/neto_*
	do
		if [ -e "$path" ] || [ -L "$path" ]; then
			rm -rf "$path"
		fi
	done
	rm -rf /tmp/neto /var/lib/neto /etc/neto
	rm -f /etc/config/neto
	rm -f /tmp/dnsmasq.d/neto.conf /etc/dnsmasq.d/neto.conf
	rm -f \
		/tmp/neto-import.txt \
		/tmp/neto-cron.* \
		/tmp/neto-cron-lines.* \
		/tmp/neto-upgrade.* \
		/tmp/neto-upgrade-archive.* \
		/tmp/neto-upgrade-text.*
	rm -rf \
		/tmp/neto-install.* \
		/tmp/neto-archive-test.* \
		/tmp/neto-go-cache \
		/tmp/neto-test
	if [ -x /etc/init.d/cron ]; then
		/etc/init.d/cron reload >/dev/null 2>&1 || /etc/init.d/cron restart >/dev/null 2>&1 || true
	fi
	if [ -x /etc/init.d/dnsmasq ]; then
		/etc/init.d/dnsmasq reload >/dev/null 2>&1 || /etc/init.d/dnsmasq restart >/dev/null 2>&1 || true
	fi
	log "legacy neto files removed after successful zakop startup"
}

netmask_to_prefix() {
	echo "$1" | awk -F. '{
		n = 0;
		for (i = 1; i <= 4; i++) {
			v = $i + 0;
			while (v > 0) {
				n += v % 2;
				v = int(v / 2);
			}
		}
		print n;
	}'
}

network_from_ip_prefix() {
	awk -v ip="$1" -v prefix="$2" '
	BEGIN {
		split(ip, o, ".");
		p = prefix + 0;
		if (p < 0 || p > 32 || ip !~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/)
			exit 1;
		for (i = 1; i <= 4; i++) {
			if (o[i] < 0 || o[i] > 255)
				exit 1;
			rem = p - ((i - 1) * 8);
			if (rem >= 8)
				n[i] = o[i] + 0;
			else if (rem <= 0)
				n[i] = 0;
			else {
				block = 2 ^ (8 - rem);
				n[i] = int((o[i] + 0) / block) * block;
			}
		}
		printf "%d.%d.%d.%d/%d\n", n[1], n[2], n[3], n[4], p;
	}'
}

detect_lan_subnet() {
	local ipaddr=""
	local netmask=""
	local prefix=""
	local route=""
	local NETWORK=""
	local PREFIX=""
	local addr=""
	local addr_cidr=""
	local normalized=""

	if command -v ip >/dev/null 2>&1; then
		route="$(ip -4 route show dev br-lan scope link 2>/dev/null | awk '{ print $1; exit }' || true)"
		case "$route" in
			*/*)
				echo "$route"
				return
				;;
		esac
	fi

	if command -v uci >/dev/null 2>&1; then
		ipaddr="$(uci -q get network.lan.ipaddr 2>/dev/null || true)"
		netmask="$(uci -q get network.lan.netmask 2>/dev/null || true)"
		case "$ipaddr" in
			*/*)
				addr="${ipaddr%/*}"
				prefix="${ipaddr##*/}"
				normalized="$(network_from_ip_prefix "$addr" "$prefix" 2>/dev/null || true)"
				echo "${normalized:-$ipaddr}"
				return
				;;
		esac
		if [ -n "$ipaddr" ] && [ -n "$netmask" ]; then
			if command -v ipcalc.sh >/dev/null 2>&1; then
				# shellcheck disable=SC2046
				eval $(ipcalc.sh "$ipaddr" "$netmask" 2>/dev/null || true)
				if [ -n "${NETWORK:-}" ] && [ -n "${PREFIX:-}" ]; then
					echo "$NETWORK/$PREFIX"
					return
				fi
			fi
			prefix="$(netmask_to_prefix "$netmask")"
			if [ -n "$prefix" ]; then
				normalized="$(network_from_ip_prefix "$ipaddr" "$prefix" 2>/dev/null || true)"
				echo "${normalized:-$ipaddr/$prefix}"
				return
			fi
		fi
	fi

	if command -v ip >/dev/null 2>&1; then
		addr_cidr="$(ip -4 addr show dev br-lan 2>/dev/null | awk '/ inet / { print $2; exit }')"
		if [ -n "$addr_cidr" ]; then
			addr="${addr_cidr%/*}"
			prefix="${addr_cidr##*/}"
			normalized="$(network_from_ip_prefix "$addr" "$prefix" 2>/dev/null || true)"
			echo "${normalized:-$addr_cidr}"
		fi
		return
	fi

	echo "192.168.8.0/24"
}

choose_language() {
	local ans

	if [ -n "$LANGUAGE_CHOICE" ]; then
		return 0
	fi
	if [ -t 0 ]; then
		printf "zakop install: install Russian LuCI localization? [y/N] "
		read -r ans || ans=""
		case "$ans" in
			y|Y|yes|YES|Yes|д|Д|да|ДА|Да)
				LANGUAGE_CHOICE="ru"
				;;
			*)
				LANGUAGE_CHOICE="en"
				;;
		esac
	else
		LANGUAGE_CHOICE="en"
	fi
}

configure_language() {
	command -v uci >/dev/null 2>&1 || return 0
	[ "$EXISTING_INSTALL" -eq 0 ] || return 0
	case "$LANGUAGE_CHOICE" in
		ru)
			log "enabling Russian LuCI localization"
			uci set zakop.main.language='ru'
			uci set zakop.main.language_ru_installed='1'
			;;
		*)
			uci set zakop.main.language='en'
			uci set zakop.main.language_ru_installed='0'
			;;
	esac
	uci commit zakop
}

fix_luci_permissions() {
	local path

	for path in \
		/www/luci-static/resources/zakop \
		/www/luci-static/resources/zakop_* \
		/www/luci-static/resources/zakop-assets \
		/www/luci-static/resources/view/zakop \
		/www/luci-static/resources/view/zakop_*
	do
		[ -d "$path" ] && chmod 0755 "$path"
	done
	for path in \
		/www/luci-static/resources/zakop/*.js \
		/www/luci-static/resources/zakop_*/*.js \
		/www/luci-static/resources/zakop-assets/* \
		/www/luci-static/resources/view/zakop/*.js \
		/www/luci-static/resources/view/zakop_*/*.js \
		/usr/share/luci/menu.d/luci-app-zakop.json \
		/usr/share/rpcd/acl.d/luci-app-zakop.json
	do
		[ -f "$path" ] && chmod 0644 "$path"
	done
}

ensure_lan_subnet_config() {
	local subnet

	command -v uci >/dev/null 2>&1 || return 0
	if uci -q get zakop.main.lan_subnet >/dev/null 2>&1; then
		return 0
	fi

	subnet="$(detect_lan_subnet)"
	[ -n "$subnet" ] || subnet="192.168.8.0/24"
	log "setting default lan_subnet $subnet"
	uci add_list zakop.main.lan_subnet="$subnet"
	uci commit zakop
}

remove_luci_assets() {
	local path
	# Remove only zakop-owned LuCI namespaces from previous releases. The archive
	# installs content-versioned paths so the browser requests fresh module URLs.
	for path in \
		/www/luci-static/resources/zakop \
		/www/luci-static/resources/zakop_* \
		/www/luci-static/resources/zakop-assets \
		/www/luci-static/resources/view/zakop \
		/www/luci-static/resources/view/zakop_*
	do
		if [ -d "$path" ]; then rm -rf "$path" || return 1; fi
	done
}

prepare_rollback() {
	local path previous="$INSTALL_ROOT/previous"
	[ "$EXISTING_INSTALL" -eq 1 ] && [ "$LEGACY_NETO_INSTALL" -eq 0 ] || return 0

	# atomic_install replaces the inode. Keep the old binaries on the same
	# filesystem without copying an entire core to the router's tmpfs.
	ROLLBACK_BIN="$(mktemp -d /usr/bin/.zakop-rollback.XXXXXX)"
	ln /usr/bin/zakopd "$ROLLBACK_BIN/zakopd"
	if [ "$XRAY_BIN" != "$MANAGED_XRAY" ] && { [ -e "$MANAGED_XRAY" ] || [ -L "$MANAGED_XRAY" ]; }; then
		ln "$MANAGED_XRAY" "$ROLLBACK_BIN/xray"
	fi
	# Record only files the installer writes. Keep the old versioned LuCI
	# directories separately because their names can change with each build.
	(cd "$WORK_DIR/files" && find etc usr -type f) > "$INSTALL_ROOT/assets"
	printf '%s\n' usr/share/zakop/install.sh usr/share/zakop/upgrade.sh \
		usr/share/zakop/uninstall.sh etc/hotplug.d/iface/95-zakop-debug >> "$INSTALL_ROOT/assets"
	for path in \
		/www/luci-static/resources/zakop /www/luci-static/resources/zakop_* \
		/www/luci-static/resources/zakop-assets /www/luci-static/resources/view/zakop \
		/www/luci-static/resources/view/zakop_*
	do
		[ -d "$path" ] || continue
		printf '%s\n' "${path#/}" >> "$INSTALL_ROOT/assets"
	done
	while IFS= read -r path; do
		[ -e "/$path" ] || [ -L "/$path" ] || continue
		mkdir -p "$previous/${path%/*}"
		cp -a "/$path" "$previous/$path"
	done < "$INSTALL_ROOT/assets"
	if /etc/init.d/zakop enabled >/dev/null 2>&1; then WAS_ENABLED=1; fi
	if /etc/init.d/zakop running >/dev/null 2>&1 || [ -n "$(zakop_service_pids)" ]; then WAS_RUNNING=1; fi
	ROLLBACK_PENDING=1
}

rollback_update() {
	local failed=0 path previous="$INSTALL_ROOT/previous"
	log "update failed; restoring previous zakop installation" >&2
	if [ "$SERVICE_TOUCHED" -eq 1 ]; then
		/etc/init.d/zakop stop >/dev/null 2>&1 || true
	fi
	# Free space occupied by new binaries before restoring smaller files.
	if [ "$XRAY_BIN" != "$MANAGED_XRAY" ]; then
		if [ -e "$ROLLBACK_BIN/xray" ] || [ -L "$ROLLBACK_BIN/xray" ]; then
			if ! [ "$ROLLBACK_BIN/xray" -ef "$MANAGED_XRAY" ]; then
				mv -f "$ROLLBACK_BIN/xray" "$MANAGED_XRAY" || failed=1
			fi
		else
			rm -f "$MANAGED_XRAY" || failed=1
		fi
	fi
	if ! [ "$ROLLBACK_BIN/zakopd" -ef /usr/bin/zakopd ]; then
		mv -f "$ROLLBACK_BIN/zakopd" /usr/bin/zakopd || failed=1
	fi
	remove_luci_assets || failed=1
	while IFS= read -r path; do
		if [ "$path" = etc/config/zakop ]; then
			# Never truncate a working UCI file if flash filled up.
			if ! cmp -s "$previous/$path" "/$path" 2>/dev/null; then
				cp -a "$previous/$path" "/$path.zakop-old.$$" &&
					mv -f "/$path.zakop-old.$$" "/$path" || failed=1
				rm -f "/$path.zakop-old.$$"
			fi
		elif [ -e "$previous/$path" ] || [ -L "$previous/$path" ]; then
			cp -a "$previous/$path" "/$path" || failed=1
		else
			rm -f "/$path" || failed=1
		fi
	done < "$INSTALL_ROOT/assets"
	clear_luci_cache
	[ "$failed" -eq 0 ] || return 1
	if [ "$SERVICE_TOUCHED" -eq 1 ]; then
		if [ "$WAS_ENABLED" -eq 1 ]; then
			/etc/init.d/zakop enable || failed=1
		else
			/etc/init.d/zakop disable || failed=1
		fi
		if [ "$WAS_RUNNING" -eq 1 ]; then
			(restart_zakop_safely) || return 1
		fi
	fi
	[ "$failed" -eq 0 ] || return 1
	log "previous zakop installation restored"
}

install_files() {
	local arch="$1"

	[ -x "$WORK_DIR/bin/$arch/zakopd" ] || die "archive does not contain zakopd for $arch"

	mkdir -p /usr/bin /usr/share/zakop /usr/libexec/zakop /etc/config
	atomic_install "$WORK_DIR/bin/$arch/zakopd" /usr/bin/zakopd

	if [ -f /etc/config/zakop ]; then
		rm -f "$WORK_DIR/files/etc/config/zakop"
	fi

	remove_luci_assets
	# Remove an obsolete owned hook when switching archive flavors; a diagnostic
	# archive installs its version again below. No observer remains on downgrade.
	rm -f /etc/hotplug.d/iface/95-zakop-debug
	cp -R "$WORK_DIR/files/." /
	fix_luci_permissions
	chmod 0755 /etc/init.d/zakop
	[ -f /usr/share/zakop/run-xray-log.sh ] && chmod 0755 /usr/share/zakop/run-xray-log.sh
	[ -f /usr/share/zakop/check-version.sh ] && chmod 0755 /usr/share/zakop/check-version.sh
	if [ -d /usr/share/zakop/providers ]; then
		for script in /usr/share/zakop/providers/*.sh; do
			[ -f "$script" ] && chmod 0755 "$script"
		done
	fi

	atomic_install "$WORK_DIR/install.sh" /usr/share/zakop/install.sh
	atomic_install "$WORK_DIR/uninstall.sh" /usr/share/zakop/uninstall.sh
	atomic_install "$WORK_DIR/upgrade.sh" /usr/share/zakop/upgrade.sh

	if [ "$XRAY_BIN" != "$MANAGED_XRAY" ]; then
		atomic_install "$XRAY_BIN" "$MANAGED_XRAY"
	fi

	ensure_lan_subnet_config
	configure_language
}

verify_installed_version() {
	local expected="${ZAKOP_EXPECT_VERSION:-}"
	local archive_expected=""
	local actual=""

	if [ -f "$WORK_DIR/zakop-version.txt" ]; then
		archive_expected="$(sed -n '1{s/[[:space:]]//g;p;}' "$WORK_DIR/zakop-version.txt")"
	fi
	if [ -n "$expected" ] && [ -n "$archive_expected" ] && [ "$expected" != "$archive_expected" ]; then
		die "downloaded archive version $archive_expected does not match requested $expected"
	fi
	[ -n "$expected" ] || expected="$archive_expected"
	actual="$(/usr/bin/zakopd version 2>/dev/null | awk '{ print $2; exit }')"
	[ -n "$actual" ] || die "installed zakopd cannot report its version"
	if [ -n "$expected" ] && [ "$actual" != "$expected" ]; then
		die "installed zakopd version $actual does not match expected $expected"
	fi
	log "verified zakopd $actual"
}

zakop_service_pids() {
	command -v ubus >/dev/null 2>&1 || return 0
	ubus call service list '{"name":"zakop"}' 2>/dev/null |
		sed -n 's/^[[:space:]]*"pid":[[:space:]]*\([0-9][0-9]*\),*$/\1/p'
}

zakop_runtime_ready() {
	local status expected

	status="$(/usr/bin/zakopd status 2>/dev/null || true)"
	for expected in \
		"nft_table: present" \
		"ip_rule: present" \
		"local_route: present" \
		"dns_listener: present" \
		"real_direct_dns_listener: present" \
		"real_proxy_dns_listener: present"
	do
		printf '%s\n' "$status" | grep -Fqx "$expected" || return 1
	done
	printf '%s\n' "$status" | grep -Eq '^fakeip_dns_listener: (present|not_required)$' || return 1
	# No TProxy inbounds are generated until a custom outbound exists.
	printf '%s\n' "$status" | grep -Fqx "tproxy_listener: present" ||
		printf '%s\n' "$status" | grep -Fqx "tproxy_listener: not_required"
}

restart_zakop_safely() {
	local old_pids="" pid="" alive=0 attempts=0 enabled="1"

	old_pids="$(zakop_service_pids || true)"
	/etc/init.d/zakop stop >/dev/null 2>&1 || true

	if [ -n "$old_pids" ]; then
		while [ "$attempts" -lt 10 ]; do
			alive=0
			for pid in $old_pids; do
				if kill -0 "$pid" 2>/dev/null; then
					alive=1
					break
				fi
			done
			[ "$alive" -eq 0 ] && break
			attempts=$((attempts + 1))
			sleep 1
		done
		[ "$alive" -eq 0 ] || die "old zakop processes did not stop; networking was returned to direct mode"
	else
		# Older procd versions may omit instance PIDs from the service response.
		sleep 2
	fi

	if ! /etc/init.d/zakop start; then
		/etc/init.d/zakop stop >/dev/null 2>&1 || true
		die "service failed to start after update; networking was returned to direct mode"
	fi
	enabled="$(uci -q get zakop.main.enabled 2>/dev/null || true)"
	[ -n "$enabled" ] || enabled="1"
	[ "$enabled" = "1" ] || return 0

	attempts=0
	while [ "$attempts" -lt 15 ]; do
		if /etc/init.d/zakop running >/dev/null 2>&1 && zakop_runtime_ready; then
			VERIFIED_STARTS=$((VERIFIED_STARTS + 1))
			log "service restart verified"
			return 0
		fi
		attempts=$((attempts + 1))
		sleep 1
	done

	log "service readiness timed out; current status:"
	/usr/bin/zakopd status >&2 || true
	/etc/init.d/zakop stop >/dev/null 2>&1 || true
	die "service did not become ready after update; networking was returned to direct mode"
}

cleanup_managed_singbox() {
	local old=/usr/libexec/zakop/sing-box exe
	# Disabled installations skip readiness. Keep the old core until a
	# later update verifies both starts. Never follow a configured path.
	[ "$VERIFIED_STARTS" -eq 2 ] || return 0
	if [ ! -L /usr/libexec/zakop ] && [ -f "$old" ] && [ ! -L "$old" ] && [ ! "$old" -ef /usr/bin/sing-box ]; then
		for exe in /proc/[0-9]*/exe; do
			if [ "$old" -ef "$exe" ]; then
				log "keeping managed sing-box while it is in use"
				return 0
			fi
		done
		if rm -f "$old"; then
			log "removed obsolete managed sing-box"
		else
			log "warning: could not remove $old" >&2
		fi
	fi
	# Old runtime JSON may include credentials. Never remove the whole
	# directory: it also holds the live Xray config and FakeDNS snapshots.
	if [ ! -L /tmp/zakop ]; then
		rm -f /tmp/zakop/sing-box.json /tmp/zakop/sing-box.log /tmp/zakop/sing-box-cache.db ||
			log "warning: could not remove old sing-box runtime files" >&2
	fi
}

clear_luci_cache() {
	rm -f /tmp/luci-indexcache /var/run/luci-indexcache
	rm -rf /tmp/luci-modulecache
}

restart_luci_deferred() {
	(
		sleep 2
		if [ -x /etc/init.d/uhttpd ]; then
			/etc/init.d/uhttpd restart || true
		fi
		# rpcd owns the LuCI file.exec process running this installer. Restart it
		# last because procd may terminate this background child together with rpcd.
		if [ -x /etc/init.d/rpcd ]; then
			/etc/init.d/rpcd restart || true
		fi
	) >/dev/null 2>&1 &
}

if [ "$DRY_RUN" -eq 1 ] && [ ! -r /etc/openwrt_release ]; then
	if [ -n "$LOCAL_ARCHIVE" ] && [ ! -f "$LOCAL_ARCHIVE" ]; then
		die "local archive not found: $LOCAL_ARCHIVE"
	fi
	log "dry-run outside OpenWrt/ImmortalWrt; arguments are valid"
	exit 0
fi

[ -r /etc/openwrt_release ] || die "this installer must run on OpenWrt or ImmortalWrt"
. /etc/openwrt_release
if [ -r /etc/os-release ]; then
	. /etc/os-release
fi
is_supported_distro || die "this installer must run on OpenWrt or ImmortalWrt"

ver="$(openwrt_version)"
version_ge "$ver" "23.05" || die "$(distro_id) $ver is unsupported; need 23.05 or newer"

pm="$(detect_pkg_manager)"
arch="$(detect_arch)"
log "detected $(distro_id) $ver, package manager $pm, arch $arch"

if [ -x /usr/bin/zakopd ] && [ -x /etc/init.d/zakop ] && [ -f /etc/config/zakop ]; then
	EXISTING_INSTALL=1
fi
if legacy_neto_detected; then
	LEGACY_NETO_INSTALL=1
	if [ -x /usr/bin/netod ] && [ -x /etc/init.d/neto ] && [ -f /etc/config/neto ]; then
		EXISTING_INSTALL=1
	fi
fi

if [ "$DRY_RUN" -eq 1 ]; then
	dry_log "would install required dependencies with $pm"
	if [ -n "$LOCAL_ARCHIVE" ]; then
		[ -f "$LOCAL_ARCHIVE" ] || die "local archive not found: $LOCAL_ARCHIVE"
		dry_log "would install from local archive $LOCAL_ARCHIVE"
	else
		dry_log "would download $BASE_URL/$ARCHIVE_NAME"
	fi
	if [ -n "$LANGUAGE_CHOICE" ]; then
		dry_log "would configure LuCI language $LANGUAGE_CHOICE"
	else
		dry_log "would ask whether to enable Russian LuCI localization when interactive"
	fi
	dry_log "would install zakopd for $arch and configure dnsmasq/init/LuCI"
	[ "$LEGACY_NETO_INSTALL" -eq 0 ] || dry_log "would migrate the legacy neto config and provider data, then remove old runtime files after startup verification"
	exit 0
fi

if [ "$EXISTING_INSTALL" -eq 0 ]; then
	choose_language
	pkg_update "$pm"
	pkg_install "$pm" \
		luci-base rpcd rpcd-mod-file rpcd-mod-rpcsys ucode \
		nftables-json ip-full ca-bundle curl bind-dig tcpdump \
		kmod-nft-tproxy kmod-nft-socket kmod-nft-nat || die "failed to install required dependencies"

else
	log "existing installation detected; preserving config and skipping package installation"
fi
check_runtime_curl

need_cmd tar
INSTALL_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/zakop-install.XXXXXX")"
WORK_DIR="$INSTALL_ROOT"
if [ -n "$LOCAL_ARCHIVE" ]; then
	[ -f "$LOCAL_ARCHIVE" ] || die "local archive not found: $LOCAL_ARCHIVE"
	archive_path="$LOCAL_ARCHIVE"
else
	archive_path="$WORK_DIR/$ARCHIVE_NAME"
	download "$BASE_URL/$ARCHIVE_NAME" "$archive_path"
fi
extract_archive "$archive_path" "$arch" "$INSTALL_ROOT" || die "failed to unpack zakop for $arch"
WORK_DIR="$INSTALL_ROOT/zakop"
log "selected $BUILD_FLAVOR build for $arch"
prepare_xray_core "$arch"
[ "$("$WORK_DIR/bin/$arch/zakopd" core)" = xray ] &&
	"$XRAY_BIN" version | grep -q ' zakop-' ||
	die "incompatible Xray archive"

prepare_legacy_neto_migration
command -v fw4 >/dev/null 2>&1 || die "firewall4/fw4 is required"
command -v nft >/dev/null 2>&1 || die "nftables is required"
command -v ip >/dev/null 2>&1 || die "ip-full is required"

config_path=/etc/config/zakop
[ -f "$config_path" ] || config_path="$WORK_DIR/files/etc/config/zakop"
if [ "$(uci -q get zakop.main.enabled || true)" != 0 ]; then
	"$WORK_DIR/bin/$arch/zakopd" xray-compile -config "$config_path" -out-dir "$WORK_DIR/preflight" &&
		"$XRAY_BIN" run -test -config "$WORK_DIR/preflight/xray.json" &&
		nft -c -f "$WORK_DIR/preflight/zakop.nft" ||
		die "Xray preflight failed before replacing zakop files"
fi
prepare_rollback
install_files "$arch"
verify_installed_version

SERVICE_TOUCHED=1
/etc/init.d/zakop enable
restart_zakop_safely
if [ "$EXISTING_INSTALL" -eq 1 ]; then
	# The first start replaces the procd instance definitions that were loaded
	# from the previous release. A second clean cycle is intentional: it runs
	# only with the newly installed init script, wrappers, and binaries and
	# matches the manual restart required by older self-updates.
	log "performing final clean service restart after update"
	sleep 2
	restart_zakop_safely
fi
ROLLBACK_PENDING=0
cleanup_managed_singbox
rm -f /usr/share/zakop/run-sing-box-log.sh || log "warning: could not remove old wrapper" >&2
cleanup_legacy_neto_installation

clear_luci_cache
log "installed"
restart_luci_deferred
