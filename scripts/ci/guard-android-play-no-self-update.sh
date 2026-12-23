#!/usr/bin/env bash
#
# ADR-0194 §2.4 (ut-docs#6409): the Google Play build is updated by Google
# Play ONLY. It must never install, update or remove a package itself, in any
# form. The sideload build may (tap-to-install today; with ut-docs#8494 a
# PackageInstaller session with USER_ACTION_NOT_REQUIRED and the permission
# UPDATE_PACKAGES_WITHOUT_USER_ACTION, so an update needs no tap). This guard
# keeps that code where a store build cannot compile it. Static, no SDK:
#
#   1. No install / self-update API or permission in any source set under
#      android/app/src EXCEPT src/sideload and the test source sets (test*,
#      androidTest*): src/main and src/play first, and every other set a store
#      variant can pick up (ttpStub, readerStub, a build-type or variant
#      directory, a set added later). The API is matched in its common forms
#      (PackageInstaller / packageInstaller, ACTION_INSTALL_PACKAGE and its raw
#      "android.intent.action.INSTALL_PACKAGE" string, the UNINSTALL twins); a
#      string built at runtime ("...INSTALL_" + "PACKAGE", a MIME type split
#      across lines) is not seen: PlayBuildHasNoSelfUpdateTest and check-aab.sh
#      are the other fences. Scanned: .kt .java .xml. Comments do not
#      count (KDoc / block / line comments, XML comments; a comment marker
#      inside a string literal is text, not a comment). The one allowed
#      mention is a manifest line that REMOVES a permission
#      (<uses-permission ... tools:node="remove" />): a removal cannot add.
#   2. src/play/AndroidManifest.xml removes each of the four install
#      permissions (belt and braces against a library that merges one in).
#   3. android/app/build.gradle.kts wires src/sideload only into the sideload
#      flavors (arm64, armv7, universal) and their test sets.
#
# The two build-time checks are android/scripts/check-aab.sh (the built
# bundle's manifest) and PlayBuildHasNoSelfUpdateTest (the play classpath).
#
# Usage: guard-android-play-no-self-update.sh [repo-root]
set -euo pipefail
ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"

exec python3 -I - "${ROOT}" <<'PY'
import os, re, sys

root = sys.argv[1]
src = os.path.join(root, "android", "app", "src")
gradle = os.path.join(root, "android", "app", "build.gradle.kts")
fails = []

PERMS = ["REQUEST_INSTALL_PACKAGES", "UPDATE_PACKAGES_WITHOUT_USER_ACTION", "INSTALL_PACKAGES", "DELETE_PACKAGES"]
# name -> pattern. The bare permission names are word-bounded so that
# REQUEST_INSTALL_PACKAGES is not also reported as INSTALL_PACKAGES.
TOKENS = [
    # Also Kotlin's property form (packageManager.packageInstaller).
    ("PackageInstaller", re.compile(r"[Pp]ackageInstaller")),
    # The constant and its raw action string; the uninstall twin too.
    ("ACTION_INSTALL_PACKAGE", re.compile(r"(?:ACTION_|android\.intent\.action\.)(?:UN)?INSTALL_PACKAGE")),
    ("application/vnd.android.package-archive", re.compile(r"application/vnd\.android\.package-archive")),
    ("USER_ACTION_NOT_REQUIRED", re.compile(r"USER_ACTION_NOT_REQUIRED")),
    ("REQUEST_INSTALL_PACKAGES", re.compile(r"REQUEST_INSTALL_PACKAGES")),
    ("UPDATE_PACKAGES_WITHOUT_USER_ACTION", re.compile(r"UPDATE_PACKAGES_WITHOUT_USER_ACTION")),
    ("INSTALL_PACKAGES", re.compile(r"(?<![A-Z_])INSTALL_PACKAGES(?![A-Z_])")),
    ("DELETE_PACKAGES", re.compile(r"(?<![A-Z_])DELETE_PACKAGES(?![A-Z_])")),
]


def blank(s):
    """The same text with everything but newlines replaced by spaces (line numbers survive)."""
    return re.sub(r"[^\n]", " ", s)


def strip_code_comments(t):
    """Kotlin / Java / Gradle: drop // and /* */ comments, keep string literals."""
    out, i, n = [], 0, len(t)
    while i < n:
        if t.startswith('"""', i):
            j = t.find('"""', i + 3)
            j = n if j < 0 else j + 3
            out.append(t[i:j]); i = j
        elif t[i] == '"' or t[i] == "'":
            q, j = t[i], i + 1
            while j < n and t[j] != q and t[j] != "\n":
                j += 2 if t[j] == "\\" else 1
            j = min(j + 1, n)
            out.append(t[i:j]); i = j
        elif t.startswith("//", i):
            j = t.find("\n", i)
            j = n if j < 0 else j
            i = j
        elif t.startswith("/*", i):
            j = t.find("*/", i + 2)
            j = n if j < 0 else j + 2
            out.append(blank(t[i:j])); i = j
        else:
            out.append(t[i]); i += 1
    return "".join(out)


