package openwrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Use a local fake release with the real upgrade script and core preparation.
// No HTTP requests, package installation or router filesystem are involved.
func TestXrayReleaseUpgrade(t *testing.T) {
	installer := "#!/bin/sh\nset -eu\n" + installerFunctions(t, "die", "log", "need_cmd", "matches_sha256", "prepare_xray_core") + `
[ "$1" = --local ]
[ "$ZAKOP_EXPECT_VERSION" = v2.6.1-xray ]
echo started >> "$fixture/installed"
LOCAL_ARCHIVE=$2
WORK_DIR=$fixture/zakop
MANAGED_XRAY=$fixture/core
download() { curl "$1" -o "$2"; }
prepare_xray_core linux-arm64
cmp "$XRAY_BIN" "$fixture/new-core"
[ "$scenario" != failure ] || die "previous zakop installation restored"
[ "$scenario" = unchanged ] || echo "$ZAKOP_EXPECT_VERSION" > "$fixture/current"
`
	const setup = `
set -eu
mkdir -p zakop/bin/linux-arm64
echo v2.5.0-dirty-xray > current
echo v2.6.1-xray > zakop/zakop-version.txt
echo xray > zakop/zakop-build-flavor.txt
echo new > new-core
chmod +x new-core
gzip -nc new-core > zakop-xray-linux-arm64.gz
raw=$(sha256sum new-core)
gz=$(sha256sum zakop-xray-linux-arm64.gz)
printf '%s %s\n' "${raw%% *}" "${gz%% *}" > zakop/bin/linux-arm64/xray.sha256
case "$scenario" in
	production) echo production > zakop/zakop-build-flavor.txt ;;
	mismatch) echo v2.6.2-xray > zakop/zakop-version.txt ;;
	current) echo v2.6.1-xray > current ;;
	newer) echo v2.10.0-xray > current ;;
	reuse) cp new-core core ;;
	corrupt-core) echo broken > zakop-xray-linux-arm64.gz ;;
	locked) mkdir zakop-xray-upgrade.lock ;;
esac
tar -czf zakop-openwrt-xray.tar.gz zakop
sum=$(sha256sum zakop-openwrt-xray.tar.gz)
echo "v2.6.1-xray ${sum%% *}" > zakop-xray-release.txt
case "$scenario" in
	corrupt) echo broken >> zakop-openwrt-xray.tar.gz ;;
	invalid) echo "v2.7.0-xray ${sum%% *}" >> zakop-xray-release.txt ;;
	missing) rm zakop-xray-release.txt ;;
esac
`
	const downloader = `#!/bin/sh
set -eu
case "${0##*/}" in
	zakopd)
		case "$1" in
			core) [ "$scenario" != unknown ] || exit 1; echo xray; exit ;;
			version) echo "zakopd $(cat "$fixture/current")"; exit ;;
			download) shift ;;
			*) exit 12 ;;
		esac
		;;
	curl) if [ "$1" = --version ]; then [ "$scenario" != wget ]; exit; fi ;;
	wget)
		[ "$scenario" = wget ] || exit 13
		case " $* " in *" -t "*) exit 17 ;; esac ;;
esac
echo "${0##*/} $*" >> "$fixture/requests"
url= out= via= outbound=
while [ "$#" -gt 0 ]; do
	case "$1" in
		-via) via=$2; shift ;;
		-outbound) outbound=$2; shift ;;
		-output|-o|-O) out=$2; shift ;;
		https:*) url=$1 ;;
	esac
	shift
done
if [ "$ZAKOP_UPDATE_VIA" = proxy ]; then
	[ "$via" = proxy ] && [ "$outbound" = pool1 ] || exit 14
fi
case "$url" in
	https://example.test/latest/download/zakop-xray-release.txt|https://example.test/download/v2.6.1/zakop-openwrt-xray.tar.gz) ;;
	https://example.test/download/v2.6.1/zakop-xray-linux-arm64.gz) [ "$scenario" != proxy-error ] || exit 15 ;;
	*) exit 16 ;;
esac
if [ -n "$out" ]; then cp "$fixture/${url##*/}" "$out"; else cat "$fixture/${url##*/}"; fi
`
	for _, tc := range []struct {
		name, arg, want string
		requests        int
		ok              bool
	}{
		{"check", "--check", "status=available", 1, true},
		{"current", "--check", "status=current", 1, true},
		{"newer", "--luci", "no newer", 1, true},
		{"unknown", "--check", "cannot determine", 0, false},
		{"locked", "--luci", "cannot lock", 0, false},
		{"missing", "--check", "unavailable", 1, false},
		{"invalid", "--luci", "invalid Xray release", 1, false},
		{"corrupt", "--luci", "checksum mismatch", 2, false},
		{"production", "--luci", "flavor or version mismatch", 2, false},
		{"mismatch", "--luci", "flavor or version mismatch", 2, false},
		{"wget", "--check", "status=available", 1, true},
		{"direct", "", "verified installed version v2.6.1-xray", 3, true},
		{"proxy", "--luci", "verified installed version v2.6.1-xray", 3, true},
		{"reuse", "--luci", "verified installed version v2.6.1-xray", 2, true},
		{"proxy-error", "--luci", "selected proxy", 3, false},
		{"corrupt-core", "--luci", "checksum mismatch", 3, false},
		{"failure", "--luci", "previous zakop installation restored", 3, false},
		{"unchanged", "--luci", "installed Xray version mismatch", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{"zakopd": downloader, "curl": downloader, "wget": downloader, "zakop/install.sh": installer} {
				file := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(content), 0755); err != nil {
					t.Fatal(err)
				}
			}
			via := "proxy"
			if tc.name == "direct" || tc.name == "wget" {
				via = "direct"
			}
			env := append(os.Environ(), "scenario="+tc.name, "fixture="+dir, "TMPDIR="+dir,
				"PATH="+dir+":"+os.Getenv("PATH"), "ZAKOP_ZAKOPD_BIN="+dir+"/zakopd",
				"ZAKOP_XRAY_RELEASES=https://example.test", "ZAKOP_UPDATE_VIA="+via,
				"ZAKOP_UPDATE_OUTBOUND=pool1", "ZAKOP_UPGRADE_LOG="+dir+"/log")
			cmd := exec.Command("sh", "-c", setup)
			cmd.Dir, cmd.Env = dir, env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("setup: %v %s", err, out)
			}
			cmd = exec.Command("sh", "../../embedded/upgrade.sh", tc.arg)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok || !strings.Contains(string(out), tc.want) {
				t.Fatalf("%v: %s", err, out)
			}
			requests, _ := os.ReadFile(filepath.Join(dir, "requests"))
			if strings.Count(string(requests), "\n") != tc.requests ||
				via == "proxy" && strings.Count(string(requests), "-via proxy -outbound pool1") != tc.requests {
				t.Fatalf("unexpected requests: %s", requests)
			}
			if tc.requests < 3 && tc.name != "reuse" {
				if _, err := os.Stat(filepath.Join(dir, "installed")); !os.IsNotExist(err) {
					t.Fatal("installer ran before successful release validation")
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "zakop-xray-upgrade.lock")); os.IsNotExist(err) == (tc.name == "locked") {
				t.Fatal("wrong lock state after update")
			}
		})
	}
}
