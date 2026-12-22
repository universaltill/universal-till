package packaging

// Regression guards for the Pi kiosk autostart fixes (ut-docs#6). Three root
// causes were diagnosed live on a field Pi5 (Debian 13/trixie); each has a
// specific line in the packaging scripts that must not regress, because the
// failure mode is a shop's till booting to a black console instead of the POS.
//
// The asserts deliberately operate on NON-COMMENT lines (and, for the unit
// files, only on the extracted heredoc block): the first version of this test
// used whole-file substring checks, and the independent review proved every
// fix could be reverted while a comment mentioning it kept the test green.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func readScript(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(raw)
}

// codeLines returns the script's lines with comments and blanks dropped, so
// an assert can't be satisfied by a mention in a comment.
func codeLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}

func anyLineContains(lines []string, subs ...string) bool {
	for _, l := range lines {
		ok := true
		for _, sub := range subs {
			if !strings.Contains(l, sub) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func shellFunction(t *testing.T, script, name string) string {
	t.Helper()
	start := strings.Index(script, name+"() {")
	if start < 0 {
		t.Fatalf("%s function not found", name)
	}
	end := strings.Index(script[start:], "\n}\n")
	if end < 0 {
		t.Fatalf("%s function is not terminated", name)
	}
	return script[start : start+end+3]
}

func displayManagerGuardResult(t *testing.T, script, id, loadState string) bool {
	t.Helper()
	bin := t.TempDir()
	systemctl := filepath.Join(bin, "systemctl")
	if err := os.WriteFile(systemctl, []byte("#!/bin/sh\nprintf '%s\\n%s\\n' \"$UT_SYSTEMD_ID\" \"$UT_SYSTEMD_LOAD_STATE\"\n"), 0o755); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}
	cmd := exec.Command("sh", "-c", shellFunction(t, script, "has_real_display_manager")+"\nif has_real_display_manager; then exit 0; fi; exit 1")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "UT_SYSTEMD_ID="+id, "UT_SYSTEMD_LOAD_STATE="+loadState)
	return cmd.Run() == nil
}

// heredocBlock extracts the body of the `cat > <path> << EOF ... EOF` (or
// <<'EOF') block that writes the given file, comments stripped.
func heredocBlock(t *testing.T, script, path string) []string {
	t.Helper()
	lines := strings.Split(script, "\n")
	start := -1
	for i, l := range lines {
		if strings.Contains(l, "cat > "+path) && strings.Contains(l, "EOF") {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("no heredoc writing %s found", path)
	}
	var body []string
	for _, l := range lines[start:] {
		if strings.TrimSpace(l) == "EOF" {
			return codeLines(strings.Join(body, "\n"))
		}
		body = append(body, l)
	}
	t.Fatalf("heredoc writing %s never terminated", path)
	return nil
}

func TestKioskServiceCarriesTheProvenTrixieFixes(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	unit := heredocBlock(t, setup, "/etc/systemd/system/unitill-kiosk.service")
	code := codeLines(setup)

	// (2) trixie boots with the active VT on tty7; without chvt 1 cage's
	// logind session never activates and it dies on "Timeout waiting session
	// to become active". The "+" (run as root) is load-bearing: the unit runs
	// as the kiosk user, who cannot switch VTs.
	if !anyLineContains(unit, "ExecStartPre=+/usr/bin/chvt 1") {
		t.Error("unitill-kiosk.service heredoc lost ExecStartPre=+/usr/bin/chvt 1 (as a real line, not a comment)")
	}
	// (3) PAMName=login means a logind session; libseat must be pinned to it
	// or a stray seatd wins and cage dies with "Broken pipe".
	if !anyLineContains(unit, "Environment=LIBSEAT_BACKEND=logind") {
		t.Error("unitill-kiosk.service heredoc lost Environment=LIBSEAT_BACKEND=logind (as a real line, not a comment)")
	}
	// seatd must NOT be installed by this script anymore — its presence is
	// exactly what triggered (3).
	if anyLineContains(code, "apt-get", "install", "seatd") {
		t.Error("unitill-kiosk-setup.sh installs seatd again")
	}
	// chvt comes from kbd; the install must come from a real apt-get line.
	if !anyLineContains(code, "apt-get", "install", "kbd") {
		t.Error("unitill-kiosk-setup.sh: no real apt-get install line provides kbd (chvt)")
	}
	// The first-boot path needs the non-interactive mode's arg parse, not a
	// comment mentioning it.
	if !anyLineContains(code, `"--auto"`, "AUTO=1") && !anyLineContains(code, "--auto)", "AUTO=1") {
		t.Error("unitill-kiosk-setup.sh: the --auto arg parse is gone")
	}
	// A failed kiosk start must not be recorded as success: the marker write
	// exists, and the auto path gates on the service actually being active.
	if !anyLineContains(code, "touch /var/lib/unitill/kiosk-setup-done") {
		t.Error("unitill-kiosk-setup.sh: kiosk-setup-done marker write is gone")
	}
	if !anyLineContains(code, "is-active", "unitill-kiosk") {
		t.Error("unitill-kiosk-setup.sh: --auto no longer verifies the kiosk service became active")
	}
}

// TestPostinstallOwnsWholeInstallTreeForSelfUpdate guards ut-docs#151: a
// fresh .deb install must be self-updatable like every other install shape.
// selfupdate.Supported() requires BOTH /opt/unitill/bin (the binary's dir)
// and /opt/unitill (the server's cwd, per unitill-pos.service's
// WorkingDirectory) writable by the pos service user — narrower chowns of
// just data/items/assets leave both root-owned. The retired
// deploy/raspberry-pi/install.sh covered this with `chown -R pos:pos $DEST`;
// this asserts postinstall.sh carries the same fix, unconditionally (every
// invocation, not just fresh installs — a .deb upgrade re-extracts package
// files as root-owned, so it must reassert every time), for ANY .deb Linux
// install, not gated behind Pi detection.
// chownDepthAt scans script top-to-bottom (skipping comments, blank lines and
// heredoc bodies) tracking shell block nesting depth (if/for/while ... fi/
// done), and reports the depth at which the given exact, standalone code line
// first appears, plus whether it was found at all. Depth 0 means unindented
// AND not nested inside any conditional/loop — a raw substring/byte-offset
// check can't tell "inside an if with no leading whitespace" from genuinely
// unconditional, which is exactly how a prior version of this test passed
// against a fresh-install-only-gated chown (independent review, 2026-08-02).
func chownDepthAt(script, target string) (depth int, found bool) {
	inHeredoc := false
	for _, raw := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(raw)
		if inHeredoc {
			if trimmed == "EOF" {
				inHeredoc = false
			}
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "<<") {
			inHeredoc = true
			continue
		}
		if trimmed == target {
			return depth, true
		}
		for _, f := range strings.Fields(trimmed) {
			switch strings.TrimSuffix(f, ";") {
			case "if", "for", "while":
				depth++
			case "fi", "done":
				depth--
			}
		}
	}
	return 0, false
}

func TestPostinstallOwnsWholeInstallTreeForSelfUpdate(t *testing.T) {
	post := readScript(t, "packaging/scripts/postinstall.sh")

	const chownLine = "chown -R pos:pos /opt/unitill"
	depth, found := chownDepthAt(post, chownLine)
	if !found {
		t.Fatal("postinstall.sh: no exact, standalone `chown -R pos:pos /opt/unitill` code line — a fresh .deb install stays root-owned at /opt/unitill/bin and /opt/unitill, so selfupdate.Supported() is false and Settings→Update has no in-app path (ut-docs#151). (A narrower /opt/unitill/data chown, or the line only inside a comment, does not satisfy this.)")
	}
	if depth != 0 {
		t.Errorf("postinstall.sh: `chown -R pos:pos /opt/unitill` is nested %d level(s) deep inside a conditional/loop — it must run unconditionally, at the top level, on every install AND upgrade, or a .deb upgrade re-roots the tree and self-update breaks again", depth)
	}

	if !strings.Contains(post, `if is_pi_appliance "${1:-}" "${2:-}"; then`) {
		t.Fatal("postinstall.sh: is_pi_appliance gate is gone — test needs updating")
	}
	chownRawIdx := strings.Index(post, "\n"+chownLine+"\n")
	piGateRawIdx := strings.Index(post, `if is_pi_appliance "${1:-}" "${2:-}"; then`)
	if chownRawIdx < 0 || chownRawIdx > piGateRawIdx {
		t.Error("postinstall.sh: chown -R pos:pos /opt/unitill does not precede the is_pi_appliance (fresh-install-only) gate — it must run before any conditional, on every invocation")
	}
}

func TestPostinstallStagesKioskFirstBootOnPiAppliancesOnly(t *testing.T) {
	post := readScript(t, "packaging/scripts/postinstall.sh")
	code := codeLines(post)
	unit := heredocBlock(t, post, "/etc/systemd/system/unitill-kiosk-firstboot.service")

	// (1) the original field bug: a fresh .deb never enabled the kiosk at
	// all. The postinstall must detect a Pi and stage the first-boot setup.
	if !anyLineContains(code, `"Raspberry Pi"`, "/proc/device-tree/model") {
		t.Error("postinstall.sh: Raspberry Pi detection is gone")
	}
	if !anyLineContains(unit, "ExecStart=/usr/lib/unitill/unitill-kiosk-setup --auto") {
		t.Error("postinstall.sh: first-boot unit no longer runs unitill-kiosk-setup --auto")
	}
	// The three review-mandated gates (2026-07-31): fresh installs only,
	// Debian-family only, and never on a box with a display manager.
	if !anyLineContains(code, `[ -z "$2" ]`) {
		t.Error("postinstall.sh: upgrade guard ($2 empty = fresh install) is gone — upgrades would kiosk-ify existing field Pis")
	}
	if !anyLineContains(code, "ID=(debian|raspbian)") {
		t.Error("postinstall.sh: Debian-family os-release gate is gone — Ubuntu-on-Pi would get a snap chromium under cage")
	}
	if !anyLineContains(code, "systemctl show", "--property=Id,LoadState", "display-manager.service") {
		t.Error("postinstall.sh: resolved display-manager gate is gone — a desktop Pi would silently lose its desktop")
	}
	// Retry semantics: a failed first boot (offline shop) must retry rather
	// than dead-ending at a console.
	if !anyLineContains(unit, "Restart=on-failure") {
		t.Error("first-boot unit lost Restart=on-failure — an offline first boot would never retry within the boot")
	}
	// Orphan guard: the unit must not fire against a removed package.
	if !anyLineContains(unit, "ConditionPathExists=/usr/lib/unitill/unitill-kiosk-setup") {
		t.Error("first-boot unit lost its binary-exists condition")
	}
	// Dev boxes need the documented opt-out.
	if !anyLineContains(unit, "ConditionPathExists=!/etc/unitill/no-kiosk") {
		t.Error("first-boot unit lost the /etc/unitill/no-kiosk opt-out condition")
	}
	// The kiosk setup runs apt and therefore must NOT be invoked directly
	// from inside the dpkg transaction — only via the staged unit.
	for _, l := range code {
		if strings.Contains(l, "unitill-kiosk-setup") &&
			!strings.Contains(l, ".service") && !strings.Contains(l, "ExecStart") &&
			!strings.Contains(l, "ConditionPathExists") {
			t.Errorf("postinstall.sh runs unitill-kiosk-setup inside the dpkg transaction: %q", l)
		}
	}
}

func TestKioskDisplayManagerGuardsResolveAliases(t *testing.T) {
	// On the field Pi, display-manager.service was a symlink alias to a
	// target. `systemctl is-enabled` returned success for that alias even
	// though no display-manager service existed, which skipped automatic
	// kiosk setup and made the manual helper fail while stopping it.
	for _, rel := range []string{
		"packaging/scripts/postinstall.sh",
		"packaging/linux/unitill-kiosk-setup.sh",
	} {
		code := codeLines(readScript(t, rel))
		if !anyLineContains(code, "systemctl show", "--property=Id,LoadState", "display-manager.service") {
			t.Errorf("%s: display-manager guard must resolve the canonical systemd unit ID and load state before treating an alias as a desktop manager", rel)
		}
		if !anyLineContains(code, `"$display_manager_load_state"`, "loaded") {
			t.Errorf("%s: display-manager guard must reject a non-loaded service name", rel)
		}
		if !anyLineContains(code, "*.service") {
			t.Errorf("%s: display-manager guard must accept only a resolved service unit, not a target alias", rel)
		}
		if displayManagerGuardResult(t, readScript(t, rel), "graphical.target", "loaded") {
			t.Errorf("%s: a display-manager alias to graphical.target must not be treated as a desktop manager", rel)
		}
		if !displayManagerGuardResult(t, readScript(t, rel), "lightdm.service", "loaded") {
			t.Errorf("%s: a loaded lightdm.service must still be treated as a desktop manager", rel)
		}
		if displayManagerGuardResult(t, readScript(t, rel), "display-manager.service", "not-found") {
			t.Errorf("%s: a non-loaded display-manager service name must not be treated as a desktop manager", rel)
		}
	}
}

func TestRemovalScriptsCleanUpKioskUnits(t *testing.T) {
	pre := codeLines(readScript(t, "packaging/scripts/preremove.sh"))
	post := codeLines(readScript(t, "packaging/scripts/postremove.sh"))

	if !anyLineContains(pre, "disable --now unitill-kiosk.service") {
		t.Error("preremove.sh no longer stops the kiosk — cage would restart-loop against a removed binary")
	}
	if !anyLineContains(pre, "disable --now unitill-kiosk-firstboot.service") {
		t.Error("preremove.sh no longer stops the first-boot unit")
	}
	if !anyLineContains(post, "rm -f /etc/systemd/system/unitill-kiosk.service") {
		t.Error("postremove.sh no longer removes the non-package-owned kiosk units")
	}
	if !anyLineContains(post, "set-default multi-user.target") {
		t.Error("postremove.sh no longer hands the console back to getty on removal")
	}
	// ut-docs#1082: the drop-in directory (e.g. 10-portal.conf, the
	// screencast-portal wiring) is as un-package-owned as the unit files
	// themselves — same class as the ut-docs#257 .bak cleanup this script's
	// own comment cites — and must not survive a removal/purge either.
	if !anyLineContains(post, "rm -rf /etc/systemd/system/unitill-kiosk.service.d") {
		t.Error("postremove.sh does not remove /etc/systemd/system/unitill-kiosk.service.d — a drop-in written there (e.g. by the screencast-portal wiring) survives apt remove/purge")
	}
}

// TestPostremovePurgeCleansSelfUpdateBackups guards ut-docs#257: self-update
// (ut-docs#151) leaves rollback-backup artifacts — internal/selfupdate's
// Apply() renames the running binary to unitill-pos.bak and, if it swapped
// web/ assets, the old web/ dir to web.bak — that a purge never cleaned up,
// so remnants of /opt/unitill survived `apt remove --purge`. Reuses
// chownDepthAt (same reasoning as TestPostinstallOwnsWholeInstallTreeForSelfUpdate:
// a raw substring check can't tell "inside the purge conditional" from
// "unconditional, or sitting in a comment") to require both cleanup lines
// appear nested one level deep — inside `if [ "$1" = "purge" ]; then ... fi`,
// not the script's unconditional top section.
func TestPostremovePurgeCleansSelfUpdateBackups(t *testing.T) {
	post := readScript(t, "packaging/scripts/postremove.sh")

	binDepth, binFound := chownDepthAt(post, "rm -f /opt/unitill/bin/unitill-pos.bak")
	if !binFound {
		t.Fatal("postremove.sh: no `rm -f /opt/unitill/bin/unitill-pos.bak` — a purge leaves the self-update rollback binary backup behind")
	}
	if binDepth != 1 {
		t.Errorf("postremove.sh: unitill-pos.bak cleanup is at depth %d, want 1 (nested inside the purge conditional, not unconditional)", binDepth)
	}

	// ut-docs#2759: the "restart pending" marker selfupdate writes next to
	// the binary is just as un-package-owned as the .bak.
	markDepth, markFound := chownDepthAt(post, "rm -f /opt/unitill/bin/.unitill-update-pending")
	if !markFound {
		t.Fatal("postremove.sh: no `rm -f /opt/unitill/bin/.unitill-update-pending` — a purge leaves the self-update marker behind")
	}
	if markDepth != 1 {
		t.Errorf("postremove.sh: update-marker cleanup is at depth %d, want 1 (inside the purge conditional)", markDepth)
	}

	webDepth, webFound := chownDepthAt(post, "rm -rf /opt/unitill/web.bak")
	if !webFound {
		t.Fatal("postremove.sh: no `rm -rf /opt/unitill/web.bak` — a purge leaves the self-update rollback web/ backup behind")
	}
	if webDepth != 1 {
		t.Errorf("postremove.sh: web.bak cleanup is at depth %d, want 1 (nested inside the purge conditional, not unconditional)", webDepth)
	}
}

func TestPackagingShellScriptsParse(t *testing.T) {
	// postinstall/preremove/postremove run under /bin/sh on the target box;
	// the kiosk setup declares bash. A bashism creeping into the sh scripts
	// fails at install time on a shop's device — catch it in CI instead.
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	for _, rel := range []string{
		"packaging/scripts/postinstall.sh",
		"packaging/scripts/preremove.sh",
		"packaging/scripts/postremove.sh",
	} {
		out, err := exec.Command(shPath, "-n", filepath.Join("..", rel)).CombinedOutput()
		if err != nil {
			t.Errorf("%s does not parse under sh -n: %v\n%s", rel, err, out)
		}
	}
	if bashPath, err := exec.LookPath("bash"); err == nil {
		out, err := exec.Command(bashPath, "-n", filepath.Join("..", "packaging/linux/unitill-kiosk-setup.sh")).CombinedOutput()
		if err != nil {
			t.Errorf("unitill-kiosk-setup.sh does not parse under bash -n: %v\n%s", err, out)
		}
	}
}

// TestKioskLaunchWiresScreencastPortalEnvironment guards ut-docs#395: the
// Wayland screencast portal is D-Bus-activated and does not inherit the
// launch script's environment, so XDG_CURRENT_DESKTOP must be both exported
// AND pushed via dbus-update-activation-environment — exporting alone is not
// enough (proven live: the picker opened with nothing to select even though
// the variable was exported). Uses codeLines/anyLineContains, same as every
// other guard in this file, for the same reason stated in the file header: a
// prior version of the standalone shell guard for this exact fix passed
// while both lines sat inside a comment (independent review, ut-docs#395's
// PR #210) — this Go-level regression test can't be satisfied that way.
func TestKioskLaunchWiresScreencastPortalEnvironment(t *testing.T) {
	code := codeLines(readScript(t, "packaging/linux/unitill-kiosk-launch.sh"))

	if !anyLineContains(code, "export", "XDG_CURRENT_DESKTOP=wlroots") {
		t.Error("unitill-kiosk-launch.sh: XDG_CURRENT_DESKTOP=wlroots is no longer exported as a real code line")
	}
	if !anyLineContains(code, "dbus-update-activation-environment") {
		t.Error("unitill-kiosk-launch.sh: dbus-update-activation-environment call is gone — exporting XDG_CURRENT_DESKTOP alone does not reach the D-Bus-activated portal")
	}
	if !anyLineContains(code, "XDG_CURRENT_DESKTOP", "WAYLAND_DISPLAY") {
		t.Error("unitill-kiosk-launch.sh: dbus-update-activation-environment no longer pushes XDG_CURRENT_DESKTOP/WAYLAND_DISPLAY into the activation environment")
	}
	// The failure mode this fix exists to close is a SILENT one (ut-docs#395:
	// "Auto-started 0 plugins (0 failed)" on an unrelated surface, same
	// silent-failure shape) — the activation call must not send its stderr to
	// /dev/null, so a real failure at least reaches journalctl.
	for _, l := range code {
		if strings.Contains(l, "dbus-update-activation-environment") && strings.Contains(l, "2>/dev/null") {
			t.Error("unitill-kiosk-launch.sh: dbus-update-activation-environment discards stderr — a real failure here leaves zero trace anywhere, the exact silent-failure class ut-docs#395 was filed about")
		}
	}
}

// TestKioskSetupConfiguresScreencastPortal guards the setup-script half of
// ut-docs#395: the portal packages and both config files it depends on.
// Regression coverage the independent review found missing entirely
// (ut-docs#395's PR #210).
func TestKioskSetupConfiguresScreencastPortal(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	code := codeLines(setup)

	// Packages: the portal + wlr backend, plus the pipewire/session-manager
	// and D-Bus pieces the capture stream actually needs at runtime — all
	// listed explicitly (this script always runs --no-install-recommends),
	// not left to chance the way the field devices "happened to" have them.
	if !anyLineContains(code, "apt-get", "install", "xdg-desktop-portal", "xdg-desktop-portal-wlr") {
		t.Error("unitill-kiosk-setup.sh: no real apt-get install line provides xdg-desktop-portal/xdg-desktop-portal-wlr")
	}
	if !anyLineContains(code, "apt-get", "install", "pipewire") {
		t.Error("unitill-kiosk-setup.sh: pipewire is no longer installed — the portal can advertise ScreenCast but stream creation fails without it")
	}
	if !anyLineContains(code, "apt-get", "install", "wireplumber") {
		t.Error("unitill-kiosk-setup.sh: wireplumber (the pipewire session manager) is no longer installed")
	}
	if !anyLineContains(code, "apt-get", "install", "dbus-user-session") {
		t.Error("unitill-kiosk-setup.sh: dbus-user-session is no longer installed — the portal needs a user D-Bus session")
	}
	if !anyLineContains(code, "apt-get", "install", "dbus-bin") {
		t.Error("unitill-kiosk-setup.sh: dbus-bin is no longer installed — dbus-update-activation-environment (called by the launch script) ships in this package on Debian trixie")
	}

	// Ordering: the portal install must not be able to abort the script
	// before Chromium is installed (a screenshot dependency must never be
	// able to leave a till without its POS).
	chromiumIdx := strings.Index(setup, "chromium-browser")
	portalIdx := strings.Index(setup, "xdg-desktop-portal-wlr")
	if chromiumIdx < 0 || portalIdx < 0 || portalIdx < chromiumIdx {
		t.Error("unitill-kiosk-setup.sh: the screencast portal packages must be installed AFTER chromium, not before")
	}
	// And it must not be fatal: a mirror hiccup on this specific package must
	// not `set -e` abort the whole kiosk setup.
	installLineIdx := -1
	for i, l := range strings.Split(setup, "\n") {
		if strings.Contains(l, "xdg-desktop-portal-wlr") && strings.Contains(l, "pipewire") {
			installLineIdx = i
			break
		}
	}
	if installLineIdx < 0 {
		t.Fatal("unitill-kiosk-setup.sh: could not locate the combined portal/pipewire apt-get install line")
	}
	lines := strings.Split(setup, "\n")
	guarded := false
	for i := installLineIdx; i >= 0 && i >= installLineIdx-3; i-- {
		if strings.Contains(lines[i], "if !") || strings.Contains(lines[i], "if ! apt-get") {
			guarded = true
			break
		}
	}
	if !guarded {
		t.Error("unitill-kiosk-setup.sh: the screencast portal apt-get install is not wrapped in a non-fatal `if ! ...; then` guard — a failure here would abort setup before Chromium installs, under set -e")
	}

	// Config files: both live under system-wide /etc paths, never a
	// $KIOSK_USER home directory — a per-user path here previously assumed
	// the account's primary group shared its name, and could abort the
	// entire setup under set -e if it didn't (independent review,
	// ut-docs#395's PR #210).
	portalsConf := heredocBlock(t, setup, "/etc/xdg-desktop-portal/wlroots-portals.conf")
	if !anyLineContains(portalsConf, "org.freedesktop.impl.portal.ScreenCast=wlr") {
		t.Error("wlroots-portals.conf: ScreenCast=wlr preference is gone")
	}
	if !anyLineContains(portalsConf, "org.freedesktop.impl.portal.Screenshot=wlr") {
		t.Error("wlroots-portals.conf: Screenshot=wlr preference is gone")
	}

	wlrConf := heredocBlock(t, setup, "/etc/xdg/xdg-desktop-portal-wlr/config")
	if !anyLineContains(wlrConf, "chooser_type=none") {
		t.Error("xdg-desktop-portal-wlr config: chooser_type=none is gone — a kiosk cannot display a chooser dialog")
	}

	for _, l := range code {
		if strings.Contains(l, "xdg-desktop-portal-wlr/config") && strings.Contains(l, "/home/") {
			t.Error("unitill-kiosk-setup.sh: xdg-desktop-portal-wlr config path is back under a $KIOSK_USER home directory instead of /etc/xdg/xdg-desktop-portal-wlr")
		}
	}
}

func TestStaleX11KioskPathStaysRetired(t *testing.T) {
	// The old deploy/raspberry-pi X11 flow (DISPLAY=:0, desktop autologin)
	// contradicted the shipped Wayland/cage path and misled setup on real
	// devices — it was retired with ut-docs#6. Keep it gone.
	if _, err := os.Stat(filepath.Join("..", "deploy", "raspberry-pi")); !os.IsNotExist(err) {
		t.Error("deploy/raspberry-pi is back — the retired X11 kiosk path must not return")
	}
}

// TestKioskHelpersStayOffPosWritableTree guards ut-docs#255: ut-docs#151 made
// the whole /opt/unitill tree pos-writable (`chown -R pos:pos /opt/unitill`
// in postinstall.sh, required for selfupdate.Supported()). unitill-kiosk-setup
// is root-executed (unitill-kiosk-firstboot.service has no User=, and the
// manual `sudo unitill-kiosk-setup` flow is root too) — if its install/
// reference path is anywhere under /opt/unitill, the pos service user (runs
// the network-facing HTTP server + in-process third-party WASM plugins) can
// plant a script root will execute. unitill-kiosk-launch runs as the kiosk
// user, not root (only unitill-kiosk.service's ExecStartPre=+chvt is root),
// but the same pos-writable exposure still lets pos hand the kiosk session
// an arbitrary script, so it moves too. Asserted as a property
// (not-under-/opt/unitill), not just equality to one literal new path, so a
// future edit landing either script back under /opt/unitill in a different
// exact string still fails this.
func TestKioskHelpersStayOffPosWritableTree(t *testing.T) {
	assertNotUnderOptUnitill := func(t *testing.T, label, path string) {
		t.Helper()
		if path == "" {
			t.Errorf("%s: path not found", label)
			return
		}
		if strings.Contains(path, "/opt/unitill") {
			t.Errorf("%s resolves under /opt/unitill (%s) — that tree is pos-writable (postinstall.sh's chown -R pos:pos /opt/unitill, ut-docs#151), so a root-executed helper must never live there (ut-docs#255)", label, path)
		}
	}

	// nfpm package contents (.goreleaser.yaml): where the .deb installs the
	// two scripts.
	goreleaser, err := os.ReadFile(filepath.Join("..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatalf("read .goreleaser.yaml: %v", err)
	}
	setupDst := nfpmDst(string(goreleaser), "unitill-kiosk-setup.sh")
	launchDst := nfpmDst(string(goreleaser), "unitill-kiosk-launch.sh")
	assertNotUnderOptUnitill(t, ".goreleaser.yaml nfpm dst for unitill-kiosk-setup", setupDst)
	assertNotUnderOptUnitill(t, ".goreleaser.yaml nfpm dst for unitill-kiosk-launch.sh", launchDst)
	// The two scripts are read from the same directory at runtime
	// (unitill-kiosk-setup.sh's `install -D "$(dirname "$0")/unitill-kiosk-launch.sh" ...`)
	// — nfpm shipping them to different directories would make setup fail to
	// find its sibling (independent review finding, ut-docs#255).
	if setupDst != "" && launchDst != "" && filepath.Dir(setupDst) != filepath.Dir(launchDst) {
		t.Errorf("nfpm ships unitill-kiosk-setup to %s but unitill-kiosk-launch.sh to %s — unitill-kiosk-setup.sh looks for its sibling launch script via $(dirname \"$0\"), so they must share a directory", setupDst, launchDst)
	}

	// postinstall.sh's first-boot unit: what it ExecStarts/ConditionPathExists as root.
	post := readScript(t, "packaging/scripts/postinstall.sh")
	unit := heredocBlock(t, post, "/etc/systemd/system/unitill-kiosk-firstboot.service")
	execStart := lineValue(unit, "ExecStart=")
	assertNotUnderOptUnitill(t, "unitill-kiosk-firstboot.service ExecStart", execStart)
	condPath := lineContaining(unit, "ConditionPathExists=", "unitill-kiosk-setup")
	assertNotUnderOptUnitill(t, "unitill-kiosk-firstboot.service ConditionPathExists(unitill-kiosk-setup)", condPath)

	// unitill-kiosk-setup.sh: where it self-installs the launch script, and
	// what the kiosk.service unit it writes ExecStarts as the kiosk user.
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	setupCode := codeLines(setup)
	installDst := ""
	for _, l := range setupCode {
		if strings.HasPrefix(l, "install -D") && strings.Contains(l, "unitill-kiosk-launch") {
			fields := strings.Fields(l)
			installDst = fields[len(fields)-1]
		}
	}
	assertNotUnderOptUnitill(t, "unitill-kiosk-setup.sh install -D destination for unitill-kiosk-launch", installDst)

	kioskUnit := heredocBlock(t, setup, "/etc/systemd/system/unitill-kiosk.service")
	execStartCmd := lineValue(kioskUnit, "ExecStart=")
	assertNotUnderOptUnitill(t, "unitill-kiosk.service ExecStart", execStartCmd)
	// The unit ExecStarts the exact path unitill-kiosk-setup.sh just
	// installed the launch script to — a mismatch here means cage starts
	// against a path nothing was ever copied to (independent review
	// finding, ut-docs#255: verified live with a deliberately mismatched
	// pair, and the individual not-under-/opt/unitill checks above stayed
	// green against it).
	execStartFields := strings.Fields(execStartCmd)
	execStartTarget := ""
	if len(execStartFields) > 0 {
		execStartTarget = execStartFields[len(execStartFields)-1]
	}
	if installDst != "" && execStartTarget != "" && installDst != execStartTarget {
		t.Errorf("unitill-kiosk-setup.sh installs the launch script to %s but unitill-kiosk.service ExecStarts %s", installDst, execStartTarget)
	}
}

// TestUninstallerStaysOffPosWritableTree extends the ut-docs#255 guard above
// to unitill-uninstall (ut-docs#1083, review finding): it's root-executed
// (stops the service, calls apt-get) exactly like the kiosk scripts, so the
// same pos→root escalation applies if it ever lands under /opt/unitill.
// Written as a property, not a literal-path snapshot, so a future edit
// putting it back under /opt/unitill in some new form still fails this.
func TestUninstallerStaysOffPosWritableTree(t *testing.T) {
	assertNotUnderOptUnitill := func(t *testing.T, label, path string) {
		t.Helper()
		if path == "" {
			t.Errorf("%s: path not found", label)
			return
		}
		if strings.Contains(path, "/opt/unitill") {
			t.Errorf("%s resolves under /opt/unitill (%s) — that tree is pos-writable (postinstall.sh's chown -R pos:pos /opt/unitill, ut-docs#151), so a root-executed helper must never live there (ut-docs#255)", label, path)
		}
	}

	goreleaser, err := os.ReadFile(filepath.Join("..", ".goreleaser.yaml"))
	if err != nil {
		t.Fatalf("read .goreleaser.yaml: %v", err)
	}
	nfpmDstPath := nfpmDst(string(goreleaser), "unitill-uninstall")
	assertNotUnderOptUnitill(t, ".goreleaser.yaml nfpm dst for unitill-uninstall", nfpmDstPath)
	// Also must not be auto-placed via nfpm's ids/bindir mechanism — that's
	// exactly how the first draft of this shipped it under /opt/unitill/bin.
	if strings.Contains(string(goreleaser), "ids: [linux, uninstall]") {
		t.Error(".goreleaser.yaml: nfpm deb still lists 'uninstall' in ids — that auto-places the binary in bindir (/opt/unitill/bin), reopening the pos→root escalation this test guards against")
	}

	post := readScript(t, "packaging/scripts/postinstall.sh")
	postCode := codeLines(post)
	var symlinkSrc, symlinkDst string
	for _, l := range postCode {
		if strings.HasPrefix(l, "ln -sfn") && strings.Contains(l, "unitill-uninstall") {
			fields := strings.Fields(l)
			if len(fields) >= 4 {
				symlinkSrc, symlinkDst = fields[len(fields)-2], fields[len(fields)-1]
			}
		}
	}
	assertNotUnderOptUnitill(t, "postinstall.sh unitill-uninstall symlink source", symlinkSrc)
	if symlinkDst != "" && strings.HasPrefix(symlinkDst, "/usr/local/") {
		t.Errorf("postinstall.sh symlinks unitill-uninstall onto PATH at %s — Debian Policy §9.1.2 reserves /usr/local for the local admin, not packages", symlinkDst)
	}
	// The symlink must point at exactly what nfpm actually shipped, or
	// `unitill-uninstall` on PATH resolves to nothing.
	if nfpmDstPath != "" && symlinkSrc != "" && nfpmDstPath != symlinkSrc {
		t.Errorf("nfpm ships unitill-uninstall to %s but postinstall.sh symlinks from %s", nfpmDstPath, symlinkSrc)
	}
}

// TestPostinstallMigratesStaleKioskUnitsFromBeforeUsrLibMove guards the
// upgrade path for ut-docs#255. unitill-kiosk-firstboot.service and
// unitill-kiosk.service are NOT dpkg-managed (both written by heredoc at
// install/setup time, not shipped as package `contents:`), so moving the
// scripts' *package* install path alone (the fix above) does nothing for a
// box that installed/set up its kiosk before this package version — its
// on-disk unit files still say /opt/unitill/bin, and dpkg upgrading the
// package to the new nfpm dst does not touch them. Concretely, on such a
// box: the pos->root path this ticket exists to close still exists (the
// stale firstboot unit's ConditionPathExists/ExecStart still point at
// /opt/unitill/bin/unitill-kiosk-setup, which chown -R pos:pos /opt/unitill
// still makes pos-writable every invocation), and a box whose kiosk was
// already set up loses its kiosk launcher entirely once nfpm stops shipping
// anything at the old /opt/unitill/bin/unitill-kiosk-launch.sh path
// (independent review finding, ut-docs#255). This asserts postinstall.sh
// migrates both stale units in place, unconditionally (every invocation,
// not gated behind the fresh-install-only is_pi_appliance check) — same
// "runs on every invocation, not just fresh installs" property the existing
// chown assertion above already requires of itself.
func TestPostinstallMigratesStaleKioskUnitsFromBeforeUsrLibMove(t *testing.T) {
	post := readScript(t, "packaging/scripts/postinstall.sh")
	code := codeLines(post)

	if !anyLineContains(code, "unitill-kiosk-firstboot.service", "sed", "/opt/unitill/bin/unitill-kiosk-setup", "/usr/lib/unitill/unitill-kiosk-setup") {
		t.Error("postinstall.sh: no in-place rewrite of a stale unitill-kiosk-firstboot.service's /opt/unitill/bin/unitill-kiosk-setup reference to /usr/lib/unitill/unitill-kiosk-setup — a box that installed before ut-docs#255 keeps the pos->root path open after upgrading")
	}
	if !anyLineContains(code, "unitill-kiosk.service", "sed", "/opt/unitill/bin/unitill-kiosk-launch", "/usr/lib/unitill/unitill-kiosk-launch") {
		t.Error("postinstall.sh: no in-place rewrite of a stale unitill-kiosk.service's /opt/unitill/bin/unitill-kiosk-launch reference to /usr/lib/unitill/unitill-kiosk-launch")
	}
	if !anyLineContains(code, "cp", "/opt/unitill/bin/unitill-kiosk-launch", "/usr/lib/unitill/unitill-kiosk-launch") {
		t.Error("postinstall.sh: repoints unitill-kiosk.service at /usr/lib/unitill/unitill-kiosk-launch without ever copying the already-installed launch script there — an already-kiosked Pi's launcher would reference a path nothing put a file at")
	}

	// Must run on every invocation, not just fresh installs — same property
	// the chown -R pos:pos /opt/unitill assertion above already enforces on
	// itself, and for the same reason: an upgrade must self-heal.
	migrationRawIdx := strings.Index(post, "/opt/unitill/bin/unitill-kiosk-setup")
	// The first mention of this literal in the (fixed) script is inside a
	// comment above the chown line explaining why the split exists; skip
	// past any comment lines to find the first CODE line that mentions it.
	migrationCodeIdx := -1
	for _, l := range code {
		if strings.Contains(l, "/opt/unitill/bin/unitill-kiosk-setup") {
			migrationCodeIdx = strings.Index(post, l)
			break
		}
	}
	if migrationRawIdx < 0 || migrationCodeIdx < 0 {
		t.Fatal("postinstall.sh: no migration code line references /opt/unitill/bin/unitill-kiosk-setup at all")
	}
	piGateRawIdx := strings.Index(post, `if is_pi_appliance "${1:-}" "${2:-}"; then`)
	if piGateRawIdx < 0 {
		t.Fatal("postinstall.sh: is_pi_appliance gate is gone — test needs updating")
	}
	if migrationCodeIdx > piGateRawIdx {
		t.Error("postinstall.sh: the stale-unit migration is positioned after the is_pi_appliance (fresh-install-only) gate — it must run unconditionally, before any conditional, on every invocation, or upgrades on non-Pi-appliance boxes (any plain Debian .deb install) never get migrated")
	}
}

// nfpmDst returns the `dst:` value of the nfpm (`.deb`) contents entry whose
// `src:` ends with the given filename. Tolerates the `- src: ...` list-item
// form. Scoped to start after the `nfpms:` key — the same two scripts also
// appear (under different, irrelevant dst paths) in the plain tar.gz
// `archives:` section earlier in the file, which has no root/pos split and
// must not be matched here.
func nfpmDst(yaml, srcSuffix string) string {
	if idx := strings.Index(yaml, "\nnfpms:"); idx >= 0 {
		yaml = yaml[idx:]
	}
	lines := strings.Split(yaml, "\n")
	for i, l := range lines {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "-"))
		trimmed = strings.TrimSpace(trimmed)
		// A templated src (e.g. "dist/.../{{ .Arch }}/unitill-uninstall")
		// is YAML-quoted, so the raw line ends in `"` — strip it before the
		// suffix match, or a quoted src never matches its own suffix.
		trimmed = strings.TrimSuffix(trimmed, `"`)
		if strings.HasPrefix(trimmed, "src:") && strings.HasSuffix(trimmed, srcSuffix) {
			for _, next := range lines[i+1:] {
				nt := strings.TrimSpace(next)
				if strings.HasPrefix(nt, "dst:") {
					return strings.TrimSpace(strings.TrimPrefix(nt, "dst:"))
				}
				if strings.HasPrefix(nt, "src:") || strings.HasPrefix(strings.TrimPrefix(nt, "- "), "src:") {
					break
				}
			}
		}
	}
	return ""
}

