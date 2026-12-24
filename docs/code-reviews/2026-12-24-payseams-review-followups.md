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
- Payments / fiscal: tax-tr now reads more answers as unknown. A refund stays open for a manager instead of being refused.
  That is the safe side. The timeout reading is text-based, because bridge protocol v0 has no error code.
- A published plugin with an odd min_pos_version (for example "abc") is now refused where it used to install. The
  marketplace values were not checked; unverified.
- The joined-till memory is per process: a restart tries the refused version once more.

## Tests
- Red first: the messages are in each commit.
- Green:
  - `go test ./plugins/tax-tr/...`
  - `./internal/plugins -run 'TestOKCPlugin|TestParseManifest|Manifest|TestRefuseOnOlderTill|TestImport_|TestMarketplaceInstall_|TestDialTrack|NotSent|HTTP'`
  - `./internal/pages -run 'TestConvergePluginSet|Sync'`
  - `sdk/plugin`
- Not run: the full suites, lint, browser tests.

Independent review: pending.
