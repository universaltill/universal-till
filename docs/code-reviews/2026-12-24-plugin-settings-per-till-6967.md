# Review record: plugin settings per till, plugin actions, core collisions (ut-docs#6967)

Date: 2026-12-24. Independent review: **pending**. Cards: ut-docs#7581, #7436, #7507, #7435.

## What changed

- Core settings: a cloud write with the same `ver` as a till edit is refused as `conflict`, never written over it (#7581).
- `set_till_plugin_setting`: one register-scope setting of this till only. `run_plugin_action`: one declared action or
  "Test connection", off the check-in path, at most once per directive; a restart in between reports `action_interrupted`.
- Manifest `actions`, `notify_on_change` on register scope, SDK types. Register rows are in the settings report.
- A pairing action can add a card reader to this till's registry, only for a payment method its own plugin serves.
- Migration 175 (177 on this branch, renumbered in train 2) adds `directive_results.data`.

Nothing is served to a till until ut-cloud's `SHOP_CONFIG_RECORD_ENABLED` is on, which it is not.

## Risks for the reviewer

- **Signing:** `actions` is in the signed manifest. ut-cloud's mirror must be merged with it. Tills below 0.46.0 refuse such a
  manifest; the marketplace enforces the floor.
- **Payments:** pairing changes where a card payment goes. Check `addReader` (method ownership) and the `owner_only` notice.
- **Secrets:** a register setting that is secret or credential-named is refused; logs and audit rows carry ids and codes only.
- **At most once:** the marker is written before the ask, the result with the action's writes in one transaction.
- The first release with this code must be **0.46.0 or later**: the cloud's floors name that version.

## Tests

Shared vector `plugin-per-till-v1.json` through the real wiring; `internal/pluginsecretapply`, `internal/cloudsync`,
`internal/plugins`, `internal/data`, `internal/pages` (targeted), `sdk/plugin`. The manifest `actions` checks were written before
their test; the test was then proven by removing the checks.

## The full round (2026-12-24)

Real till code (check-in loop, sync client, repositories, signed manifest) and the real my. page, against the real cloud
handlers on SQLite, all over HTTP. Faked: the plugin's answers, sign-in, the catalogue lookup, the key store, the time
between check-ins (kicked). The till reported version 0.46.0, which is not released.

| Step | Result |
|---|---|
| Changed on the till | my. shows it |
| Changed in my. | the till holds it, `ver` 3, origin cloud |
| Both at once (both `ver` 5) | the till keeps its own value and answers conflict; my. shows both; "Keep the till's value" clears it |
| One till's own setting | only that till's row changes |
| Test connection, Pair a reader | asked once each; the value the action wrote and "The reader is paired." show in my. |
| Pairing code | not in directives, audit rows, store metadata, cloud logs or any answer to my. |
| Money-routing field | one mail per change, from my. and from the till, without a value |

The driver was temporary and is not committed.

## Follow-up 2026-12-24 (coordinator)

- Decided by Fable for the owner: an action that changes where card payments go is owner-only with step-up. Built in
  ut-cloud (401 `step_up_required`), ut-my-shop (sign-in prompt first, input never kept), universal-till (a `reader` answer
  only from an `owner_only` action). Each red first.
- Help and legal record now say exactly: the key is not sealed in the browser; ut-cloud holds it in memory for one request,
  checks it and seals it; a kept copy can be opened by ut-cloud.
- The #287 regression on ut-my-shop main is not reachable while `SHOP_CONFIG_RECORD_ENABLED` is off (every edit route answers
  404 `not_enabled`, the v2 schema fields are not served); it ships with this train, before the switch.

## Fable review fixes 2026-12-24

| Finding | Fix |
|---|---|
| H1 | an `owner_only` action runs only with `owner_checked` in its sealed plaintext, else `not_allowed` (red: `owner action, unchecked: "", want "not_allowed"`) |
| H2 | a write to a `notify_on_change` setting only from an `owner_only` action, else `invalid_value` (red: `money write, plain action: {OK:true ...}`) |
| T5, T14b, T15 | tests: sealed action name bound, owner-only notice, reader fields; each check fails its test when removed |
| M6 | `scripts/ci/guard-cloud-floors.sh` in `release.yml`: a tag at or above 0.46.0 needs the per-till code (`cloud-floors.txt`); test in CI. Also on its own branch `ci/6967-cloud-floor-guard` for main, so it holds before this PR merges |
| low: removed reader | pairing a reader the shop removed restores it (red: `paired, but the reader is still removed: [] <nil>`) |

Shared vector re-pinned (sha256 e1f10cb47766b0f2cadf565479762e802a4c4245cbc70fef3a72117c29f61172). Migration 177 kept (175 since train 2).
Tests run: `pluginsecretapply`, `pages` (PerTill, PluginAction, CloudPluginSecret), `plugins`, `data`, guard test.
Independent review: pending.

## Fable review round 2 (2026-12-24)

- B1: `guard-cloud-floors_test.sh` used `A && B || C` (shellcheck 0.11.0 SC2015, which CI fails on); now if/else, shellcheck
  clean. Same commit on `ci/6967-cloud-floor-guard` (PR #3144).
- L1: a per-till write to a setting that this till's manifest marks `notify_on_change` needs the cloud's sealed
  `owner_checked`, else `not_allowed`. Vector re-pinned (sha256 849dc084...).
- Tests run: `pluginsecretapply`, `pages` (PerTill, PluginAction, CloudPluginSecret), shellcheck, guard test. Independent
  review: pending.

## Fable review round 5 (2026-12-24)

- Install id: migration 175 (177 on this branch, renumbered in train 2) adds `plugins.install_id` and gives every
  plugin installed before it a random one; both insert paths make one at install, an update keeps it, uninstall drops
  it with the row. `ListManagedPlugins` returns it. PR 3153 sends it in `plugin_list`. Red first: `p.InstallID
  undefined`, `no such column: install_id`.
- Floor lines for the plugin list and install id (from PR 3144) so 0.46.0 cannot be tagged without them; the
  real-table guard test checks the table is well formed whatever has merged.
- `TestSetFromCloud_ContractVector` read its vector by a relative path while other tests change the working directory;
  now an absolute path (the full `internal/data` run passes).
- Known: 19 `internal/db` tests fail with `ledger watermark = 172 after migrateUpTo(176)` on this branch until
  migrations 173 to 176 merge (they open at "newest minus one"); unchanged by this round.
- Independent review: pending.
