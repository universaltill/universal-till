# Review record: follow-ups from the review of #3124, #3129, #3133, #3135

## What changed
- tax-tr 0.1.3:
  - Only a JSON `"ok": false` from the device or bridge is a firm refusal. `{}`, `null`, `{"ok":null}` and an answer
    without `ok` are unclear now (`ErrUnclearAnswer`, outcome_unknown). So is an `ok: false` whose reason says the bridge
    stopped waiting (timeout, timed out, no answer, unknown).
  - An event the plugin cannot read gives `declined` for a sale and `refund_not_sent` for a refund.
  - New committed test `TestOKCPlugin_RefundCodesFromTheWasm` reads the codes from the built wasm.
- min_pos_version:
  - Parsed as 1 to 3 numbers, with an optional `v` and spaces trimmed. Every spelling of 1.0.0 is the placeholder.
  - Anything else is refused (`ErrBadMinTill`), whatever the till.
  - Import checks the signature first.
  - A joined till does not download again a listing@version it refused as too new, until it restarts. A new version is
    tried.
- Nothing left the till: httptrace `GotConn` also marks a call connected, so a call can never read as not sent once
  it had any connection. The SDK fake host keeps `ReportNotSent`.
- `connect.relay_refund.ref` is refused at manifest load when it names nothing: `/params/` with no name, `/params/a/b`,
  an empty ref, or a ref that is not a pointer.

## Risks
- Payments / fiscal: tax-tr now reads more answers as unknown. A sale stays locked, or a refund stays open, for a
  manager instead of being refused. That is the safe side. Since round 2 the error text is not read at all: only
  `"final": true` makes an `ok:false` firm (see round 2).
- A published plugin with an odd min_pos_version (for example "abc") is now refused where it used to install. Checked
  in round 2: no published plugin is affected.
- The joined-till memory is per process: a restart tries the refused version once more.

## Tests
- Red first: the messages are in each commit.
- Green:
  - `go test ./plugins/tax-tr/...`
  - `./internal/plugins -run 'TestOKCPlugin|TestParseManifest|Manifest|TestRefuseOnOlderTill|TestImport_|TestMarketplaceInstall_|TestDialTrack|NotSent|HTTP'`
  - `./internal/pages -run 'TestConvergePluginSet|Sync'`
  - `sdk/plugin`
- Not run: the full suites, lint, browser tests.

## Round 2: independent review of #3172 (2026-12-25)
Findings and what was done, each with a failing test first (red messages in the commits):
1. (Medium) `validateRelayRefundRefs` ran only in `ParseManifest`; `VerifyManifest`, the marketplace path, now calls it
   too. Test: `TestVerifyManifest_RelayRefundRef`.
2. (Medium) tax-tr knew a timeout only by English words. The rule is turned round, fail-safe: `ok:false` is
   `refund_denied` (sale: `declined`) only with `"final": true`, an additive protocol v0 field. Any other `ok:false`
   ("zaman aşımı", "device busy, still printing", "pending", no reason) is `outcome_unknown`. The simulator, the
   protocol's reference bridge, sends `final: true` on all its own refusals; it is the only bridge in our repos.
   The rule is written into `plugins/tax-tr/README.md` and ut-docs `reference/okc-bridge-protocol.md` (PR 8775,
   Proposed). Tests: `TestBridgeRefund_OnlyAFinalFalseIsARefusal`, `TestBridgeSale_PlainFalseIsUnclear`,
   `TestOKCPlugin_RefundCodesFromTheWasm` (the wasm). Price: a bridge without `final` gets no accurate decline
   message; its refusals wait for a manager.
3. (Low) `ErrBadMinTill` is remembered like `ErrTillTooOld` on a joined till (the signed manifest never changes), has
   its own store message (`plugins.install.error.bad_min_till`), and Import from file names the value
   (`plugins.error.import_bad_min_till`), reduced to safe characters and cut at 40 by `plugins.BadMinTillValue`.
   The store install status stores only a message key, so the store message does not name the value; the log does.
   Tests: `TestBadMinTill_MessageNamesTheValue`, `TestConvergePluginSet_BadMinTillIsNotDownloadedAgain`,
   `TestHandleImportFromFile_BadMinTillNamesTheValue`.
4. Test for the bare `/params` ref; a mutant without that clause fails both relay ref tests.
5. `plugins/tax-tr/README.md` refusal and rules sections rewritten (they still called a timeout or a missing receipt
   number a decline).

Published plugins' min_pos_version (2026-12-25, read-only): the public catalog
(`/api/v1/catalog/plugins`, 27 listings) shows `minHostVersion` empty for all, and manifests are served only with a
download token. So the values were read from each plugin's public source at the published version: `1.0.0` (the
placeholder: No Sale, FAQ, Webhook, Demo Card Terminal, QR Pay, three themes), none (Demo channel), `0.30.11` to
`0.43.0` (the others; ZVT 0.1.1 carries `0.34.12`), and language packs `<line>.0` from the translations build. All
parse; none is refused by the stricter parse. That the signed artifacts equal these sources is unverified.

Independent review: round 2 confirmed by the till train's reviewer (2026-12-25) at b34393c21, as merged in b1a2f0dde.
7 of 7 mutants on it were caught.
