#!/usr/bin/env bash
#
# Regression test for guard-android-i18n.sh (ut-docs#5480, ADR-0160 §2):
# a locale MISSING a base key is a non-blocking warning (English-only code
# PRs); orphan keys, resource-type mismatches and placeholder mismatches stay
# blocking. Runs in a throwaway copy (guard-test-sandbox.sh, #4311).
set -euo pipefail

# shellcheck source=scripts/ci/guard-test-sandbox.sh
source "$(dirname "${BASH_SOURCE[0]}")/guard-test-sandbox.sh"
enter_guard_test_sandbox android/app/src/main/res android/i18n
trap 'remove_guard_test_sandbox' EXIT

RES=android/app/src/main/res
META=android/i18n/strings.meta.json
PRISTINE="$(mktemp -d)"
trap 'rm -rf "${PRISTINE}"; remove_guard_test_sandbox' EXIT
cp -r "${RES}" "${PRISTINE}/res"
cp -r android/i18n "${PRISTINE}/i18n"

# English-only code PRs (ADR-0160) leave base keys that no locale has yet
# (Weblate adds them). The cases below assert exact warning counts against a
# fully translated tree, so drop from the throwaway baseline every base
# <string>/<plurals>/<string-array> that any locale lacks.
python3 -I - "${PRISTINE}/res" <<'PY'
import re, sys, glob, os
res = sys.argv[1]
base_p = os.path.join(res, "values", "strings.xml")
base = open(base_p, encoding="utf-8").read()
pat = re.compile(r'[ \t]*<(string|plurals|string-array)\s+name="([^"]+)"[^>]*>.*?</\1>[ \t]*\n?', re.S)
locs = {}
for f in glob.glob(os.path.join(res, "values-*", "strings.xml")):
    locs[f] = set(m.group(2) for m in pat.finditer(open(f, encoding="utf-8").read()))
def keep(m):
    return all(m.group(2) in k for k in locs.values())
open(base_p, "w", encoding="utf-8").write(pat.sub(lambda m: m.group(0) if keep(m) else "", base))
# keep the metadata file in step: drop entries of the keys just dropped
import json
meta_p = os.path.join(os.path.dirname(res), "i18n", "strings.meta.json")
kept = set(m.group(2) for m in pat.finditer(open(base_p, encoding="utf-8").read()))
meta = json.load(open(meta_p, encoding="utf-8"))
meta = {k: v for k, v in meta.items() if k in kept}
open(meta_p, "w", encoding="utf-8").write(json.dumps(meta, indent=2, ensure_ascii=False) + "\n")
PY

FAIL_COUNT=0
OUT=""
RC=0

reset_tree() {
  rm -rf "${RES}"
  cp -r "${PRISTINE}/res" "${RES}"
  rm -rf android/i18n
  cp -r "${PRISTINE}/i18n" android/i18n
}

# meta_edit <python statements acting on dict m> -- edits the sandbox meta
# file as JSON (never sed), so every case stays valid JSON.
meta_edit() {
  python3 -I - "${META}" "$1" <<'PY2'
import json, sys
p, code = sys.argv[1], sys.argv[2]
m = json.load(open(p, encoding="utf-8"))
exec(code)
open(p, "w", encoding="utf-8").write(json.dumps(m, indent=2, ensure_ascii=False) + "\n")
PY2
}

run_guard() {
  RC=0
  OUT="$(bash scripts/ci/guard-android-i18n.sh 2>&1)" || RC=$?
}

# expect <case name> <want rc> [grep pattern ...]
expect() {
  local name="$1" want="$2"
  shift 2
  local ok=1 pat
  if [ "${RC}" -ne "${want}" ]; then ok=0; fi
  for pat in "$@"; do
    if ! grep -qE -- "${pat}" <<<"${OUT}"; then ok=0; fi
  done
  if [ "${ok}" -eq 1 ]; then
    echo "ok   - ${name}"
  else
    echo "FAIL - ${name} (rc=${RC}, want ${want}; patterns: $*)"
    printf '%s\n' "${OUT}" | while IFS= read -r l; do echo "       | $l"; done
    FAIL_COUNT=$((FAIL_COUNT + 1))
  fi
}