// lineValue returns the value after the first code line starting with
// prefix (e.g. "ExecStart=/usr/lib/unitill/x" for prefix "ExecStart=").
func lineValue(lines []string, prefix string) string {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return strings.TrimPrefix(l, prefix)
		}
	}
	return ""
}

// lineContaining returns the value after prefix on the first code line that
// starts with prefix AND contains sub — for picking one specific
// ConditionPathExists= line out of several on the same unit.
func lineContaining(lines []string, prefix, sub string) string {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) && strings.Contains(l, sub) {
			return strings.TrimPrefix(l, prefix)
		}
	}
	return ""
}

// TestKioskSetupInstallsScopedSudoersGrant covers ut-docs#883's security
// surface: unitill-pos runs as the unprivileged `pos` user (unitill-
// pos.service, User=pos) with no standing permission to enable/disable/
// start/stop any systemd unit — the Settings window-mode toggle needs
// exactly four narrowly-scoped NOPASSWD calls against unitill-kiosk.service,
// no other unit, no wildcard (the ecosystem's security-first rule: smallest
// privilege that works). This must be validated with `visudo -c` before
// being left in place — a malformed drop-in left on disk can silently lock
// out ALL sudo on the box, not just this grant. Independent review (F2):
// written to a DOT-PREFIXED temp file inside /etc/sudoers.d first (sudo's
// own directory scan skips dotfiles, so it's inert even before validation),
// then `install`ed under its real name only once `visudo -c` passes — the
// real drop-in path is never live in a possibly-broken state.
func TestKioskSetupInstallsScopedSudoersGrant(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	code := codeLines(setup)
	// The heredoc now writes to the mktemp'd $TMP_SUDOERS, not the final
	// path directly (F2) — heredocBlock matches on the literal "cat > "+arg
	// text in the script, so pass the exact shell expression used there.
	grant := heredocBlock(t, setup, `"$TMP_SUDOERS"`)

	if !anyLineContains(grant, "pos ALL=", "NOPASSWD:") {
		t.Fatalf("sudoers drop-in does not grant pos a NOPASSWD rule: %v", grant)
	}
	// The systemctl binary is resolved dynamically (command -v), not
	// hardcoded — assert each verb+service pair appears, and separately
	// that its line actually invokes something systemctl-shaped (matches a
	// literal "systemctl" or a resolver variable like "SYSTEMCTL_BIN").
	for _, verb := range []string{"enable", "disable", "start", "stop"} {
		want := verb + " unitill-kiosk.service"
		found := false
		for _, l := range grant {
			if strings.Contains(l, want) && strings.Contains(strings.ToLower(l), "systemctl") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("sudoers drop-in missing a systemctl %s unitill-kiosk.service command: %v", verb, grant)
		}
	}
	// No wildcard anywhere in the grant (a bare "*" or a command with no
	// service name would widen this far past the four exact calls above).
	if anyLineContains(grant, "*") {
		t.Errorf("sudoers drop-in must not contain a wildcard: %v", grant)
	}
	// Every command line naming systemctl pins it to unitill-kiosk.service —
	// never a bare `systemctl enable` with no unit.
	for _, l := range grant {
		if strings.Contains(strings.ToLower(l), "systemctl") && !strings.Contains(l, "unitill-kiosk.service") {
			t.Errorf("sudoers grant line mentions systemctl without pinning it to unitill-kiosk.service: %q", l)
		}
	}

	// F2: the temp file lives INSIDE /etc/sudoers.d, dot-prefixed (inert to
	// sudo's directory scan before it's validated/installed).
	if !anyLineContains(code, "mktemp", "/etc/sudoers.d/.unitill-kiosk") {
		t.Error("sudoers temp file is not a dot-prefixed mktemp inside /etc/sudoers.d")
	}
	// Validated with visudo -c against the TEMP file specifically, before
	// anything is installed under the real /etc/sudoers.d/unitill-kiosk name.
	// root:root 0440, visudo -c and the atomic same-directory rename all
	// happen in place_sudoers_dropin (TestPlaceSudoersDropin pins its
	// behaviour); the grant must go through it, inside an `if`, so a failure
	// warns instead of aborting under set -e (review 2026-12-21 #2).
	if !anyLineContains(code, "if ! place_sudoers_dropin", `"$TMP_SUDOERS"`, "/etc/sudoers.d/unitill-kiosk \"pos ALL=", "; then") {
		t.Error("the kiosk grant is not placed with `if ! place_sudoers_dropin \"$TMP_SUDOERS\" /etc/sudoers.d/unitill-kiosk; then`")
	}
	if anyLineContains(code, "chmod", "0440", "/etc/sudoers.d/unitill-kiosk") {
		t.Error("sudoers drop-in must not be chmod'd directly at its real path — the validated temp file is renamed onto it (F2)")
	}

	// F3: a failed grant must NOT abort the whole script — the kiosk itself
	// is already fully installed by this point (this block runs after the
	// unit is created/enabled), and this feature is optional on top of it.
	// Scope the check to just this grant's own block (bounded by its own
	// echo header and the next section's "marker" comment) so it can't be
	// satisfied by an unrelated exit 1 elsewhere in the script (e.g. the
	// --auto branch's "kiosk did not become active" check).
	grantStart := strings.Index(setup, "Granting the till service a scoped kiosk-service toggle")
	if grantStart < 0 {
		t.Fatal("could not find the sudoers-grant section header")
	}
	grantEnd := strings.Index(setup[grantStart:], "The marker tells the staged first-boot unit")
	if grantEnd < 0 {
		t.Fatal("could not find the end-of-grant-section marker")
	}
	grantSection := codeLines(setup[grantStart : grantStart+grantEnd])
	if anyLineContains(grantSection, "exit 1") {
		t.Errorf("sudoers-grant section contains exit 1 — a missing/broken grant must warn and continue (kiosk already installed by this point), not abort the whole setup: %v", grantSection)
	}
	if !anyLineContains(grantSection, "rm -f", `"$TMP_SUDOERS"`) {
		t.Error("the failure branch does not clean up the temp sudoers file")
	}
}

