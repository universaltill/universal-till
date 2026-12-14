# Review: reader list answer + test-shop auto-add of the one online reader (ut-docs#8204, slice 1)

Date: 2026-12-14. ADR-0260 §5 (Accepted). Card #8204 is built in slices (plan on the card); this is slice 1 plus its first caller. Contract text: ut-docs#8217 (`payment-provider-contract.md`, `.readers` `op:"list"`).

Pre-flight: `web/help/en/card-readers.md` updated (test-shop auto-add paragraph); no new `en.json` keys (the fallback name is the provider label); no migration (`card_readers.source` has no CHECK, `auto` fits); `reference/` change is the ut-docs contract PR above; docs-shots regenerated for `card-readers` (manifest + 4 PNGs; no visible change unless a plugin answers `op:"list"`); `README.md` n/a.

## What changed

- `internal/cardreaders/list.go` (new): `ParseListAnswerTrunc` reads `{"readers":[{reader_id,label,state}]}`: only those fields; ids checked with `data.ValidCardReaderRef` (no provider prefix in core, CLAUDE.md core neutrality; the plugin filters its own format); duplicates keep the first; at most 16 rows, 8 KiB; label loses control, bidi, format (Cf) and line/paragraph separator runes and is cut to 40 runes; `truncated` reports a cut list.
- `internal/cardreaders/autoadd.go` (new): `AutoAdd` — test shop only, exactly one `ready`/`busy` reader, not truncated, method has no reader yet. List query bounded by `Deadline` (3 s), panic recovered with an immediate reply; the store call gets its own context from the parent. Never returns an error, only a reason.
- `internal/data/card_reader_repo.go`: `AddDiscovered` (one tx: has-reader check, 32 cap, removed rows never revived, UNIQUE race → already present; returns the row from the inserted values). `uniqueReaderNameTx` / `nextReaderSortTx` extracted from `insertMigrated` unchanged.
- `internal/pages`: `readerListQuerier` sends `{"op":"list"}` to `payment.<key>.readers`; `GET /settings/card-readers` runs `autoAddTestShopReaders` for a manager (same `canPerform(settings)` gate as the POST routes), never on the reader app (ADR-0235), skips a method that already has a reader before any provider call, one 3 s deadline for the whole pass, never fails the page. Audit `card_reader_added` gains `source` (`auto` / `manual`).

## Review

Built by Sonnet; reviewed by Opus 5.5 (independent), two rounds (round 2 for the page wiring, added because CI's deadcode guard needs a first caller). Tester: separate agent.

Round 1 (library + repo), all fixed with red→green tests:
- R1 should-fix: row cap hid a second online reader (rows 3 and 20 ready → auto-added). Fix: `truncated` → treated as several.
- R2 should-fix: a panicking querier stalled AutoAdd the full 3 s. Fix: recover sends an error reply (<500 ms test).
- R3 should-fix: store reused the expiring list context; a late answer could commit a row and report `store_failed`, losing the audit. Fix: own store context; row built from inserted values.
- R4 should-fix: invisible labels (ZWSP, U+FEFF, U+2028) kept. Fix: drop Cf/Zl/Zp.
- Nits fixed: escaped U+202E in tests; 8192/8193 boundary test; compile-time `AutoAdder` check.
- Accepted: the concurrent repo test runs on a one-connection test DB, so the UNIQUE-race branch is not exercised by a test (tester G1); the in-process mutex is tested; the branch is a two-line error mapping.

Round 2 (wiring):
- W1 should-fix: no reader-app check. Fixed (`buildinfo.OnReaderApp()` early return).
- W2 should-fix: provider asked on every open even when the method has a reader; N providers × 3 s on a dead network. Fixed: `ListActiveByMethod` pre-check + one shared deadline. Mutation (pre-check disabled) fails two tests.
- W3 should-fix: fake ignored `op`; live/cashier cases didn't prove "no provider call". Fixed: tests assert `op=="list"`, exact call counts, plus an already-has-reader case.
- Nit kept with a comment: `canPerform` after `requirePage` is redundant today but keeps the write's gate explicit.
- Noted: a GET that writes can be triggered cross-site by a page loaded in a manager's browser. Impact bounded (test shop, one reader, idempotent, audited) and ADR-0260 §5 asks for the add on page open.
- Today's Stripe plugin answers `{"readers":[]}` to any op other than `state` without a Stripe call (`ut-plugin-payment-stripe` `src/readers.go:121`), so this is a fast no-op until #8203 ships `list`.

## Verification

- TDD: each test failed first (compile errors for new names, then behavioural reds; evidence in the phase notes). Reviewer re-verified R1 and W2 by mutation.
- Tester: all 15 ACs mapped to real tests; 9 of 10 deliberate breaks caught (the 10th is the accepted UNIQUE-race gap above).
- `go test ./internal/cardreaders/... -race`, `go test ./internal/pages/ -run 'CardReader|Reader|Picker' -race`, `go test ./internal/data/ -race -timeout 25m` (full package, 916 s): ok. `gofmt`, `go vet`, `golangci-lint` on touched packages: clean. CI build-job guards run locally: all pass except four that cannot run in this sandbox (deadcode needs the go1.27 toolchain for the tool, armv7/shellcheck-version need their binaries, cloud-mirror-link needs PR SHAs) — CI decides those.
- No driven app run: nothing visible changes until a plugin answers `op:"list"`; the page path is covered by the handler tests.

## CI

- `TestNoUnrecoveredGoroutines` (internal/logging) failed on the first push: the list-query goroutine used its own `recover`. Now `defer logging.RecoverAndLog("cardreaders.autoadd.list")` first (redacted log, ut-docs#3304) plus a no-reply defer that still answers AutoAdd at once on a panic; the panic test (<500 ms) and the guard test pass locally.

- `guard-docs-shots_test.sh` (build job) failed: the help topic and `internal/pages` changed since the last shots. Ran `make docs-shots` here (276 passed); kept `manifest.json` and the four `card-readers.png` only — every other PNG differed by this container's rendering alone and was reverted (same practice as the 2026-12-11 tiles PR). The en screenshot was viewed: page renders as before (nothing auto-adds in the shots rig).

## Deferred

Slices 2–7 on #8204 (token pull client, Find readers UI + empty state, reader mode column, mode-mismatch refusal, decline labels, "Not a reader id" replace).
