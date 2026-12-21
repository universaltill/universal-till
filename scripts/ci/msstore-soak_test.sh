#!/usr/bin/env bash
# Test for msstore-soak.sh against a local server: direct like the blob, or redirecting like GitHub.
# Fixture and `A && ok || fail` assertion style used throughout this test.
# shellcheck disable=SC2015
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
S="${ROOT_DIR}/scripts/ci/msstore-soak.sh"
W="$(mktemp -d)"
SRV=""
# shellcheck disable=SC2317
cleanup() { [ -n "$SRV" ] && kill "$SRV" 2>/dev/null || true; rm -rf -- "${W:?}"; }
trap cleanup EXIT
command -v python3 >/dev/null || { echo "skip: python3 missing"; exit 0; }
head -c 5000 /dev/urandom >"$W/a.bin"; head -c 5000 /dev/urandom >"$W/b.bin"
echo a >"$W/mode"; echo 0 >"$W/n"
cat >"$W/srv.py" <<'PY'
import http.server, sys, os
W = sys.argv[1]
def rd(n): return open(os.path.join(W, n)).read().strip()
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _go(self, body):
        mode = rd('mode')
        if self.path.startswith('/dl/') or mode != 'redir':
            n = int(rd('n')) + 1; open(os.path.join(W, 'n'), 'w').write(str(n))
        if self.path.startswith('/dl/'):
            tgt = '/obj/x.exe?sig=%d' % n
            self.send_response(302); self.send_header('Location', tgt); self.end_headers(); return
        n = int(rd('n'))
        data = open(os.path.join(W, 'b.bin' if (mode == 'swap' and n > 3) else 'a.bin'), 'rb').read()
        if mode == 'norange': pass
        rng = self.headers.get('Range')
        status = 200
        if rng and mode == 'range200':
            data = data[:1024]  # right size, wrong status
        elif rng and mode == 'shortrange':
            data = data[:512]; status = 206  # right status, not 1024 bytes
        elif rng and mode != 'norange':
            data = data[:1024]; status = 206
        self.send_response(status)
        clen = len(data)
        if mode == 'badlen' and not body and not rng: clen = 4999  # HEAD lies, the body is right
        self.send_header('Content-Length', str(clen)); self.end_headers()
        if body: self.wfile.write(data)
    def do_GET(self): self._go(True)
    def do_HEAD(self): self._go(False)