// TestKioskSetupGrantRunsAfterKioskServiceIsInstalled covers independent
// review finding F3: the UT_KIOSK/sudoers block must run AFTER the kiosk
// service unit is written+enabled, not before — a box whose kiosk mostly
// worked before ut-docs#883 must still get a working kiosk even if the
// grant step itself hits something unexpected (missing `sudo` package,
// `/etc/sudoers.d` unwritable, a `visudo -c` rejection). Position, not just
// presence, is what this asserts.
func TestKioskSetupGrantRunsAfterKioskServiceIsInstalled(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	kioskEnableIdx := strings.Index(setup, "systemctl enable unitill-kiosk.service")
	if kioskEnableIdx < 0 {
		t.Fatal("could not find `systemctl enable unitill-kiosk.service`")
	}
	grantIdx := strings.Index(setup, "Granting the till service a scoped kiosk-service toggle")
	if grantIdx < 0 {
		t.Fatal("could not find the sudoers-grant section header")
	}
	if grantIdx < kioskEnableIdx {
		t.Fatal("the sudoers-grant block runs BEFORE unitill-kiosk.service is enabled — a failure there would abort setup before the kiosk itself is installed (independent review F3)")
	}
}

// TestKioskSetupMarksUTKioskForThePosProcess covers the other half of
// ut-docs#883: pages.Init wires KioskSystemdWindowController when it sees
// UT_KIOSK=1 in the unitill-pos process's own environment (or, per review
// finding F1, detects the kiosk unit file directly — see
// internal/pages/init_kiosk_detect_test.go for that half), and nothing in
// the packaging previously set UT_KIOSK for the Pi appliance path
// (unitill-pos.service's own Environment= line only carries UT_DATA_DIR).
// Independent review (F8): a systemd drop-in under
// unitill-pos.service.d/, NOT /opt/unitill/pos.env — pos.env is a dpkg
// conffile (packaging/pos.env.example, config|noreplace), and scripting
// edits into it risks a future release's conffile prompt or a
// --force-confnew silently reverting this. A drop-in is root-owned
// throughout (no pos:pos chown needed) and idempotent to overwrite.
func TestKioskSetupMarksUTKioskForThePosProcess(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	code := codeLines(setup)
	dropin := heredocBlock(t, setup, "/etc/systemd/system/unitill-pos.service.d/kiosk.conf")

	if !anyLineContains(dropin, "Environment=UT_KIOSK=1") {
		t.Fatalf("unitill-pos.service.d/kiosk.conf does not set Environment=UT_KIOSK=1: %v", dropin)
	}
	if !anyLineContains(dropin, "[Service]") {
		t.Errorf("unitill-pos.service.d/kiosk.conf is missing its [Service] section header: %v", dropin)
	}
	// pos.env must NOT be used for this — the whole point of F8's fix.
	if anyLineContains(code, "/opt/unitill/pos.env") {
		t.Error("UT_KIOSK is written via /opt/unitill/pos.env (a dpkg conffile) instead of a systemd drop-in — independent review F8")
	}
	if !anyLineContains(code, "install", "-d", "/etc/systemd/system/unitill-pos.service.d") {
		t.Error("the unitill-pos.service.d drop-in directory is never created")
	}
	if !anyLineContains(code, "systemctl", "daemon-reload") {
		t.Error("systemd is never reloaded after the drop-in is written — the new Environment= line would never take effect")
	}
	// A stale unitill-pos process (already running before this script wrote
	// the drop-in) won't pick up the new env var without a restart — the
	// window-mode toggle would otherwise silently stay wired to
	// NoopWindowController until the next reboot (mitigated by the F1
	// unit-file-probe fallback, but the restart still closes the gap for a
	// box whose pos process is already up when this script runs).
	if !anyLineContains(code, "systemctl", "restart", "unitill-pos") {
		t.Error("unitill-pos.service is never restarted after the drop-in is written — an already-running pos process won't pick it up")
	}
}

