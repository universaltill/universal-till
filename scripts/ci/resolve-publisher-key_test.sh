#!/usr/bin/env bash
#
# Self-test for resolve-publisher-key.sh (ut-docs#8428): Universal Till's
# first-party plugin-publisher public key, compiled into every release build
# as internal/buildinfo.FirstPartyPublisherKey. Behaviour scenarios run the
# script with a stub `curl` first on PATH (fixtures in a fresh mktemp -d,
# never this checkout); wiring checks then pin that every job resolving the
# marketplace key also resolves this one, after it, from the pinned
# repository variable, and that release verification checks it.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"

SCRIPT="${ROOT_DIR}/scripts/ci/resolve-publisher-key.sh"
fails=0
pass() { echo "ok   - $1"; }
fail() { echo "FAIL - $1" >&2; fails=$((fails + 1)); }

T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT

KEY_A="$(printf 'a%.0s' $(seq 64))"
KEY_B="$(printf 'b%.0s' $(seq 64))"
KEY_M="$(printf 'c%.0s' $(seq 64))"

# Stub curl: STUB_CURL=ok:<hex> (enveloped) | bare:<hex> | fail | garbage.
# Records its argv.
mkdir -p "$T/bin"
cat >"$T/bin/curl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$STUB_ARGS"
case "$STUB_CURL" in
  ok:*) printf '{"data":{"algorithm":"ed25519","public_key_hex":"%s"},"error":null}' "${STUB_CURL#ok:}" ;;
  bare:*) printf '{"algorithm":"ed25519","public_key_hex":"%s"}' "${STUB_CURL#bare:}" ;;
  garbage) printf '<html>captive portal</html>' ;;
  *) echo "curl: (6) Could not resolve host" >&2; exit 6 ;;
esac
EOF
chmod +x "$T/bin/curl"

# run <pin> <stub-mode> [github_env] [marketplace_key] -> OUT, ERR, RC
run() {
  local genv="${3:-}" mkt="${4:-$KEY_M}"
  set +e
  OUT="$(env PATH="$T/bin:$PATH" STUB_CURL="$2" STUB_ARGS="$T/args" \
    UT_FIRST_PARTY_PUBLISHER_KEY_PIN="$1" GITHUB_ENV="$genv" \
    UT_MARKETPLACE_KEY_HEX="$mkt" \
    UT_FIRST_PARTY_PUBLISHER_KEY_URL="https://cloud.example.test/ui/api/publisher-key" \
    bash "$SCRIPT" 2>"$T/err")"
  RC=$?
  set -e
  ERR="$(cat "$T/err")"
}

if [ ! -f "$SCRIPT" ]; then
  fail "scripts/ci/resolve-publisher-key.sh does not exist"
  echo "resolve-publisher-key_test: $fails failure(s)" >&2
  exit 1
fi

# (a) pin + live agree -> pin, no annotation.
run "$KEY_A" "ok:$KEY_A"
if [ "$RC" = 0 ] && [ "$OUT" = "$KEY_A" ] && ! grep -q '::' <<<"$ERR"; then pass "pin matches live: key printed, no annotation"; else fail "pin matches live (rc=$RC out=$OUT err=$ERR)"; fi

# (a2) the live key without the {"data":...} envelope is accepted too.
run "$KEY_A" "bare:$KEY_A"
if [ "$RC" = 0 ] && [ "$OUT" = "$KEY_A" ] && ! grep -q '::' <<<"$ERR"; then pass "bare (unenveloped) live answer accepted"; else fail "bare live answer (rc=$RC out=$OUT err=$ERR)"; fi

# (b) pin + live differ -> ::error:: mismatch, exit 1.
run "$KEY_A" "ok:$KEY_B"
if [ "$RC" != 0 ] && grep -q '::error::.*mismatch' <<<"$ERR" && [ -z "$OUT" ]; then pass "pin differs from live: fails with ::error::"; else fail "pin differs from live (rc=$RC out=$OUT err=$ERR)"; fi

# (c) pin + live unreachable -> ::warning::, pin used.
run "$KEY_A" "fail"
if [ "$RC" = 0 ] && [ "$OUT" = "$KEY_A" ] && grep -q '::warning::' <<<"$ERR"; then pass "pin + live unreachable: warns, uses pin"; else fail "pin + live unreachable (rc=$RC out=$OUT err=$ERR)"; fi

# (c2) pin + live answers garbage -> treated as unreachable.
run "$KEY_A" "garbage"
if [ "$RC" = 0 ] && [ "$OUT" = "$KEY_A" ] && grep -q '::warning::' <<<"$ERR"; then pass "pin + live garbage: warns, uses pin"; else fail "pin + live garbage (rc=$RC out=$OUT err=$ERR)"; fi

# (d) no pin + live ok -> ::warning:: asking to pin, live used.
run "" "ok:$KEY_B"
if [ "$RC" = 0 ] && [ "$OUT" = "$KEY_B" ] && grep -q '::warning::.*UT_FIRST_PARTY_PUBLISHER_KEY' <<<"$ERR"; then pass "no pin: uses live key with a pin-me warning"; else fail "no pin + live ok (rc=$RC out=$OUT err=$ERR)"; fi