# 1. Baseline.
reset_tree
run_guard
expect "baseline passes" 0 "android-i18n guard"
if grep -q "warning" <<<"${OUT}"; then
  echo "FAIL - baseline prints no warning"; FAIL_COUNT=$((FAIL_COUNT + 1))
fi

# 2. Locale lacks a base key -> warning, exit 0.
reset_tree
sed -i '/name="error_bar_action"/d' "${RES}/values-fa/strings.xml"
run_guard
expect "locale missing key is a non-blocking warning" 0 \
  "guard-android-i18n: warning \(non-blocking\): .*values-fa/strings.xml is missing 1 key" \
  "error_bar_action"

# 3. New English key only (the normal code PR) -> one warning per locale.
reset_tree
sed -i 's#</resources>#    <string name="brand_new_key">Hello %1$s</string>\n</resources>#' "${RES}/values/strings.xml"
meta_edit 'm["brand_new_key"] = {"description": "x", "review": "standard", "placeholders": ["a name"]}'
run_guard
expect "base-only new key warns for each locale, exit 0" 0 \
  "values-ar/strings.xml is missing 1 key" \
  "values-fa/strings.xml is missing 1 key" \
  "values-tr/strings.xml is missing 1 key" \
  "3 locale\(s\) incomplete"
if grep -q "keys match" <<<"${OUT}"; then
  echo "FAIL - success line must not claim keys match when warned"; FAIL_COUNT=$((FAIL_COUNT + 1))
fi

# 4. Orphan key stays blocking.
reset_tree
sed -i 's#</resources>#    <string name="stale_key">Old</string>\n</resources>#' "${RES}/values-tr/strings.xml"
run_guard
expect "orphan key blocks" 1 "values-tr/strings.xml has orphan keys" "stale_key"

# 5. string vs plurals type mismatch blocks.
reset_tree
python3 - "${RES}/values-fa/strings.xml" <<'PY'
import re, sys
p = sys.argv[1]
s = open(p, encoding="utf-8").read()
s = re.sub(r'<string name="app_name">.*?</string>',
           '<plurals name="app_name"><item quantity="other">x</item></plurals>', s)
open(p, "w", encoding="utf-8").write(s)
PY
run_guard
expect "string vs plurals type mismatch blocks" 1 "'app_name' is a plural"

# 6. Placeholder dropped in a plain string blocks.
reset_tree
sed -i 's#\(name="status_running">\)[^<]*#\1no placeholder#' "${RES}/values-fa/strings.xml"
run_guard
expect "string placeholder mismatch blocks" 1 "'status_running' has placeholders"

# 7. Plural quantity placeholder mismatch blocks; differing quantity sets ok.
reset_tree
sed -i 's#</resources>#    <plurals name="item_count"><item quantity="one">%1$d item</item><item quantity="other">%1$d items</item></plurals>\n</resources>#' "${RES}/values/strings.xml"
sed -i 's#</resources>#    <plurals name="item_count"><item quantity="one">%1$d x</item><item quantity="other">%1$d y</item><item quantity="few">%1$d z</item></plurals>\n</resources>#' "${RES}/values-ar/strings.xml"
sed -i 's#</resources>#    <plurals name="item_count"><item quantity="other">%1$d x</item></plurals>\n</resources>#' "${RES}/values-fa/strings.xml"
sed -i 's#</resources>#    <plurals name="item_count"><item quantity="other">%1$d x</item></plurals>\n</resources>#' "${RES}/values-tr/strings.xml"
meta_edit 'm["item_count"] = {"description": "x", "review": "standard", "placeholders": ["a count"]}'
run_guard
expect "differing plural quantity sets are fine" 0 "android-i18n guard"
sed -i 's#<item quantity="other">%1$d x</item>#<item quantity="other">x</item>#' "${RES}/values-tr/strings.xml"
run_guard
expect "plural quantity placeholder mismatch blocks" 1 "values-tr/strings.xml's 'item_count' quantity=\"other\""

# 8. Missing in fa does not mask a blocking failure in tr.
reset_tree
sed -i '/name="error_bar_action"/d' "${RES}/values-fa/strings.xml"
sed -i 's#\(name="status_running">\)[^<]*#\1no placeholder#' "${RES}/values-tr/strings.xml"
run_guard
expect "warning plus blocking failure exits 1 and reports both" 1 \
  "warning \(non-blocking\): .*values-fa/strings.xml is missing" \
  "values-tr/strings.xml's 'status_running' has placeholders"