// TestKioskSetupInstallsScopedPowerOffGrant covers the Power panel's "Turn off
// the device": one NOPASSWD rule for exactly `systemctl poweroff`, in its own
// drop-in (the window-mode grant stays four calls), validated with visudo -c
// before it is installed under its real name.
func TestKioskSetupInstallsScopedPowerOffGrant(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	code := codeLines(setup)
	grant := heredocBlock(t, setup, `"$TMP_POWER"`)
	if len(grant) != 1 || !anyLineContains(grant, "pos ALL=", "NOPASSWD:", "poweroff") {
		t.Fatalf("power drop-in is not exactly one pos NOPASSWD poweroff rule: %v", grant)
	}
	if anyLineContains(grant, "*") || strings.Count(grant[0], "systemctl")+strings.Count(grant[0], "SYSTEMCTL_BIN") != 1 {
		t.Errorf("power grant must name systemctl once, with no wildcard: %v", grant)
	}
	if !anyLineContains(code, "mktemp", "/etc/sudoers.d/.unitill-power") {
		t.Error("power temp file is not a dot-prefixed mktemp inside /etc/sudoers.d")
	}
	if !anyLineContains(code, "if ! place_sudoers_dropin", `"$TMP_POWER"`, "/etc/sudoers.d/unitill-power \"pos ALL=", "; then") {
		t.Error("the power grant is not placed with `if ! place_sudoers_dropin \"$TMP_POWER\" /etc/sudoers.d/unitill-power; then`")
	}
	// Review 2026-12-21 #1: runs as root, never as anyone else, and grants
	// exactly the poweroff verb — nothing may follow it on the line.
	if !strings.Contains(grant[0], "ALL=(root) NOPASSWD:") {
		t.Errorf("power grant must run as (root) only: %q", grant[0])
	}
	if !strings.HasSuffix(grant[0], " poweroff") {
		t.Errorf("power grant must end exactly in \" poweroff\": %q", grant[0])
	}
}