# (e) no pin + live fails -> ::error:: naming the card, exit 1.
run "" "fail"
if [ "$RC" != 0 ] && grep -q '::error::.*must not ship without one.*8428' <<<"$ERR" && [ -z "$OUT" ]; then pass "no pin + live unreachable: fails (ut-docs#8428)"; else fail "no pin + live unreachable (rc=$RC out=$OUT err=$ERR)"; fi

# (e2) no pin + live returns an invalid key -> fails.
run "" "ok:ABCD"
if [ "$RC" != 0 ] && grep -q '::error::' <<<"$ERR"; then pass "no pin + invalid live key: fails"; else fail "no pin + invalid live key (rc=$RC out=$OUT err=$ERR)"; fi

# (f) invalid pin (uppercase) -> fails before trusting it.
run "${KEY_A^^}" "ok:$KEY_A"
if [ "$RC" != 0 ] && grep -q '::error::' <<<"$ERR"; then pass "invalid pin: fails"; else fail "invalid pin (rc=$RC out=$OUT err=$ERR)"; fi

# (f2) the pin format check itself (resolve-publisher-key.sh, "is not 64
# lowercase hex characters"). In (f) the live key differs from the bad pin,
# so the mismatch error would hide a missing format check. Here the live
# endpoint is unreachable or serves the very same text: only the format check
# stands between a malformed repository variable and the build. A pin with a
# line break would otherwise add a line of its own to $GITHUB_ENV.
bad_pin() { # name pin
  local name="$1" pin="$2" mode
  for mode in fail "ok:$pin" garbage; do
    : >"$T/genv"
    run "$pin" "$mode" "$T/genv"
    if [ "$RC" != 0 ] && grep -q '::error::UT_FIRST_PARTY_PUBLISHER_KEY is not 64 lowercase hex characters' <<<"$ERR" \
      && [ -z "$OUT" ] && [ ! -s "$T/genv" ]; then
      pass "malformed pin ($name), live ${mode%%:*}: refused, nothing exported"
    else
      fail "malformed pin ($name), live ${mode%%:*} (rc=$RC out=$OUT err=$ERR genv=$(cat "$T/genv"))"
    fi
    run "$pin" "$mode"
    if [ "$RC" != 0 ] && [ -z "$OUT" ]; then pass "malformed pin ($name), live ${mode%%:*}: nothing printed"; else fail "malformed pin ($name), live ${mode%%:*}, stdout (rc=$RC out=$OUT)"; fi
  done
}
bad_pin "uppercase" "${KEY_A^^}"
bad_pin "63 characters" "${KEY_A:1}"
bad_pin "65 characters" "${KEY_A}a"
bad_pin "128 characters, a private key's length" "${KEY_A}${KEY_A}"
bad_pin "not hex" "g${KEY_A:1}"
bad_pin "0x prefix" "0x${KEY_A:2}"
bad_pin "space before" " ${KEY_A:1}"
bad_pin "space after" "${KEY_A:1} "
bad_pin "line break and a second variable" "${KEY_A}"$'\n'"GOFLAGS=-insecure"
bad_pin "line break at the end" "${KEY_A}"$'\n'
bad_pin "valid key after a line break" "x"$'\n'"${KEY_A}"
# The refusal never prints the malformed value (it may be a pasted secret).
run "${KEY_A}${KEY_A}" "fail"
if ! grep -qF "${KEY_A:0:12}" <<<"$ERR$OUT"; then pass "malformed pin: its value is not printed"; else fail "malformed pin value printed: $ERR"; fi
# The check runs before the network: no request is made with a bad pin.
rm -f "$T/args"
run "${KEY_A^^}" "ok:$KEY_A"
if [ ! -e "$T/args" ]; then pass "malformed pin: refused before any request"; else fail "malformed pin: curl was called"; fi
# Control: the same shape, well formed, is accepted (digits and a-f mixed).
KEY_MIX="0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
run "$KEY_MIX" "fail"
if [ "$RC" = 0 ] && [ "$OUT" = "$KEY_MIX" ]; then pass "well-formed mixed pin accepted"; else fail "well-formed mixed pin (rc=$RC out=$OUT err=$ERR)"; fi

# (g) the publisher key equals the marketplace key -> fails (pinned or live).
run "$KEY_M" "ok:$KEY_M"
if [ "$RC" != 0 ] && grep -q '::error::.*marketplace' <<<"$ERR" && [ -z "$OUT" ]; then pass "pinned publisher key == marketplace key: fails"; else fail "pinned == marketplace (rc=$RC out=$OUT err=$ERR)"; fi
run "" "ok:$KEY_M"
if [ "$RC" != 0 ] && grep -q '::error::.*marketplace' <<<"$ERR" && [ -z "$OUT" ]; then pass "live publisher key == marketplace key: fails"; else fail "live == marketplace (rc=$RC out=$OUT err=$ERR)"; fi

