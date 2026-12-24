# Universal Till Go guest SDK

`github.com/universaltill/universal-till/sdk/plugin`: the supported way for a
Go WASM plugin to call the till (ADR-0121 F4, ut-docs#3951). Standard
library only.

```sh
go get github.com/universaltill/universal-till/sdk/plugin@latest
GOOS=wasip1 GOARCH=wasm go build -o bin/plugin.wasm .
```

```go
func main() {
	plugin.Run(plugin.Handlers{
		"tax.rate.ask": func(e plugin.Event) (any, error) {
			var p struct{ SKU string `json:"sku"` }
			if err := e.Decode(&p); err != nil {
				return nil, err
			}
			return map[string]int{"rate_bp": 2000}, nil
		},
	})
}
```

- `Run` reads the event, dispatches on its type (`"*"` catches the rest),
  writes the answer (`nil` = no opinion), exits non-zero on a handler error.
- One typed wrapper per host function; errors match `ErrNotFound` …
  `ErrBusy` with `errors.Is`.
- Tests run natively: `plugin.UseFakeHost(t, plugin.NewFakeHost())`.
- **File-rows import entries** (`"source": "file"`, ADR-0164 §2): decode the
  ask into `plugin.ImportRequest`, read `req.File()`, hand rows back with
  `ImportRowsSubmit`. `req.Locale` is the operator's UI language ("de"; empty
  from an older till — fall back to "en"). The ask runs in the import sandbox — only
  `FileImportHostFunctions` act, on a till and in the cloud alike — so test
  with `FakeHost.FileImport = true`.
- **Asked settings options** (`"options_ask": true` on a `choice`, ADR-0121
  S5): hook `ui.settings.options.ask` (+ `events:receive`), decode the ask into
  `plugin.SettingsOptionsRequest` (`Key`, `Values` = the form's current
  non-secret values), answer `plugin.SettingsOptionsAnswer` — at most 32
  options, value 1..64 bytes with no comma, label plain text up to 128 bytes;
  a nil list is an empty list. The till gives it 5 s and drops a malformed
  answer whole.
- **Test connection** (`settings_tests` in the manifest, ADR-0121 S5): hook
  `ui.settings.test.ask` (+ `events:receive`). The till saves the form, then
  asks; decode `plugin.SettingsTestRequest` (`Test` = the entry's id, nothing
  else: read the saved key with `SettingsGet`) and answer
  `plugin.SettingsTestAnswer` (`OK`, optional `Message` = a key of your own
  locale bundle, optional `Field` = a visible top-level setting to mark).
  10 s; no answer or a malformed one shows "Couldn't run the test". The owner
  can start the same test for one till from my.; the plugin sees no difference.
- **Actions** (`actions` in the manifest): hook `ui.settings.action.ask`
  (+ `events:receive`). Started in my. for one till, for example to pair a card
  reader. Decode `plugin.SettingsActionRequest` (`Action`, `Input` = the
  declared input, checked), answer `plugin.SettingsActionAnswer` (`OK`, optional
  `Message` = one of the action's `messages`, optional `Writes` = up to 4 of
  your register-scope settings, optional `Reader` = the reader just paired).
  Asked at most once per start, 10 s; an answer with anything else in it is
  refused whole.

Reference (every host function, permissions, limits): ut-docs
`reference/plugin-host-functions.md`.

- **Sales-channel adapters** (`sdk/plugin/channel`, ADR-0169): the guest SDK
  of a `channel` plugin, which runs in the ut-cloud channel host and never on
  a till. It imports only the `"channel"` host module (`channel_http`,
  `cursor_get/set`, `channel_submit`, `outbox_next/ack`, `log`), never the
  `"ut"` module above, and has its own `FakeHost`. Contract:
  ut-docs `reference/contracts/sales-channel-v1.md`.

**For host changes:** a new host function lands in the same PR as its
`//go:wasmimport` + `raw*` shim in `raw_wasip1.go`, the same shim in
`fakehost.go`, a typed wrapper, and its reference entry —
`scripts/ci/guard-sdk-hostfns.sh` fails otherwise. Releases are tagged
`sdk/plugin/vX.Y.Z` (they never match the app's `v*` release workflow).