// TestKioskSetupPowerGrantIsOptIn: the poweroff grant ships OFF (owner
// sign-off pending, ut-docs#8118). A default run, including the first-boot
// --auto run, must never place /etc/sudoers.d/unitill-power; only an
// explicit --power-grant does. Runs the script's real argument parsing and
// its real power-grant block with visudo, mktemp, trusted_systemctl and
// place_sudoers_dropin stubbed, and records what would be placed.
func TestKioskSetupPowerGrantIsOptIn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs bash")
	}
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	parse := shellFunction(t, setup, "parse_setup_args")
	i := strings.Index(setup, "# The Power panel's")
	j := strings.Index(setup, "# The marker tells the staged first-boot unit")
	if i < 0 || j < i {
		t.Fatal("power grant block markers not found")
	}
	block := setup[i:j]
	// The run below calls parse_setup_args itself and skips the script
	// between the parse and the block, so pin that nothing there can turn the
	// grant on: POWER_GRANT is assigned only inside parse_setup_args, and the
	// script calls it with exactly its own arguments (review 2026-12-21 S2).
	outside := strings.Replace(setup, parse, "", 1)
	for _, l := range codeLines(outside) {
		if strings.Contains(l, "POWER_GRANT=") {
			t.Errorf("POWER_GRANT assigned outside parse_setup_args: %q", l)
		}
	}
	if !anyLineContains(codeLines(outside), `parse_setup_args "$@"`) {
		t.Error(`the script does not call parse_setup_args "$@"`)
	}
	for _, tc := range []struct {
		args  []string
		place bool
	}{
		{nil, false},
		{[]string{"--auto"}, false},
		{[]string{"--power-grant"}, true},
		{[]string{"--auto", "--power-grant"}, true},
		{[]string{"--power-grant=0"}, false},
		{[]string{"--powergrant"}, false},
	} {
		dir := t.TempDir()
		log := filepath.Join(dir, "placed")
		stubs := `set -euo pipefail
SUDOERS_TMPS=()
visudo() { :; }
trusted_systemctl() { echo /usr/bin/systemctl; }
mktemp() { echo "` + dir + `/.tmp"; }
place_sudoers_dropin() { echo "$2" >> "` + log + `"; }
`
		script := stubs + parse + "\nparse_setup_args \"$@\"\n" + block
		cmd := exec.Command("bash", append([]string{"-c", script, "x"}, tc.args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("args %v: %v\n%s", tc.args, err, out)
		}
		got, _ := os.ReadFile(log)
		placed := strings.Contains(string(got), "/etc/sudoers.d/unitill-power")
		if placed != tc.place {
			t.Errorf("args %v: power grant placed=%v, want %v", tc.args, placed, tc.place)
		}
	}
}