# 9. Non-locale qualifier skipped.
reset_tree
mkdir "${RES}/values-night"
printf '<resources>\n</resources>\n' >"${RES}/values-night/strings.xml"
run_guard
expect "values-night skipped" 0 "skipping non-locale qualifier.*values-night"

# 10. No locale dirs -> exit 0.
reset_tree
rm -rf "${RES}/values-ar" "${RES}/values-fa" "${RES}/values-tr"
run_guard
expect "no locale dirs exits 0" 0 "nothing to check"

# 11. Missing base -> exit 1.
reset_tree
rm -f "${RES}/values/strings.xml"
run_guard
expect "missing base exits 1" 1 "strings.xml missing"

# ---- key metadata (ut-docs#7501) ------------------------------------------
M="android/i18n/strings.meta.json"

# 12. Baseline reports described keys.
reset_tree
run_guard
expect "baseline reports described keys" 0 "key\(s\) described"

# 13. Base key without a metadata entry.
reset_tree
meta_edit 'del m["error_bar_action"]'
run_guard
expect "missing metadata entry blocks" 1 "'error_bar_action' in values/strings.xml has no entry in ${M}"

# 14. Metadata entry for a key that is not in base.
reset_tree
meta_edit 'm["ghost_key"] = {"description": "x", "review": "standard"}'
run_guard
expect "orphan metadata entry blocks" 1 "'ghost_key' is not a key in values/strings.xml"

# 15. Blank / missing description.
reset_tree
meta_edit 'm["external_link_failed"]["description"] = "  "'
run_guard
expect "blank description blocks" 1 "'external_link_failed' needs a non-empty \"description\""
reset_tree
meta_edit 'del m["external_link_failed"]["description"]'
run_guard
expect "missing description blocks" 1 "'external_link_failed' needs a non-empty \"description\""

# 16. Bad review value.
reset_tree
meta_edit 'm["external_link_failed"]["review"] = "maybe"'
run_guard
expect "bad review blocks" 1 "'external_link_failed' \"review\" must be \"legal\" or \"standard\", got \"maybe\""

# 17. Placeholder meanings must match the English placeholders.
reset_tree
meta_edit 'm["status_running"]["placeholders"] = ["a", "b"]'
run_guard
expect "too many placeholder meanings blocks" 1 "has 2 meaning\(s\) but the English text has 1"
reset_tree
meta_edit 'del m["status_running"]["placeholders"]'
run_guard
expect "missing placeholders blocks" 1 "add \"placeholders\""
reset_tree
meta_edit 'm["status_running"]["placeholders"] = [""]'
run_guard
expect "empty placeholder meaning blocks" 1 "must be a list of non-empty meanings"
reset_tree
meta_edit 'm["external_link_failed"]["placeholders"] = ["x"]'
run_guard
expect "meaning for a string without placeholders blocks" 1 "'external_link_failed' \"placeholders\" has 1 meaning\(s\) but the English text has 0"

# 18. A repeated index is one placeholder.
reset_tree
sed -i 's#\(name="status_running">\)[^<]*#\1%1$s and %1$s#' "${RES}/values/strings.xml"
for f in ar fa tr; do
  sed -i 's#\(name="status_running">\)[^<]*#\1%1$s %1$s#' "${RES}/values-${f}/strings.xml"
done
run_guard
expect "repeated placeholder index is one meaning" 0 "android-i18n guard"

# 19. Unknown field.
reset_tree
meta_edit 'm["external_link_failed"]["area"] = "reader"'
run_guard
expect "unknown field blocks" 1 "unknown field 'area'"

# 20. max_length.
reset_tree
meta_edit 'm["external_link_failed"]["max_length"] = 3'
run_guard
expect "max_length shorter than English blocks" 1 "'external_link_failed' \"max_length\" 3 is shorter than the English text"
reset_tree
meta_edit 'm["external_link_failed"]["max_length"] = "ten"'
run_guard
expect "non-integer max_length blocks" 1 "'external_link_failed' \"max_length\" must be a positive integer"

