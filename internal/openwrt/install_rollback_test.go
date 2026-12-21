package openwrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestXrayUpdateRollback(t *testing.T) {
	data, err := os.ReadFile("../../embedded/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	// Exercise the real exit trap, installation and both restart cycles. Only
	// redirect absolute system paths to the fixture and stub router services.
	s = s[:strings.Index(s, "usage() {")] +
		s[strings.Index(s, "cleanup() {"):strings.Index(s, "die() {")] +
		installerFunctions(t, "die", "log", "atomic_install", "fix_luci_permissions",
			"remove_luci_assets", "prepare_rollback", "rollback_update", "install_files",
			"verify_installed_version", "restart_zakop_safely", "cleanup_managed_singbox") + `
INSTALL_ROOT=$PWD/tmp
WORK_DIR=$INSTALL_ROOT/zakop
arch=fixture
BUILD_FLAVOR=xray
EXISTING_INSTALL=1
XRAY_BIN=$WORK_DIR/xray
[ "$scenario" != reuse ] || XRAY_BIN=$MANAGED_XRAY
sleep() { :; }
uci() { if [ "$scenario" = disabled ]; then echo 0; else echo 1; fi; }
zakop_service_pids() { :; }
zakop_runtime_ready() { [ "$scenario" != timeout ] || grep -q old /usr/bin/zakopd; }
clear_luci_cache() { :; }
cleanup_legacy_neto_installation() { :; }
configure_language() { :; }
ensure_lan_subnet_config() {
	echo changed > /etc/config/zakop
	if [ "$scenario" = interrupt ]; then kill -TERM $$; fi
}
if [ "$scenario" = snapshot ]; then ln() { return 1; }; fi
` + s[strings.LastIndex(s, "\nprepare_rollback\n"):strings.LastIndex(s, "\nclear_luci_cache\n")]
	s = strings.ReplaceAll(s, "/tmp/zakop/sing-box", "./volatile/sing-box")
	s = regexp.MustCompile(`([[:space:]"=(])/(etc/|usr/|proc/|www/|\$path)`).ReplaceAllString(s, "${1}./${2}")
	s = strings.ReplaceAll(s, "${path#/}", "${path#./}")
	s = strings.ReplaceAll(s, `cp -R "$WORK_DIR/files/." /`+"\n", `cp -R "$WORK_DIR/files/." .`+"\n")
	for _, scenario := range []string{"success", "migrate", "disabled", "symlink", "in-use", "snapshot", "copy", "version", "interrupt", "first", "second", "timeout", "stopped", "reuse", "from-singbox", "restore-failed"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, contents string) {
				t.Helper()
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0755); err != nil {
					t.Fatal(err)
				}
			}
			check := func(name, want string) {
				t.Helper()
				got, err := os.ReadFile(filepath.Join(dir, name))
				if want == "" && os.IsNotExist(err) {
					return
				}
				if err != nil || string(got) != want {
					t.Errorf("%s: got %q (%v), want %q", name, got, err, want)
				}
			}
			const initScript = `
case "$1" in
	enabled|running) test -f "$1" ;;
	enable) echo yes > enabled ;;
	disable) rm -f enabled ;;
	stop) rm -f running ;;
	start)
		echo "$version" >> starts
		if [ "$version" = new ]; then
			case "$scenario" in
				first|stopped|reuse|from-singbox|restore-failed) exit 1 ;;
				second) [ "$(wc -l < starts)" -lt 2 ] || exit 1 ;;
			esac
		elif [ "$scenario" = restore-failed ]; then exit 1; fi
		echo "$version" > running ;;
esac
`
			if scenario != "stopped" {
				write("enabled", "yes\n")
				write("running", "old\n")
			}
			if scenario != "from-singbox" && scenario != "migrate" {
				write("usr/libexec/zakop/xray", "old")
			}
			write("usr/share/zakop/run-sing-box-log.sh", "old wrapper")
			write("usr/bin/sing-box", "system")
			write("volatile/sing-box.json", "old secrets")
			write("volatile/sing-box.log", "old log")
			write("volatile/sing-box-cache.db", "old cache")
			write("volatile/xray.json", "live")
			if scenario == "symlink" {
				if err := os.Symlink("../../bin/sing-box", filepath.Join(dir, "usr/libexec/zakop/sing-box")); err != nil {
					t.Fatal(err)
				}
			} else {
				write("usr/libexec/zakop/sing-box", "managed")
			}
			if scenario == "in-use" {
				write("proc/123/cmdline", "running")
				if err := os.Symlink("../../usr/libexec/zakop/sing-box", filepath.Join(dir, "proc/123/exe")); err != nil {
					t.Fatal(err)
				}
			}
			write("usr/bin/zakopd", "#!/bin/sh\necho zakopd old\n")
			write("etc/init.d/zakop", "#!/bin/sh\nversion=old\n"+initScript)
			write("etc/config/zakop", "old")
			write("etc/zakop/provider-cache/keep", "untouched")
			write("usr/share/zakop/install.sh", "old")
			write("www/luci-static/resources/view/zakop_old/page.js", "old")
			write("tmp/zakop/files/www/luci-static/resources/view/zakop_new/page.js", "new")
			write("tmp/zakop/files/usr/share/zakop/extra", "new")
			write("tmp/zakop/files/usr/share/rpcd/acl.d/luci-app-zakop.json", "new")
			write("tmp/zakop/files/etc/init.d/zakop", "#!/bin/sh\nversion=new\n"+initScript)
			write("tmp/zakop/files/etc/config/zakop", "defaults")
			write("tmp/zakop/bin/fixture/zakopd", "#!/bin/sh\necho zakopd new\n")
			write("tmp/zakop/xray", "new")
			write("tmp/zakop/install.sh", "new")
			write("tmp/zakop/uninstall.sh", "new")
			if scenario != "copy" {
				write("tmp/zakop/upgrade.sh", "new")
			}
			success := scenario == "success" || scenario == "migrate" || scenario == "symlink" || scenario == "disabled" || scenario == "in-use"
			want := "old"
			if success {
				want = "new"
			}
			sh := os.Getenv("ZAKOP_TEST_SHELL")
			if sh == "" {
				sh = "sh"
			}
			cmd := exec.Command(sh, "-c", s)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "scenario="+scenario, "ZAKOP_EXPECT_VERSION=new")
			if scenario == "version" {
				cmd.Env = append(cmd.Env, "ZAKOP_EXPECT_VERSION=mismatch")
			}
			out, err := cmd.CombinedOutput()
			if (err == nil) != success {
				t.Fatalf("exit %v: %s", err, out)
			}
			if scenario == "restore-failed" {
				if !strings.Contains(string(out), "rollback incomplete") {
					t.Fatalf("missing recovery diagnostic: %s", out)
				}
				check("tmp/previous/etc/config/zakop", "old")
				check("running", "")
				return
			}
			if !success && scenario != "snapshot" && !strings.Contains(string(out), "previous zakop installation restored") {
				t.Fatalf("missing rollback: %s", out)
			}
			check("usr/bin/zakopd", "#!/bin/sh\necho zakopd "+want+"\n")
			check("usr/share/zakop/install.sh", want)
			if success {
				check("usr/share/zakop/run-sing-box-log.sh", "")
			} else {
				check("usr/share/zakop/run-sing-box-log.sh", "old wrapper")
			}
			check("usr/bin/sing-box", "system")
			check("volatile/xray.json", "live")
			if success && scenario != "in-use" && scenario != "disabled" {
				check("volatile/sing-box.json", "")
				check("volatile/sing-box.log", "")
				check("volatile/sing-box-cache.db", "")
			} else {
				check("volatile/sing-box.json", "old secrets")
				check("volatile/sing-box.log", "old log")
				check("volatile/sing-box-cache.db", "old cache")
			}
			switch scenario {
			case "success", "migrate":
				check("usr/libexec/zakop/sing-box", "")
			case "symlink":
				check("usr/libexec/zakop/sing-box", "system")
			default:
				check("usr/libexec/zakop/sing-box", "managed")
			}
			check("etc/zakop/provider-cache/keep", "untouched")
			if scenario == "from-singbox" {
				check("usr/libexec/zakop/xray", "")
			} else {
				check("usr/libexec/zakop/xray", want)
			}
			if success {
				check("etc/config/zakop", "changed\n")
				check("starts", "new\nnew\n")
			} else {
				check("etc/config/zakop", "old")
				check("usr/share/zakop/extra", "")
				check("www/luci-static/resources/view/zakop_old/page.js", "old")
				check("www/luci-static/resources/view/zakop_new/page.js", "")
				switch scenario {
				case "snapshot", "version", "interrupt", "copy":
					check("starts", "")
				case "second":
					check("starts", "new\nnew\nold\n")
				case "stopped":
					check("starts", "new\n")
				default:
					check("starts", "new\nold\n")
				}
			}
			if scenario == "stopped" {
				check("enabled", "")
				check("running", "")
			} else {
				check("enabled", "yes\n")
				check("running", want+"\n")
			}
			left, _ := filepath.Glob(filepath.Join(dir, "usr/bin/.zakop-rollback.*"))
			if _, err := os.Stat(filepath.Join(dir, "tmp")); !os.IsNotExist(err) || len(left) > 0 {
				t.Fatalf("backup left after cleanup: %v, %v", err, left)
			}
		})
	}
}