REMOVAL = re.compile(r"<uses-permission\b[^>]*\btools:node=\"remove\"[^>]*/>")


def strip_xml(t):
    t = re.sub(r"<!--.*?-->", lambda m: blank(m.group(0)), t, flags=re.S)
    return REMOVAL.sub(lambda m: blank(m.group(0)), t)


def scan(path, rel):
    try:
        text = open(path, encoding="utf-8", errors="replace").read()
    except OSError as e:
        fails.append(f"{rel}: unreadable ({e})"); return
    code = strip_xml(text) if path.endswith(".xml") else strip_code_comments(text)
    for no, line in enumerate(code.split("\n"), 1):
        for name, pat in TOKENS:
            if pat.search(line):
                fails.append(f"{rel}:{no}: {name} outside android/app/src/sideload")


# --- 1. source sets --------------------------------------------------------
def exempt(name):
    return name == "sideload" or name.startswith("test") or name.startswith("androidTest")


for must in ("main", "play"):
    if not os.path.isdir(os.path.join(src, must)):
        fails.append(f"android/app/src/{must}: missing, nothing to scan (fail closed)")
scanned = 0
if os.path.isdir(src):
    for name in sorted(os.listdir(src)):
        d = os.path.join(src, name)
        if not os.path.isdir(d) or exempt(name):
            continue
        for base, _, files in os.walk(d):
            for f in sorted(files):
                if f.endswith((".kt", ".java", ".xml")):
                    p = os.path.join(base, f)
                    scan(p, os.path.relpath(p, root)); scanned += 1

# --- 2. the play manifest removes every install permission -------------------
pm = os.path.join(src, "play", "AndroidManifest.xml")
if not os.path.isfile(pm):
    fails.append("android/app/src/play/AndroidManifest.xml: missing (it removes the install permissions)")
else:
    t = re.sub(r"<!--.*?-->", "", open(pm, encoding="utf-8").read(), flags=re.S)
    for perm in PERMS:
        if not re.search(r"<uses-permission\s+android:name=\"android\.permission\." + perm + r"\"\s+tools:node=\"remove\"\s*/>", t):
            fails.append(f"android/app/src/play/AndroidManifest.xml: does not remove android.permission.{perm} (tools:node=\"remove\")")

# --- 3. Gradle: src/sideload only in the sideload flavors ----------------------
SIDELOAD_SETS = {"arm64", "armv7", "universal"}
LOOP = re.compile(r"for\s*\(\s*\w+\s+in\s+listOf\(([^)]*)\)")


def set_names(text):
    """Literal source-set names configured by this text (a name built with ${...} is not literal), and a listOf loop."""
    names = [n for n in re.findall(r"(?:getByName|maybeCreate|named|create)\(\s*\"([^\"]+)\"", text) if "$" not in n]
    return names, LOOP.search(text)


def enclosing(lines, i, levels=4):
    """Walk out through the blocks enclosing line i; the first header that names a set (or loops) wins."""
    text = "\n".join(lines[:i])
    depth, pos = 0, len(text) - 1
    while pos >= 0 and levels > 0:
        c = text[pos]
        if c == "}":
            depth += 1
        elif c == "{":
            if depth == 0:
                header = text[text.rfind("\n", 0, pos) + 1:pos]
                names, loop = set_names(header)
                if names or loop:
                    return names, loop
                levels -= 1
            else:
                depth -= 1
        pos -= 1
    return [], None
if not os.path.isfile(gradle):
    fails.append("android/app/build.gradle.kts: missing (cannot prove src/sideload stays out of the store flavors)")
else:
    lines = strip_code_comments(open(gradle, encoding="utf-8").read()).split("\n")
    for i, line in enumerate(lines):
        if not re.search(r"src/(sideload|testSideload)\b", line):
            continue
        # The source set this line configures: named on the line itself, or by
        # the nearest ENCLOSING block (brace depth, not just the nearest line
        # above) that names one or loops over a listOf(...) of names.
        names, loop = set_names(line)
        if not names and not loop:
            names, loop = enclosing(lines, i)
        if loop:
            names += re.findall(r"\"([^\"]+)\"", loop.group(1))
        if not names:
            fails.append(f"android/app/build.gradle.kts:{i+1}: src/sideload is wired in, but not to a named sideload flavor (arm64, armv7, universal)")
            continue
        for nm in names:
            if nm not in SIDELOAD_SETS:
                fails.append(f"android/app/build.gradle.kts:{i+1}: src/sideload is wired into source set \"{nm}\"; only arm64, armv7 and universal may compile it")

if fails:
    print("guard-android-play-no-self-update: the Google Play build must never install or update itself (ADR-0194 §2.4, ut-docs#6409).", file=sys.stderr)
    print("  Install / self-update code and permissions belong in android/app/src/sideload only (no-tap updates, ut-docs#8494, included).", file=sys.stderr)
    for f in fails:
        print("  " + f, file=sys.stderr)
    sys.exit(1)
print(f"guard-android-play-no-self-update: ok ({scanned} files outside src/sideload scanned)")
PY
