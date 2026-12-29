# Review: Power panel PIN behavior

Owner decision (2026-12-29): a manager PIN is not requested by default for any shop type, including unknown types. The per-till `security.power_pin` setting is off by default; only `on` requests a manager PIN. The setting is local to each till. Existing session, same-origin, kiosk, board-only and busy-state checks remain in place.

The Power panel accepts Enter/Go in the PIN field as the Close app action when that action is offered, and uses the same `UT.confirm` confirmation. It shows the close button hint beside the field. Refusals appear at the top of the scrollable panel body. If the app still answers `/healthz` 15 seconds after accepting Close app, the panel reports that and relabels the close action to “Try again”.

`AuthorizeManager` now searches every active user sharing a PIN and accepts the PIN if any match is a manager, admin or super admin. A valid PIN held only by a non-manager returns `ErrPINNotAuthorized`; it consumes one lockout failure. Only the Power routes expose the new specific message.

Verification: `gofmt`; `go vet ./internal/auth ./internal/pages ./internal/data`; full `internal/auth` and `internal/data` tests; focused Power and Android tests in `internal/pages`; the Power Playwright spec listed all nine tests; i18n, help, native-confirm, kiosk-engine and core-neutral guards passed. The full `internal/pages` run hit the sandbox's denied local listener in `TestCutoutExisting_ButtonAbsentWithoutCatalogManagement`. Playwright browser execution and docs-shot regeneration could not run because Chromium is not installed; `guard-docs-shots.sh` therefore reports the changed Power panel surface.