// kioskSetupGrantBlock returns the code lines from the script's start marker
// to its end marker (exclusive).
func kioskSetupGrantBlock(t *testing.T, setup, start, end string) []string {
	t.Helper()
	i := strings.Index(setup, start)
	if i < 0 {
		t.Fatalf("marker %q not found", start)
	}
	j := strings.Index(setup[i:], end)
	if j < 0 {
		t.Fatalf("marker %q not found after %q", end, start)
	}
	return codeLines(setup[i : i+j])
}

// TestKioskSetupSudoersSystemctlIsTrusted (review 2026-12-21 #1): the
// systemctl named in a root NOPASSWD rule is never taken from PATH (a
// writable directory early in root's PATH would make the rule grant that
// file). Only /usr/bin/systemctl or /bin/systemctl, resolved with readlink -f
// to one of those, owned by uid 0 and not group/other-writable; otherwise
// the grant is skipped with a warning, never fatally.
func TestKioskSetupSudoersSystemctlIsTrusted(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	code := codeLines(setup)
	if anyLineContains(code, "command -v systemctl") {
		t.Error("the sudoers grants still resolve systemctl through PATH (command -v systemctl)")
	}
	for _, sec := range []struct{ start, end, tmp string }{
		{"Granting the till service a scoped kiosk-service toggle", "The Power panel's", `"$TMP_SUDOERS"`},
		{"The Power panel's", "The marker tells the staged first-boot unit", `"$TMP_POWER"`},
	} {
		block := kioskSetupGrantBlock(t, setup, sec.start, sec.end)
		if !anyLineContains(block, `SYSTEMCTL_BIN="$(trusted_systemctl || true)"`) {
			t.Errorf("grant %s does not resolve systemctl with trusted_systemctl (non-fatal): %v", sec.tmp, block)
		}
		if !anyLineContains(block, `if [ -z "$SYSTEMCTL_BIN" ]; then`) || !anyLineContains(block, "echo", "skipping", ">&2") {
			t.Errorf("grant %s does not skip with a warning when no trusted systemctl exists", sec.tmp)
		}
		if anyLineContains(block, "exit 1") {
			t.Errorf("grant %s can abort the setup", sec.tmp)
		}
		if !anyLineContains(block, "SUDOERS_TMPS+=(", sec.tmp) {
			t.Errorf("grant %s temp file is not registered for the EXIT trap cleanup", sec.tmp)
		}
		if !anyLineContains(block, "elif", "mktemp /etc/sudoers.d/.unitill-") {
			t.Errorf("grant %s: a failed mktemp must not abort under set -e (use it as an elif condition)", sec.tmp)
		}
	}
	fn := shellFunction(t, setup, "trusted_systemctl")
	for _, want := range []string{"/usr/bin/systemctl", "/bin/systemctl", "readlink -f", "stat -c", "8#022"} {
		if !strings.Contains(fn, want) {
			t.Errorf("trusted_systemctl lacks %q:\n%s", want, fn)
		}
	}
	if strings.Contains(fn, "command -v") || strings.Contains(fn, "PATH") {
		t.Errorf("trusted_systemctl consults PATH:\n%s", fn)
	}
	if !anyLineContains(code, "trap cleanup_sudoers_tmps EXIT") {
		t.Error("no EXIT trap removes a leftover sudoers temp file")
	}
}