# 21. translatable="false" is excluded from metadata and must not have any.
reset_tree
sed -i 's#<string name="external_link_failed"#<string name="external_link_failed" translatable="false"#' "${RES}/values/strings.xml"
sed -i '/name="external_link_failed"/d' "${RES}"/values-*/strings.xml
run_guard
expect "metadata for a translatable=false key blocks" 1 "'external_link_failed' is translatable=\"false\""
meta_edit 'del m["external_link_failed"]'
run_guard
expect "translatable=false key needs no metadata" 0 "android-i18n guard"

# 22. Missing / malformed metadata file.
reset_tree
rm -f "${META}"
run_guard
expect "missing metadata file blocks" 1 "strings.meta.json missing"
reset_tree
printf '[1]\n' >"${META}"
run_guard
expect "non-object metadata file blocks" 1 "not a JSON object"

# 23. The metadata check is not skipped when there are no locale dirs.
reset_tree
rm -rf "${RES}/values-ar" "${RES}/values-fa" "${RES}/values-tr"
meta_edit 'del m["error_bar_action"]'
run_guard
expect "metadata checked even without locale dirs" 1 "'error_bar_action' in values/strings.xml has no entry"

# 24. Review: missing; placeholders [] on a key with none is rejected (omit the
# field instead); max_length 0 / true; non-object entry.
reset_tree
meta_edit 'del m["external_link_failed"]["review"]'
run_guard
expect "missing review blocks" 1 "'external_link_failed' \"review\" must be \"legal\" or \"standard\", got null"
reset_tree
meta_edit 'm["external_link_failed"]["placeholders"] = []'
run_guard
expect "empty placeholders list blocks" 1 "'external_link_failed' \"placeholders\" must be a list of non-empty meanings"
reset_tree
meta_edit 'm["external_link_failed"]["max_length"] = 0'
run_guard
expect "max_length 0 blocks" 1 "'external_link_failed' \"max_length\" must be a positive integer"
reset_tree
meta_edit 'm["external_link_failed"]["max_length"] = True'
run_guard
expect "max_length true blocks" 1 "'external_link_failed' \"max_length\" must be a positive integer"
reset_tree
meta_edit 'm["external_link_failed"] = "just text"'
run_guard
expect "non-object entry blocks" 1 "'external_link_failed' must be an object"

# 25. Duplicate JSON key: own message naming the key.
reset_tree
printf '{"app_name": {"description": "a", "review": "standard"}, "app_name": {"description": "b", "review": "standard"}}\n' >"${META}"
run_guard
expect "duplicate top-level key blocks" 1 "is not valid metadata: .*duplicate JSON key 'app_name'"
if grep -q "missing or" <<<"${OUT}"; then
  echo "FAIL - duplicate key message must not say missing"; FAIL_COUNT=$((FAIL_COUNT + 1))
fi
reset_tree
meta_edit 'm["external_link_failed"]["x"] = 1'
python3 -I - "${META}" <<'PY3'
import sys
p = sys.argv[1]
s = open(p, encoding="utf-8").read()
s = s.replace('"x": 1', '"review": "standard"')
open(p, "w", encoding="utf-8").write(s)
PY3
run_guard
expect "duplicate key inside an entry blocks" 1 "duplicate JSON key 'review'"

# 26. Placeholder grammar: flags / width / precision, shared by meta + parity.
reset_tree
sed -i 's#\(name="status_running">\)[^<]*#\1Total %1$.2f#' "${RES}/values/strings.xml"
for f in ar fa tr; do
  sed -i 's#\(name="status_running">\)[^<]*#\1Total %1$.2f#' "${RES}/values-${f}/strings.xml"
done
run_guard
expect "%1\$.2f counts as one placeholder (meaning accepted)" 0 "android-i18n guard"
meta_edit 'del m["status_running"]["placeholders"]'
run_guard
expect "%1\$.2f without a meaning blocks" 1 "'status_running' has placeholder\(s\) \[%1\\\$x\]"
reset_tree
sed -i 's#\(name="status_running">\)[^<]*#\1Total %1$,d and %2$-5s#' "${RES}/values/strings.xml"
for f in ar fa tr; do
  sed -i 's#\(name="status_running">\)[^<]*#\1Total %1$,d and %2$-5s#' "${RES}/values-${f}/strings.xml"