# (h) GITHUB_ENV set -> appended there, nothing on stdout.
: >"$T/genv"
run "$KEY_A" "ok:$KEY_A" "$T/genv"
if [ "$RC" = 0 ] && [ -z "$OUT" ] && grep -qx "UT_FIRST_PARTY_PUBLISHER_KEY_HEX=$KEY_A" "$T/genv"; then pass "GITHUB_ENV: key exported"; else fail "GITHUB_ENV export (rc=$RC out=$OUT genv=$(cat "$T/genv"))"; fi

# (i) curl hits the overridden URL over verified https, bounded, retried.
run "$KEY_A" "ok:$KEY_A"
args="$(cat "$T/args")"
if ! grep -qxE -- '-k|--insecure' <<<"$args" && grep -qx -- '=https' <<<"$args" \
  && grep -qx -- '--max-time' <<<"$args" && grep -qx -- '--retry' <<<"$args" \
  && grep -qx -- 'https://cloud.example.test/ui/api/publisher-key' <<<"$args"; then
  pass "curl: overridable URL, verified TLS, https only, bounded, retried"
else
  fail "curl flags: $args"
fi

# (j) default URL is the cloud's publisher-key endpoint.
if grep -qF 'https://cloud.universaltill.com/ui/api/publisher-key' "$SCRIPT"; then pass "default URL is cloud.universaltill.com/ui/api/publisher-key"; else fail "default URL is not the cloud publisher-key endpoint"; fi

# --- wiring --------------------------------------------------------------

LDX='internal/buildinfo.FirstPartyPublisherKey='  # guard-sandbox:allow a Go ldflags symbol, not a path

# Every goreleaser build injects the key from the resolved env var (an unset
# Env fails the goreleaser template, so a release cannot skip it).
builds="$(grep -c -- '- id: ' <(sed -n '/^builds:/,/^[a-z]/p' .goreleaser.yaml))"
keyed="$(grep -c -- "${LDX}{{ .Env.UT_FIRST_PARTY_PUBLISHER_KEY_HEX }}" .goreleaser.yaml || true)"
if [ "$builds" -gt 0 ] && [ "$builds" = "$keyed" ]; then pass ".goreleaser.yaml: all $builds builds inject the publisher key"; else fail ".goreleaser.yaml: $keyed of $builds builds inject the publisher key"; fi

# Every job that resolves the marketplace key resolves the publisher key
# after it (the equality check reads UT_MARKETPLACE_KEY_HEX), fed by the
# pinned repository variable and the overridable URL variable.
for wf in .github/workflows/*.yml; do
  grep -q 'resolve-marketplace-key\.sh' "$wf" || continue
  bad="$(awk '
    /^  [A-Za-z0-9_-]+:$/ { if (job != "" && mk && !pk) print job; job=$1; mk=0; pk=0; next }
    /resolve-marketplace-key\.sh/ { mk=1 }
    /resolve-publisher-key\.sh/ { if (!mk) { print job " (before the marketplace key)" } pk=1 }
    END { if (job != "" && mk && !pk) print job }
  ' "$wf")"
  if [ -z "$bad" ]; then pass "$wf: every marketplace-key job resolves the publisher key after it"; else fail "$wf: jobs without a publisher-key step after the marketplace one: $bad"; fi
  steps="$(grep -c 'resolve-publisher-key\.sh' "$wf" || true)"
  # Literal ${{ }}: a GitHub expression, not shell.
  # shellcheck disable=SC2016
  pins="$(grep -c 'UT_FIRST_PARTY_PUBLISHER_KEY_PIN: \${{ vars.UT_FIRST_PARTY_PUBLISHER_KEY }}' "$wf" || true)"
  # shellcheck disable=SC2016
  urls="$(grep -c 'UT_FIRST_PARTY_PUBLISHER_KEY_URL: \${{ vars.UT_FIRST_PARTY_PUBLISHER_KEY_URL }}' "$wf" || true)"
  if [ "$steps" = "$pins" ] && [ "$steps" = "$urls" ]; then pass "$wf: every publisher-key step reads the pinned and URL repository variables"; else fail "$wf: $steps steps, $pins pinned, $urls URL variables"; fi
done

# Android and the macOS .app inject it beside the marketplace key.
if grep -q 'UT_FIRST_PARTY_PUBLISHER_KEY_HEX' android/app/build.gradle.kts && grep -q "$LDX" android/app/build.gradle.kts; then pass "android/app/build.gradle.kts injects the publisher key"; else fail "android/app/build.gradle.kts does not inject the publisher key"; fi
if grep -q "$LDX" packaging/macos/build-app.sh; then pass "packaging/macos/build-app.sh injects the publisher key"; else fail "packaging/macos/build-app.sh does not inject the publisher key"; fi

# Release verification refuses a server binary / .so without the key.
if grep -q 'lacks the compiled first-party publisher key' .github/workflows/release.yml \
  && grep -q 'FirstPartyPublisherKey=\[0-9a-f\]{64}' .github/workflows/release.yml; then
  pass "release.yml verifies the compiled publisher key"
else
  fail "release.yml does not verify the compiled publisher key"
fi

if [ "$fails" -ne 0 ]; then
  echo "resolve-publisher-key_test: $fails failure(s)" >&2
  exit 1
fi
echo "resolve-publisher-key_test: all passed"
