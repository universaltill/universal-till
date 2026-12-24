# http_request can say that nothing was sent

**Why.** The host gave plugins `-3` both for "no connection was ever made" and for "sent, but the answer was lost". A refund tried offline had to be unknown.

**Change.** With `"report_not_sent": true` in the request a proven case returns `-7` (`ErrNotSent` in the SDK). Contract: ut-docs PR 8775, `reference/plugin-host-functions.md`.

**What counts as proof** (`dialTrack.notSent`): the plugin dialer opened no connection for any address or redirect hop of this call, AND the error is a DNS
failure, connection refused, network unreachable or host unreachable. A connect timeout, a reset, a TLS failure, a cancelled call and unknown errors stay `-3`.

**Risks to check**
- A wrong `-7` lets a plugin call a refund "not sent" that was sent: a double refund. The dialer is the only dial path, and there is no proxy and no reused connection.
- `-7` is about ONE call. A plugin may use it for a refund only when no earlier call of that refund could have moved money. The contract says so.
- Without the field, and on older tills, the answer stays `-3`.
- The three Windows socket numbers are from the Winsock error list and were not run on Windows. If they were wrong, the answer would be `-3`.

**Tests** (`wasm_http_not_sent_test.go`), red first: `notSent(... connection refused) = false, want true`; `asked true: http_code = -3, want -7`.

Independent review: pending.
