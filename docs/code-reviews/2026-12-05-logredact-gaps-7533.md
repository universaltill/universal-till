# Review — log redactor gaps (ut-docs#7533, SEC-12)

Reviewer: Opus 5.5 (independent; code by Sonnet 5.5)
Date: 2026-12-05
Branch: `fix/7533-logredact-gaps` (universal-till and ut-cloud)

## What shipped

The till's free-text log redactor (`universal-till/internal/logging/redact.go`:
log file, Problems ring, bug-report bundles, cloud heartbeat) and its ut-cloud
mirror (`ut-cloud/internal/logredact/redact.go`, pinned by `TestRedactMirrorsPOS`)
now remove five shapes that leaked:

- `redis://:pw@host`: the URL user may be empty.
- `postgres://app:p@ssw0rd@db`: the password runs to the last `@` of the authority.
- `Authorization:` / `Proxy-Authorization:` with any scheme (Token, Digest,
  ApiKey, Bot): new `authHeaderRe` removes scheme, credential and trailing
  Digest `k=v` parameters.
- A multi-word unquoted `password=` / `passwd` / `passphrase` / `pwd` value: new
  `redactSecretKV` / `extendPasswordValue` extend it to the next `key=` word,
  `,` `;` `&`, a quote, or the end of the line.
- Every cookie in `Cookie:` / `Set-Cookie:`: new `cookieHeaderRe` removes the
  rest of the line.

## Findings

| # | Severity | Finding | Status |
|---|---|---|---|
| 1 | important (regression) | Making `cookie` prefix-only in `secretKVRe` (so `cookie_count=3` survives) stopped redacting `cookies=<sid>`, `cookie_value=<v>`, `cookiejar=<v>`. `origin/main` redacted all of them. | **Fixed.** `cookie` is suffix-tolerant again. `redactSecretKV` keeps only an all-digit value under a count key (`cookieCountKeyRe`: `cookie(s)`, optionally `_count/len/length/size/bytes/num/total`). `cookie_count=3`, `cookies=3` and `cookie_bytes=4096` survive. `cookies=abc…` and `session_cookie=123456789` are redacted. |
| 2 | important | Go's `http.Header` `%v` shape `map[Authorization:[Token x] Cookie:[a=1; b=2]]` still leaked `x` and `b=2`. Both new header regexes skipped any value starting with `[` (that was the idempotency trick). The JSON array `"Set-Cookie":["a=1","b=2"]` leaked the same way. | **Fixed.** Values may now start with `[`. New `redactHeaderValues` skips only a value that already starts with `[REDACTED`, so the second pass still changes nothing. |
| 3 | minor | A Digest parameter with a quoted space (`realm="My Realm"`) ended the `authHeaderRe` match early. A short `response="…"` after it survived. | **Fixed.** The second token and the trailing `k=v` values accept `"…"` with spaces. |
| 4 | minor | Overlap in `redactSecretKV`: when a passphrase extension swallowed the start of the next match, the match was skipped whole. Its value leaked: `password=a (token='s p q')` became `[REDACTED]'s p q')`. | **Fixed.** A skipped overlapping match now extends the redacted span to its end. |
| 5 | accepted (policy: remove too much) | Prose after these keys is over-redacted: `authorization: ok user=5 role=admin`, `parse cookie: bad value`. The Authorization regex also removes trailing `status=200` k=v pairs. A grep of universal-till `internal/` and `cmd/` log and error formats found no such line. The one cookie log line ("persistent cookie storage setup failed …") is untouched. | Accepted. |
| 6 | accepted | `urlUserinfoRe` is greedy to the last `@` before `/` or whitespace, so `https://host:8443?e=a@b.com` loses its host. A raw (non-%-encoded) `@` in the user part (`postgres://u@corp:pw@db`) still leaks. It leaked on main too, and RFC 3986 requires `%40` there. | Accepted. |
| 7 | accepted | A literal `[REDACTED` already present in the input before a credential (`Authorization: [REDACTED] Token zz`) is left as-is. This is the idempotency trade-off. The shape is contrived. | Accepted. |

Other checks with no finding:

- UTF-8: the extension scans bytes and stops only on ASCII bytes, so it never splits a rune (`password=é ü x user=1` gives `password=[REDACTED] user=1`).
- A value at the end of the line and an empty `password=`: no index panic.
- `\r\n` stops the extension.
- Matches next to each other (`token=abc password=x y z`) are both redacted.
- Performance: time grows linearly with line length, measured from 100 KB to 3.8 MB on four adversarial shapes (about 2× per 2×). No quadratic loop.

## TDD re-verification (reviewer, throwaway `git worktree`, removed after)

- Dev rows: `redact.go` from `origin/main` → `go test ./internal/logging/ -run Redact` FAILS (TestRedactRemovesSecrets, TestRedactKeepsDiagnosticDetail, TestRedactKeepsNeighbours). Branch version → PASS.
- Review rows (9 secret rows, 1 keep row): red against the WIP-commit `redact.go`, 8 leaks. `session_cookie=123456789` was already redacted; the row stays as a regression pin. Green with the fix. Against `origin/main`, 30 failures; with the fix, PASS.
- ut-cloud: the same rows were red (8) against the WIP `redact.go` and are green with the fix.

## Commands run

- universal-till: `gofmt -l internal/logging` (clean); `go vet ./internal/logging/` (ok); `go test -race -count=1 ./internal/logging/ ./internal/issuereport/ ./internal/cloudsync/` (all ok); `golangci-lint run ./internal/logging/...` (0 issues).
- ut-cloud: `gofmt -l internal/logredact` (clean); `go vet ./internal/logredact/` (ok); `go test -count=1 ./internal/logredact/` (ok); `POS_DIR=../universal-till go test -count=1 ./internal/logredact/ -run TestRedactMirrorsPOS -v` (PASS, not skipped); `go test ./internal/httpapi/handlers -run 'Redact|Issue|Problem'` (ok); `golangci-lint run ./internal/logredact/...` (0 issues).

Pre-flight: help topic n/a (no user-visible change); reference/till-cloud-mirrors.md n/a (the logredact mirror is already listed, and its contract is unchanged); en.json n/a; ADR n/a; review record updated (this file, in both repos).

## Verdict

Approve with the review fixes above applied (uncommitted, on top of the WIP commit in both repos; the mirror is byte-identical from `var (` to the end of `looksLikeToken`).

## Deferred

None. Items 5–7 are accepted trade-offs of the "remove too much" policy, not work items.