done
meta_edit 'm["status_running"]["placeholders"] = ["a", "b"]'
run_guard
expect "%1\$,d and %2\$-5s count as two placeholders" 0 "android-i18n guard"
# parity: a locale dropping the flagged placeholder fails
sed -i 's#\(name="status_running">\)[^<]*#\1Total#' "${RES}/values-fa/strings.xml"
run_guard
expect "parity sees a dropped %1\$,d" 1 "values-fa/strings.xml's 'status_running' has placeholders"

# 27. Non-positional verbs fail with a clear message; %% and %n do not count.
reset_tree
sed -i 's#\(name="status_running">\)[^<]*#\1%s items#' "${RES}/values/strings.xml"
run_guard
expect "bare %s blocks" 1 "'status_running' uses non-positional placeholder\(s\) %s -- use positional %1\\\$s"
reset_tree
sed -i 's#\(name="status_running">\)[^<]*#\1%d items#' "${RES}/values/strings.xml"
run_guard
expect "bare %d blocks" 1 "non-positional placeholder\(s\) %d"
reset_tree
sed -i 's#\(name="external_link_failed">\)[^<]*#\1100%% sure%n#' "${RES}/values/strings.xml"
for f in ar fa tr; do
  sed -i 's#\(name="external_link_failed">\)[^<]*#\1100%% sure%n#' "${RES}/values-${f}/strings.xml"
done
run_guard
expect "%% and %n are not placeholders" 0 "android-i18n guard"
meta_edit 'm["external_link_failed"]["placeholders"] = ["x"]'
run_guard
expect "%% literal gives no placeholder to describe" 1 "has 1 meaning\(s\) but the English text has 0"

# 28. unescaped_len: \n \t \uXXXX \' \" \\ are one char each.
reset_tree
python3 -I - "${RES}/values/strings.xml" <<'PY4'
import re, sys
p = sys.argv[1]
s = open(p, encoding="utf-8").read()
esc = "a\\nb\\tc\\u00e9\\'\\\"\\\\"
s = re.sub(r'(name="external_link_failed">)[^<]*', lambda m: m.group(1) + esc, s)
open(p, "w", encoding="utf-8").write(s)
PY4
sed -i '/name="external_link_failed"/d' "${RES}"/values-*/strings.xml
meta_edit 'm["external_link_failed"]["max_length"] = 9'
run_guard
expect "max_length 9 fits a 9-char escaped string" 0 "android-i18n guard"
meta_edit 'm["external_link_failed"]["max_length"] = 8'
run_guard
expect "max_length 8 is too short for it" 1 "'external_link_failed' \"max_length\" 8 is shorter than the English text \(9\)"

# 29. Plurals: placeholder union of all quantities; empty plurals + max_length.
reset_tree
sed -i 's#</resources>#    <plurals name="items_count">\n        <item quantity="one">%1$d item</item>\n        <item quantity="other">%1$d items</item>\n    </plurals>\n</resources>#' "${RES}/values/strings.xml"
meta_edit 'm["items_count"] = {"description": "x", "review": "standard"}'
run_guard
expect "plurals placeholders need a meaning" 1 "'items_count' has placeholder\(s\) \[%1\\\$x\]"
meta_edit 'm["items_count"]["placeholders"] = ["the count"]'
run_guard
expect "plurals with one meaning for the shared index passes" 0 "android-i18n guard"
meta_edit 'm["items_count"]["placeholders"] = ["a", "b"]'
run_guard
expect "plurals with too many meanings blocks" 1 "'items_count' \"placeholders\" has 2 meaning\(s\) but the English text has 1"
reset_tree
sed -i 's#</resources>#    <plurals name="empty_p">\n    </plurals>\n</resources>#' "${RES}/values/strings.xml"
meta_edit 'm["empty_p"] = {"description": "x", "review": "standard", "max_length": 5}'
run_guard
expect "empty plurals with max_length does not crash" 0 "android-i18n guard"
if grep -q "Traceback" <<<"${OUT}"; then
  echo "FAIL - empty plurals traceback"; FAIL_COUNT=$((FAIL_COUNT + 1))
fi

if [ "${FAIL_COUNT}" -ne 0 ]; then
  echo "guard-android-i18n_test: ${FAIL_COUNT} failure(s)" >&2
  exit 1
fi
echo "guard-android-i18n_test: all cases passed"
