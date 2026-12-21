package openwrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerSelectsOneTarget(t *testing.T) {
	functions := installerFunctions(t, "detect_arch", "extract_archive")
	targets := map[string]string{
		"x86_64": "linux-amd64", "aarch64": "linux-arm64", "armv7l": "linux-armv7",
		"mips_24kc": "linux-mips-softfloat", "mipsel_24kc": "linux-mipsle-softfloat",
	}
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(dir, "zakop", name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"install.sh", "uninstall.sh", "upgrade.sh", "zakop-version.txt", "files/etc/config/zakop", "source/upstream.tar.gz"} {
		write(name, name)
	}
	for _, target := range targets {
		write("bin/"+target+"/zakopd", target)
		write("bin/"+target+"/xray.sha256", target)
	}
	// Deliberately use the same filename for both flavors.
	archive := filepath.Join(dir, "local.tar.gz")
	for _, flavor := range []string{"network-debug", "xray"} {
		write("zakop-build-flavor.txt", flavor+"\n")
		if out, err := exec.Command("tar", "-czf", archive, "-C", dir, "zakop").CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		for hint, target := range targets {
			t.Run(flavor+"/"+hint, func(t *testing.T) {
				script := functions + `
set -eu
unset ZAKOP_ARCH
collect_arch_hints() { echo "$hint"; }
hint="$1"
extract_archive "$2" "$(detect_arch)" "$3"
[ "$BUILD_FLAVOR" = "$4" ]
[ -f "$3/zakop/files/etc/config/zakop" ]
[ ! -e "$3/zakop/source" ]
[ "$(ls "$3/zakop/bin")" = "$5" ]
[ ! -e "$3/zakop/bin/$5/xray" ]
[ "$(cat "$3/zakop/bin/$5/xray.sha256")" = "$5" ]
`
				if out, err := exec.Command("sh", "-c", script, "test", hint, archive, t.TempDir(), flavor, target).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			})
		}
	}
}

func TestXrayReleaseAssets(t *testing.T) {
	functions := installerFunctions(t, "die", "log", "need_cmd", "matches_sha256", "prepare_xray_core")
	script := functions + `
set -eu
unset ZAKOP_XRAY_BASE_URL ZAKOP_UPDATE_VIA ZAKOP_UPDATE_OUTBOUND ZAKOP_EXPECT_VERSION
cd "$1"
WORK_DIR="$PWD/zakop"
LOCAL_ARCHIVE="$PWD/local.tar.gz"
MANAGED_XRAY="$PWD/installed"
target=linux-arm64
bin="$WORK_DIR/bin/$target/xray"
asset="zakop-xray-$target.gz"
mkdir -p "$WORK_DIR/bin/$target"
printf 'v2.6.1-xray\n' > "$WORK_DIR/zakop-version.txt"
echo expected > fixture
gzip -nc fixture > compressed
raw=$(sha256sum fixture)
gz=$(sha256sum compressed)
printf '%s %s\n' "${raw%% *}" "${gz%% *}" > "$bin.sha256"
download() {
	[ "$2" = "$WORK_DIR/zakop-xray-linux-arm64.gz" ] || exit 21
	[ "$1" = "https://github.com/elllkere/zakop/releases/download/v2.6.1/zakop-xray-linux-arm64.gz" ] || exit 22
	echo download >> requests
	cp compressed "$2"
}
case "$2" in
	legacy-proxy)
		ZAKOP_EXPECT_VERSION=v2.6.1-xray
		ZAKOP_ZAKOPD_BIN=legacy_download
		uci() {
			case "$3" in
				zakop.main.update_via) echo proxy ;;
				zakop.main.update_outbound) echo selected ;;
				*) return 1 ;;
			esac
		}
		legacy_download() {
			[ "$1" = download ] && [ "$6 $7 $8 $9" = "-via proxy -outbound selected" ] || exit 23
			echo proxy >> requests
			cp compressed "$5"
		}
		;;
	debug) BUILD_FLAVOR=network-debug; echo v2.6.1-network-debug-xray > "$WORK_DIR/zakop-version.txt" ;;
	bundled) cp fixture "$bin" ;;
	local) cp compressed "$asset" ;;
	reuse) cp fixture "$MANAGED_XRAY"; chmod +x "$MANAGED_XRAY" ;;
	stale) echo old > "$MANAGED_XRAY"; chmod +x "$MANAGED_XRAY" ;;
	broken-gz) echo corrupt > "$asset" ;;
	broken-bin) echo corrupt > "$bin" ;;
esac
prepare_xray_core "$target"
[ -x "$XRAY_BIN" ]
cmp "$XRAY_BIN" fixture
case "$2" in
	legacy-proxy) [ "$(cat requests)" = proxy ] ;;
	debug|download|stale) [ "$(cat requests)" = download ] ;;
	*) [ ! -e requests ] ;;
esac
case "$2" in
	reuse) [ "$XRAY_BIN" = "$MANAGED_XRAY" ] ;;
	stale) [ "$(cat "$MANAGED_XRAY")" = old ] ;;
	local) [ -s "$asset" ] ;;
esac
`
	for _, mode := range []string{"legacy-proxy", "download", "debug", "local", "bundled", "reuse", "stale", "broken-gz", "broken-bin"} {
		t.Run(mode, func(t *testing.T) {
			out, err := exec.Command("sh", "-c", script, "test", t.TempDir(), mode).CombinedOutput()
			if strings.HasPrefix(mode, "broken-") {
				if err == nil || !strings.Contains(string(out), "checksum mismatch") {
					t.Fatalf("bad checksum handling: %v %s", err, out)
				}
			} else if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}