// TestTrustedSystemctlBehaviour runs trusted_systemctl against a fake root
// (its optional ROOT and OWNER arguments exist for this test). GNU stat -c
// and readlink -f: Linux only (CI runs it).
func TestTrustedSystemctlBehaviour(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("trusted_systemctl uses GNU stat -c; the setup script only runs on Debian")
	}
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	fn := shellFunction(t, setup, "trusted_systemctl")
	uid := strconv.Itoa(os.Getuid())
	run := func(root, owner string) (string, bool) {
		out, err := exec.Command("bash", "-c", fn+"\ntrusted_systemctl \"$1\" \"$2\"", "x", root, owner).Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	mk := func(t *testing.T, mode os.FileMode) string {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(root, "usr", "bin", "systemctl")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(bin, mode); err != nil {
			t.Fatal(err)
		}
		return root
	}
	root := mk(t, 0o755)
	if got, ok := run(root, uid); !ok || got != filepath.Join(root, "usr", "bin", "systemctl") {
		t.Fatalf("owned, 0755: got %q ok=%v", got, ok)
	}
	if got, ok := run(root, "0"); ok || got != "" {
		t.Errorf("not owned by root must be refused: got %q", got)
	}
	for _, mode := range []os.FileMode{0o775, 0o757} {
		if got, ok := run(mk(t, mode), uid); ok || got != "" {
			t.Errorf("mode %o (group/other-writable) must be refused: got %q", mode, got)
		}
	}
	// /bin/systemctl, a symlink to the real /usr/bin one (merged /usr).
	root = mk(t, 0o755)
	if err := os.Rename(filepath.Join(root, "usr", "bin", "systemctl"), filepath.Join(root, "usr", "bin", "systemctl.real")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "usr", "bin", "systemctl.real"), filepath.Join(root, "bin", "systemctl")); err != nil {
		t.Fatal(err)
	}
	if got, ok := run(root, uid); ok || got != "" {
		t.Errorf("a systemctl resolving outside /usr/bin/systemctl or /bin/systemctl must be refused: got %q", got)
	}
	// A symlink from /usr/bin/systemctl into an attacker directory.
	root = t.TempDir()
	evil := filepath.Join(root, "tmp", "systemctl")
	_ = os.MkdirAll(filepath.Dir(evil), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755)
	if err := os.WriteFile(evil, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evil, filepath.Join(root, "usr", "bin", "systemctl")); err != nil {
		t.Fatal(err)
	}
	if got, ok := run(root, uid); ok || got != "" {
		t.Errorf("a symlink into another directory must be refused: got %q", got)
	}
	// Nothing there at all.
	if got, ok := run(t.TempDir(), uid); ok || got != "" {
		t.Errorf("no systemctl: got %q", got)
	}
}

