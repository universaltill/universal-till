# Code review: Power panel PIN default

The Power panel now reads the per-till `security.power_pin` override at request time. Unset means no PIN for the existing `cafe` and `service` shop types and a PIN for every other or unknown type. Explicit `on` and `off` win. With PINs disabled, power actions require a same-origin signed-in till staff session, reject self-order mode and kiosk/board contexts, retain all existing busy checks, and audit the actor with `pin: false`. Android install uses the same policy while preserving the manager-session and kiosk rules when PINs are required.

The Settings control is manager-only. The Power panel suppresses the PIN field when the server-side default is off and still uses the named `UT.confirm` confirmation. The sign-in page does not render the Power rail, so the panel is not reachable before staff sign-in.

Verification: focused `internal/pages` power, Android, settings and registry tests; focused `internal/data` settings registry tests; `go vet ./internal/pages ./internal/data`; the requested i18n, help, native-confirm, kiosk-engine, core-neutral and docs-shots guards all passed. A full `internal/pages` run reaches a test that attempts to bind a local listener, which the sandbox denies. A full `internal/data` run also failed outside the focused settings registry tests.

Follow-up: copy the generated `docs/till-settings-registry.json` byte-for-byte into ut-cloud, which pins this registry.