s = http.server.ThreadingHTTPServer(('127.0.0.1', 0), H)
open(os.path.join(W, 'port'), 'w').write(str(s.server_address[1])); s.serve_forever()
PY
python3 "$W/srv.py" "$W" & SRV=$!
for _ in $(seq 1 50); do [ -s "$W/port" ] && break; sleep 0.1; done
BASE="http://127.0.0.1:$(cat "$W/port")"
URL="$BASE/obj/x.exe"; RURL="$BASE/dl/x.exe"
SHA="$(shasum -a 256 "$W/a.bin" | awk '{print $1}')"
export MSSTORE_SOAK_ALLOW_HTTP=1 UT_MSSTORE_TEST=1
fails=0
t() { # t <want-rc> <name> <mode> [args...]
  local want=$1 name=$2; echo "$3" >"$W/mode"; echo 0 >"$W/n"; shift 3
  local rc=0; bash "$S" "$URL" "$@" >"$W/out" 2>&1 || rc=$?
  if [ "$rc" = "$want" ]; then echo "ok   - $name"; else echo "FAIL - $name (rc $rc)" >&2; cat "$W/out" >&2; fails=$((fails+1)); fi
}
t 0 "stable URL passes 3 checks" a "$SHA" 5000 3 0
t 1 "bytes changing mid-window fail" swap "$SHA" 5000 5 0
t 1 "wrong expected sha fails" a "$(printf '0%.0s' $(seq 1 64))" 5000 2 0
t 1 "wrong expected size fails" a "$SHA" 4999 2 0
t 1 "no range support fails" norange "$SHA" 5000 2 0
# ut-docs#7478 part 1: each comparison is pinned by a fixture only it can fail.
t 1 "HEAD Content-Length that is not the size fails (body and sha are right)" badlen "$SHA" 5000 2 0
grep -q 'Content-Length 4999 != 5000' "$W/out" && echo "ok   - Content-Length 4999 vs want 5000 named" || { echo "FAIL - Content-Length mismatch not named" >&2; fails=$((fails+1)); }
t 1 "a 206 that is not exactly 1024 bytes fails" shortrange "$SHA" 5000 2 0
grep -q 'answered 206 with 512 bytes' "$W/out" && echo "ok   - 206 with 512 bytes named" || { echo "FAIL - short range not named" >&2; fails=$((fails+1)); }
t 1 "1024 bytes answered with 200 (not 206) fails" range200 "$SHA" 5000 2 0
grep -q 'answered 200 with 1024 bytes' "$W/out" && echo "ok   - 200 with 1024 bytes named" || { echo "FAIL - range status not named" >&2; fails=$((fails+1)); }
# Every curl call carries --proto and --proto-redir (the test's own http,https value).
mkdir -p "$W/shim"; REAL_CURL="$(command -v curl)"
printf '#!/usr/bin/env bash\necho "$*" >>"%s/argv"\nexec "%s" "$@"\n' "$W" "$REAL_CURL" >"$W/shim/curl"; chmod +x "$W/shim/curl"
: >"$W/argv"; echo a >"$W/mode"; echo 0 >"$W/n"; rc=0
PATH="$W/shim:$PATH" bash "$S" "$URL" "$SHA" 5000 2 0 >"$W/out" 2>&1 || rc=$?
[ "$rc" = 0 ] && [ "$(wc -l <"$W/argv" | tr -d ' ')" = 6 ] && echo "ok   - 2 checks make 6 curl calls" || { echo "FAIL - want exit 0 and 6 curl calls (rc $rc, $(wc -l <"$W/argv") calls)" >&2; fails=$((fails+1)); }
bare="$(grep -vc -e '--proto =http,https --proto-redir =http,https' "$W/argv" || true)"
[ "$bare" = 0 ] && echo "ok   - every curl call carries --proto and --proto-redir" || { echo "FAIL - $bare curl call(s) lack --proto/--proto-redir" >&2; fails=$((fails+1)); }
# A stable redirect (GitHub release asset) must fail: the Store rejects redirects.
echo redir >"$W/mode"; echo 0 >"$W/n"; rc=0
bash "$S" "$RURL" "$SHA" 5000 2 0 >"$W/out" 2>&1 || rc=$?
if [ "$rc" = 1 ] && grep -q 'redirects' "$W/out"; then echo "ok   - a stable redirect fails, named"
else echo "FAIL - stable redirect (rc $rc)" >&2; cat "$W/out" >&2; fails=$((fails+1)); fi
t 2 "bad checks arg is a usage error" a "$SHA" 5000 0 0
# ut-docs#6636: the http override needs UT_MSSTORE_TEST=1; otherwise config error.
echo a >"$W/mode"; echo 0 >"$W/n"; rc=0
env -u UT_MSSTORE_TEST bash "$S" "$URL" "$SHA" 5000 1 0 >"$W/out" 2>&1 || rc=$?
if [ "$rc" = 2 ] && grep -q 'MSSTORE_SOAK_ALLOW_HTTP' "$W/out"; then echo "ok   - ALLOW_HTTP without UT_MSSTORE_TEST is refused, named"
else echo "FAIL - ALLOW_HTTP without the flag (rc $rc)" >&2; cat "$W/out" >&2; fails=$((fails+1)); fi
rc=0; UT_MSSTORE_TEST=yes bash "$S" "$URL" "$SHA" 5000 1 0 >"$W/out" 2>&1 || rc=$?
if [ "$rc" = 2 ]; then echo "ok   - a flag value other than 1 is refused"; else echo "FAIL - flag=yes (rc $rc)" >&2; fails=$((fails+1)); fi
[ "$fails" = 0 ] || exit 1
echo "✓ msstore-soak_test: all cases passed"