// TestPlaceSudoersDropin (review 2026-12-21 #2): the validated temp file is
// made root:root 0440, checked with visudo -c, then renamed onto the real
// name with mv -f (same directory: atomic). A visudo rejection leaves the real
// drop-in untouched. chown and visudo are faked; chmod and mv are real.
func TestPlaceSudoersDropin(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	fn := shellFunction(t, setup, "place_sudoers_dropin")
	for _, want := range []string{"chown root:root", "chmod 0440", "visudo -c -f", "mv -f"} {
		if !strings.Contains(fn, want) {
			t.Errorf("place_sudoers_dropin lacks %q:\n%s", want, fn)
		}
	}
	shim := t.TempDir()
	calls := filepath.Join(shim, "calls")
	for name, body := range map[string]string{
		"chown":  "#!/bin/sh\necho \"chown $*\" >> \"" + calls + "\"\n",
		"visudo": "#!/bin/sh\necho \"visudo $*\" >> \"" + calls + "\"\nexit \"${FAKE_VISUDO_EXIT:-0}\"\n",
	} {
		if err := os.WriteFile(filepath.Join(shim, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const rule = "pos ALL=(root) NOPASSWD: /usr/bin/systemctl poweroff"
	placeWith := func(visudoExit, written string) (dir string, err error) {
		dir = t.TempDir()
		tmp := filepath.Join(dir, ".unitill-power.abc")
		if err := os.WriteFile(tmp, []byte(written), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(calls)
		cmd := exec.Command("bash", "-c", "set -euo pipefail\n"+fn+"\nplace_sudoers_dropin \"$1\" \"$2\" \"$3\"", "x", tmp, filepath.Join(dir, "unitill-power"), rule)
		cmd.Env = append(os.Environ(), "PATH="+shim+":"+os.Getenv("PATH"), "FAKE_VISUDO_EXIT="+visudoExit)
		return dir, cmd.Run()
	}
	place := func(visudoExit string) (string, error) { return placeWith(visudoExit, rule+"\n") }
	// Fable re-review S1: visudo -c accepts an empty file and a rule cut
	// right after the systemctl path (which would grant every verb, i.e.
	// root). A failed or short write must never be placed: the temp file must
	// hold exactly the expected rule.
	for name, written := range map[string]string{
		"empty":            "",
		"cut after path":   "pos ALL=(root) NOPASSWD: /usr/bin/systemctl",
		"extra rule":       rule + "\npos ALL=(ALL) NOPASSWD: ALL\n",
		"different action": "pos ALL=(root) NOPASSWD: /usr/bin/systemctl reboot\n",
	} {
		dir, err := placeWith("0", written)
		if err == nil {
			t.Errorf("%s temp file was accepted", name)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "unitill-power")); !os.IsNotExist(statErr) {
			t.Errorf("%s temp file went live", name)
		}
	}
	dir, err := place("0")
	if err != nil {
		t.Fatalf("valid drop-in: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, "unitill-power"))
	if err != nil {
		t.Fatalf("valid drop-in not renamed into place: %v", err)
	}
	if fi.Mode().Perm() != 0o440 {
		t.Errorf("drop-in mode = %o, want 0440", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, ".unitill-power.abc")); !os.IsNotExist(err) {
		t.Error("temp file left behind after a successful rename")
	}
	log, _ := os.ReadFile(calls)
	if !strings.Contains(string(log), "chown root:root") || !strings.Contains(string(log), "visudo -c -f") {
		t.Errorf("chown/visudo not called as expected: %s", log)
	}
	dir, err = place("1")
	if err == nil {
		t.Fatal("a visudo rejection must fail the placement (the caller warns)")
	}
	if _, err := os.Stat(filepath.Join(dir, "unitill-power")); !os.IsNotExist(err) {
		t.Fatal("a drop-in visudo rejected went live")
	}
}

// TestSudoersGrantsAreUndone (review 2026-12-21 #3): the two drop-ins the
// kiosk setup writes are named in its Undo header and removed on uninstall
// (the .deb's postremove and the portable uninstaller).
func TestSudoersGrantsAreUndone(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	header := setup[:strings.Index(setup, "set -euo pipefail")]
	undo := header[strings.Index(header, "# Undo:"):]
	post := codeLines(readScript(t, "packaging/scripts/postremove.sh"))
	portable := codeLines(readScript(t, "packaging/linux/uninstall-unitill.sh"))
	for _, f := range []string{"/etc/sudoers.d/unitill-kiosk", "/etc/sudoers.d/unitill-power"} {
		if !strings.Contains(undo, f) {
			t.Errorf("the setup's Undo header does not mention %s", f)
		}
		if !anyLineContains(post, "rm -f", f) {
			t.Errorf("postremove.sh does not remove %s", f)
		}
		if !anyLineContains(portable, f) {
			t.Errorf("uninstall-unitill.sh does not deal with %s", f)
		}
	}
}

// TestSudoersExpectedRuleMatchesHeredoc (Fable re-review S1): each grant
// passes place_sudoers_dropin the exact line its heredoc writes, so the
// content check compares like with like and cannot drift from the rule.
func TestSudoersExpectedRuleMatchesHeredoc(t *testing.T) {
	setup := readScript(t, "packaging/linux/unitill-kiosk-setup.sh")
	code := codeLines(setup)
	for _, tc := range []struct{ tmp, final string }{
		{`"$TMP_SUDOERS"`, "/etc/sudoers.d/unitill-kiosk"},
		{`"$TMP_POWER"`, "/etc/sudoers.d/unitill-power"},
	} {
		grant := heredocBlock(t, setup, tc.tmp)
		if len(grant) != 1 {
			t.Fatalf("grant %s heredoc is not one line: %v", tc.tmp, grant)
		}
		want := "place_sudoers_dropin " + tc.tmp + " " + tc.final + ` "` + strings.TrimSpace(grant[0]) + `"; then`
		if !anyLineContains(code, want) {
			t.Errorf("grant %s is not placed with its own heredoc line as the expected rule; want a line containing %q", tc.tmp, want)
		}
	}
}
