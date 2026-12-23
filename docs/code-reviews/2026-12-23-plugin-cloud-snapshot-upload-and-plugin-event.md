# Review: main till uploads plugin cloud snapshots; plugin_event directive reaches its plugin (ut-docs#8637, ut-docs#3162)

Date: 2026-12-23. Lane: debug mode (built and driven on the Mac against a local debug cloud).

Branch: `debug/online-booking` (universal-till). Diff: `git diff origin/main...HEAD`.

## What the branch does

1. Upload step of the plugin cloud snapshot queue (ut-docs#8637). The queue
   repository gains `Sendable`, `MarkSent`, `MarkRefused` and `Overdue`;
   migration `173_plugin_cloud_snapshot_retry.sql` adds `retry_at` (checksum
   pinned in `internal/db/shipped_migrations_test.go`). The shop's gate is asked
   again for every upload (`CloudSnapshotUploadAllowed`), and
   `internal/pluginsnapshotupload` sends each queued revision.
2. The main till drains that queue to the cloud at the end of each check-in and
   from a 2 s local-queue loop (backoff 30 s to 5 min, a 429 `Retry-After` is
   honoured on every path). Main till with a complete enrolment only. Never on
   the sale path; an upload failure never fails the check-in.
3. `plugin_event` directive (ADR-0121 section 9, ut-docs#3162): decoded in
   `internal/cloudsync/plugin_event.go` and handed to an injected hook; core
   knows no plugin. `internal/plugineventdeliver` checks that the plugin is
   installed and active, that the event is in the plugin's own namespace, that
   it holds `cloud:directive` and `events:receive` and has an active hook, then
   asks that one plugin. It must also be a verified first-party release
   (second review, B). Its JSON answer (at most 512 bytes; a longer one is
   refused, never cut: second review, C) is the result message. The audit row
   carries plugin, event and result, never the payload.
4. Cloud sync status chip: a refused snapshot revision, or one unsent for 10
   minutes, turns the chip amber with one line ("Some updates are waiting to
   reach the cloud"). A revision held by the gate is not a failure and is
   released when the plugin puts the same bytes again. Upload runs are
   serialised. Help topic `web/help/en/claim.md` and en strings (+ meta)
   updated.
5. Two housekeeping commits: the test-only hold reset is kept out of the build
   (deadcode guard), and the plugin version used for the upload comes from
   `internal/pages`, not a plugin repository (ADR-0082 boundary test).

## Contract implemented

- Upload: `PUT /api/v1/stores/plugin-records/snapshot` (the configured endpoint
  already ends in `/api`), authorised with the main till's own per-device
  bearer credential, the snapshot bytes unchanged as the body. The token, URL,
  body and the cloud's message text never go on an error or a log line. The
  gate is re-checked before each upload.
- `plugin_event` directive: main till only (`mainTillOnlyTypes`). A replica
  never delivers it and posts no result, so it stays pending on the cloud for
  the main till. On the main till it runs on the generic apply path: the
  plugin's reply is posted as the directive result, the first result is stored
  by directive id, and a re-delivery re-posts the stored result without asking
  the plugin again. A till-state failure (`till_busy`) leaves it pending. A
  plugin that is not ready (timed out, no free call slot, not on the bus,
  switched off) leaves it pending too, for at most 5 asks per directive id
  (second review, A).

## Tests

The developer reported each of these red before the code; this record does not
claim more than that report and the tests passing now.

- `internal/cloudsync/plugin_snapshot_upload_8637_test.go`
- `internal/cloudsync/plugin_event_3162_test.go`
- `internal/data/plugin_cloud_snapshot_upload_test.go`
- `internal/db/shipped_migrations_test.go` (checksum pin for migration 173)
- `internal/pluginsnapshotupload/upload_test.go`
- `internal/plugineventdeliver/deliver_test.go`
- `internal/plugins/cloud_snapshot_upload_gate_test.go`
- `internal/pages/cloud_plugin_event_3162_test.go`
- `internal/pages/cloud_sync_chip_snapshots_8637_test.go`
- `internal/app/demo_network_test.go` (one line: the upload is a known network
  caller in demo mode)

For the log fix below, `TestTickPluginEvent_ReplyNotLogged` was written first and
seen failing ("the plugin's reply reached the till log") before the fix.

## Local end-to-end proof

A devplugins till built from this branch, against a local debug cloud, with the
appointments plugin 0.6.0 installed from that cloud's marketplace:

- the plugin's availability snapshot was uploaded to the cloud;
- two bookings made on the shop's public page were delivered to the till as
  plugin events, accepted by the plugin, confirmed on the cloud and shown on
  the till's calendar;
- no client contact details were held on the till.

## Independent review

One combined reviewer over the cloud, till, plugin and infra changes. No blocker
for the till.

Fixed in this branch: the posted-result log line. `postStoredDirectiveResult`
logged the result message at Info for every directive type; for `plugin_event`
that message is the plugin's own reply (plugin content), so it now logs the
status only. The reply still reaches the cloud; other directive types are
unchanged. Core stays neutral (no plugin id in core Go).

## Independent review (second, 2026-12-23)

A second, independent review of the till side. Each finding below was fixed
test-first: the test was written, run and seen failing for the stated
reason, then the code was changed and the test passed. Red output is quoted
as printed (long lines shortened, file:line prefixes dropped on some).

### Migration clash: renumbered to 173

`origin/main` took 172 (`172_report_definitions_print.sql`), so this branch's
migration became `173_plugin_cloud_snapshot_retry.sql` with its checksum
pinned again (merge commit 1a81ccb09). A to E need no new migration; F and G
add 174.

### A. A failure that passes lost the event for good

Before: any failed `plugin_event` result was stored as final for its
directive id, and the cloud never queues it again. A plugin that timed out,
had no free call slot, was not on the bus while reloading during an update,
or was switched off for a moment lost the event.

Fix (commit 5e3a23abb):

- `internal/plugineventdeliver`: new `ErrNotReady` / `*NotReadyError{Code}`.
  It covers: the plugin is not active (`plugin_not_installed`); the ask fails
  with `context.DeadlineExceeded` or `context.Canceled` (the till stopping);
  or a port error wraps `ErrNotReady` (`plugin_error`).
- `internal/pages/cloud_plugin_event.go`: the `Ask` port reports these as
  `ErrNotReady`:
  - a runtime state that passes (`plugins.IsPassingCallError`: no free call
    slot, the guest killed at its deadline (wazero exit code for deadline or
    cancel), `ErrModuleNotLoaded`);
  - an unanswered ask when the plugin is not subscribed on the bus.

  A plugin on the bus that answers nothing has declined, and that stays
  final.
- `internal/cloudsync`: `ErrPluginEventNotReady` maps to the internal status
  `not_ready`. `resolvePluginEventTries` counts asks per directive id in
  per-till settings (`cloudsync.event_tries.<id>` = "<tries> <first try>").
  The prefix is in `data.PerTillSettingPrefixes`, so the count never crosses
  the LAN and it survives a restart.
  - Below 5 tries the directive stays pending: nothing is stored or posted,
    and the next tick asks again.
  - On the 5th try the last code (`plugin_error` or `plugin_not_installed`)
    is stored and posted once as `failed`. A re-delivery re-posts it without
    asking.
  - Any final outcome clears the mark. A mark older than 7 days (the
    directive was withdrawn) is swept. The till-busy retry is not counted.

  With the 2-minute tick, 5 tries take about 10 minutes.

Red (`internal/cloudsync`, only the symbols stubbed, a not-ready error still final):

```
--- FAIL: TestTickPluginEvent_NotReadyIsAskedAgainThenFinalOnce/plugin_error
    plugin_event_tries_test.go:42: try 1 posted [map[directive_id:pe-t1 message:plugin_error status:failed store_id:store-1]], want the directive left pending
--- FAIL: TestTickPluginEvent_NotReadyIsAskedAgainThenFinalOnce/plugin_not_installed
    plugin_event_tries_test.go:42: try 1 posted [map[directive_id:pe-t1 message:plugin_not_installed status:failed store_id:store-1]], want the directive left pending
--- FAIL: TestTickPluginEvent_NotReadyThenAnswered
    plugin_event_tries_test.go:81: not ready posted [map[directive_id:pe-t2 message:plugin_error status:failed store_id:store-1]]
--- FAIL: TestTickPluginEvent_WithdrawnDirectivesTriesMarkIsForgotten
    plugin_event_tries_test.go:138: a week-old tries mark was kept
--- FAIL: TestPluginEventTriesPrefixIsPerTill
    plugin_event_tries_test.go:152: cloudsync.event_tries. is not in data.PerTillSettingPrefixes
```

Red (`internal/plugineventdeliver`, only the sentinel declared):

```
--- FAIL: TestDeliver_PassingPluginStatesAreNotReady/call_timed_out
    deliver_test.go:197: got "" err plugin_error, want ErrNotReady with text plugin_error
--- FAIL: TestDeliver_PassingPluginStatesAreNotReady/port_says_not_ready_(no_call_slot,_not_on_the_bus)
    deliver_test.go:197: got "" err plugin_error, want ErrNotReady with text plugin_error
--- FAIL: TestDeliver_PassingPluginStatesAreNotReady/plugin_switched_off
    deliver_test.go:197: got "" err plugin_not_installed, want ErrNotReady with text plugin_not_installed
--- FAIL: TestDeliver_PassingPluginStatesAreNotReady/call_cancelled_(the_till_is_stopping)   (added after, own red run)
    deliver_test.go:198: got "" err plugin_error, want ErrNotReady with text plugin_error
```

Red (`internal/pages`, against the real bus):

```
--- FAIL: TestCloudPluginEvent_PassingStatesAreNotReady/switched_off_for_a_moment
    err plugin_not_installed, want not-ready with code plugin_not_installed
--- FAIL: TestCloudPluginEvent_PassingStatesAreNotReady/not_on_the_bus_(reloading)
    err plugin_error, want not-ready with code plugin_error
--- FAIL: TestCloudPluginEvent_PassingStatesAreNotReady/no_free_call_slot   (also guest_deadline, module_reloading)
    err plugin_error, want not-ready with code plugin_error
```

Green: all of the above now PASS. These also pass:

- `TestTickPluginEvent_DeclineAndRefusalAreFinalAtOnce`: a decline and a
  refusal are posted on the first tick, with no mark.
- `TestTickPluginEvent_TillBusyDoesNotCountATry`.
- `TestCloudPluginEvent_Refusals`: "plugin answers nothing (declines)" and
  "plugin fails for its own reason" are final, not not-ready.
- The existing `TestTickPluginEvent_*` tests.

### B. plugin_event had no first-party check

Before: delivery checked only the namespace, `cloud:directive`,
`events:receive` and the hook.

Fix (commit 5e3a23abb): the Ports gain `FirstParty`, checked after the
namespace. `internal/pages` wires it to `tapFirstPartyCached`. That is the
same gate `cloud_snapshot_put` uses through `cloudRecordsEnv.FirstParty`, and
a refusal is never cached. A plugin that is not a verified first-party
release gets `event_not_allowed`: it is never asked, and its audit row
carries the refusal code, never the payload. Core stays neutral:
`guard-core-neutral.sh` passes, and no plugin id or feature word was added.

Red:

```
--- FAIL: TestDeliver_Refusals/not_a_first-party_release
    deliver_test.go:105: got "{\"result\":\"accepted\"}" err <nil>, want event_not_allowed
--- FAIL: TestCloudPluginEvent_NotFirstPartyIsRefused
    cloud_plugin_event_3162_test.go:192: err <nil> asks 1, want event_not_allowed and no ask
```

Green: both PASS. The other pages tests stand in for a first-party release
with the existing `stubTapFirstParty`.

### C. The reply was cut blindly at 512 bytes

Before: `cut` shortened the compact JSON, which can make invalid JSON.

Fix (commit 5e3a23abb):

- A reply over `MaxAnswerBytes` is refused with the fixed message
  `plugin_error: reply too long` (`MsgReplyTooLong`), status `failed`,
  audit `plugin_error`.
- A reply of exactly 512 bytes passes whole.
- `cut` is removed.

The cloud treats `failed` as "booking unchanged", the same as any plugin
error (ut-cloud `bookinghost.ApplyResult`).

Red:

```
--- FAIL: TestDeliver_LongAnswerIsAFixedMarker
    deliver_test.go:158: got "{\"result\":\"ééé…" err <nil>, want no answer and the reply-too-long marker
```

Green: PASS.

### D. The wording said "the till keeps trying"

That is not true for a snapshot the cloud refused with 400/413: the till does
not send it again until the plugin puts new content. Behaviour is unchanged.

The wording changed (commit fb6855263) in
`status.cloud_sync.data_waiting_hint` (en.json; the en.meta description was
updated, no placeholder) and in step 3 of `web/help/en/claim.md`. Both now
say the till tries again by itself, except for data the cloud turned down,
which waits until the add-on has new data to send.

Red (new assertion in `TestCloudSyncChip_SaysWhenQueuedDataIsNotReachingTheCloud`):

```
--- FAIL: TestCloudSyncChip_SaysWhenQueuedDataIsNotReachingTheCloud
    the hint must say refused data waits for new data, not that the till keeps trying
```

Green: PASS. The docs-shots manifest was regenerated for the claim topic and
the changed surface files.

### E. `cloud:records` had no consent line

This is legal review finding F3. The plugin record is
docs/code-reviews/2026-12-23-online-booking-0.6.0.md in
ut-plugin-page-appointments.

Before: the install and update prompt showed only the bare permission name
`cloud:records`, with no description.

Fix: `permissionDescKeys` maps `cloud:records` to the new key
`plugins.permissions.desc.cloud_records`. The key's en.json text is the
legally approved wording, unchanged. Its en.meta entry has `review: legal`.

Red:

```
--- FAIL: TestDescribePermission_CloudRecordsConsentLine
    plugin_permission_view_test.go:162: describePermission(cloud:records) = {Name:cloud:records SettingKeys: Target: DescKey: Locked:false}, want DescKey "plugins.permissions.desc.cloud_records"
```

Green: PASS. The test also checks the English text word for word.

Legal correction after F (same session): "It sends nothing while that
feature is off or your plan does not include it." was replaced by "While
that feature is off or your plan does not include it, no data is sent. When
you switch the feature off, this till asks the cloud service to delete what
the plugin sent." The test was updated first and seen failing on the old
text (`en text "Send data from this plugin …"`). Then the string and its
meta description were changed, and the test passes.
`guard-i18n.sh` and `guard-i18n-meta.sh` pass.

### F. A snapshot whose upload is switched off is deleted in the cloud

This was a coordinator decision (ADR-0270 section 5). The wire contract is
B2, "Feature off", in the shared booking contract (temp/booking-contract-1223.md).

Before: the per-upload gate only stopped sending, so the cloud kept the last
upload.

Fix (commit e3e51c514; its state handling was redone by G below, so the
first design is described only briefly here):

- A pending-delete table, a `Withdraw` that dropped the queued row and
  recorded the delete, `Put` dropping a pending delete, and deletes only for
  snapshots this till had uploaded (`sent_rev > 0`). G replaced all four.
- `NewHTTPDeleter` sends
  `DELETE …/v1/stores/plugin-records/snapshot?store_id&plugin_id&name` with
  the device bearer credential and no body. How it treats each answer
  (unchanged by G):
  - done: 200, 400, 403 `main_till_required` / `device_credential_required`
    / `consumer_unknown`, 404, 405;
  - pause: 429 (`Retry-After`, floor 60 s, cap 1 h);
  - kept pending: 401, 5xx, any other status, network errors.
- `cloudsync.uploadPluginSnapshots` runs the deletes before the uploads. It
  runs on the main till with complete enrolment only, from the 2 s loop
  and at every check-in. Logs carry counts and answer codes only.

Red (each written first, run against symbols stubbed to do nothing):

```
--- FAIL: TestCloudSnapshotDeleteForPlugin_QueuesDeletesForSentOnly
    plugin_cloud_snapshot_delete_test.go:107: pending deletes [], want only the one the cloud holds
--- FAIL: TestCloudSnapshotWithdraw_… (first version)
    plugin_cloud_snapshot_delete_test.go:36: sent [] err <nil>, want only the sent snapshot
--- FAIL: TestCloudSnapshotSwitchedOff_8637/plugin's_own_setting_off      switched off = false, want true
--- FAIL: TestCloudSnapshotSwitchedOff_8637/cloud:records_revoked         switched off = false, want true
--- FAIL: TestCloudSnapshotSwitchedOff_8637/plugin_switched_off           a plugin switched off must have its snapshots deleted
--- FAIL: TestRunDeletes_SwitchedOffSentSnapshotIsDeletedOnce             calls [], want one delete of p/a
--- FAIL: TestRunDeletes_Answers/{deleted,final_refusal,server_error,network_error,rate_limited}
--- FAIL: TestHTTPDeleter_Request / TestHTTPDeleter_Answers               want a final answer, got <nil>
--- FAIL: TestPluginSnapshotSwitchedOffIsDeletedOnceAndReArmedByAnUpload  dels 0, want one delete once switched off
--- FAIL: TestPluginSnapshotUninstallIsDeleted                            dels 0, want the uninstalled plugin's snapshot deleted
--- FAIL: TestPluginSnapshotDeleteAnswers/{Service_Unavailable,Forbidden,Not_Found}  dels 0
--- FAIL: TestCloudRecordsSnapshotEnv_Wired                               SwitchedOff:<nil>
```

Green: all of these PASS. So do the tests that pass by design (never-sent →
no DELETE; satellite → none) and every existing upload test.

Two things this record states plainly:

- The data test was first written for a "keep the row, disarm it" design.
  The contract then said to drop the row, so the test was rewritten before
  the code changed. The rewritten version's own red run was not captured.
- `TestUninstallQueuesCloudSnapshotDeletes_8637` (plugins) passed at once,
  because the data-layer change it rests on was already in. Its red is the
  data test above.

Decisions (asked of the coordinator, 2026-12-23):

- A 403 with a code the table does not list is kept pending and retried,
  per the "any other status" row. Accepted, still in force.
- "Only snapshots this till uploaded" was accepted first, then replaced by
  the coordinator's G2 (below): every declared function snapshot is deleted
  on switch-off.

### G. Independent review of F: three fixes

The coordinator's independent review of F found three faults. The F state
was redone; migration 174 was rewritten before anything merged or was
pushed (it is `174_plugin_cloud_snapshot_switch.sql` now, checksum
`65f1f074…` after H, pinned; reimport manifest entry renamed).

- G1. Off, on, off again before the new put uploaded left the old copy in
  the cloud, because the queued put cleared the pending delete. Now a
  pending delete is cleared only by the cloud's answer to it or by an
  accepted upload of the same snapshot (`MarkSent`). While both exist: upload
  on, the queued put goes first (its acceptance clears the delete); upload
  off, the delete is sent and the queued put dropped.
- G2. Deletes were sent only for snapshots this till had uploaded. Now
  every declared `purpose: function` snapshot of a plugin that asked for
  `cloud:records` is watched (`plugins.CloudSnapshotDeclared`;
  `CloudSnapshotSwitchState` gives on/off/unknown, unknown on a satellite,
  for an undeclared name or on a read error). Once seen on, a switch-off
  owes one delete, persisted (state `armed` → `pending`); after the cloud's
  answer nothing more is sent until it is seen on again. Uninstall reads the
  manifest first and owes a delete for every snapshot armed, queued, or on at
  that moment. A plugin that never asked for `cloud:records`, or declares no
  function snapshot, gets none; a satellite sends none.
- G3. A delete that stayed pending ended the run before any upload. Now each
  delete has its own backoff (30 s doubling, at most 1 h, tries counted in
  the table) and the run goes on with other deletes and every upload; only a
  429 pauses everything. Kept deletes are logged (codes and counts) and a 401
  is still reported to the refusal tracker; they no longer back off the loop.
- Also: the switch check reads plugin manifests, so it runs at most every
  30 s, not on every 2 s tick. Between checks, a delete whose put is queued
  waits for the next check.

### H. First sight with the grant held (coordinator narrowing of the gap)

A restored, re-enrolled or replacement main till never saw the switch on,
so a snapshot its predecessor uploaded was not deleted. Now, at the main
till's first sight of a declared function snapshot that is off only by the
plugin's own setting while the plugin is active and holds `cloud:records`
(`data.SnapshotSwitchOffGrantHeld`), one delete is owed, once, persisted.
`CloudSnapshotSwitchState` now returns on / off / off-grant-held / unknown.
A new `idle` state (the cloud answered; nothing more until seen on) keeps a
first-sight delete from repeating; migration 174's CHECK gained `idle`
(still unpushed; checksum re-pinned). Uninstall turns an idle snapshot that
is queued or on back into a pending delete.

Red (tests first; the runner passed the new state through as plain off):

```
--- FAIL: TestCloudSnapshotSwitch_FirstSightOffWithGrantHeldOwesOneDelete  queued false err <nil>, want one delete at first sight
--- FAIL: TestCloudSnapshotSwitchState_8637/{all_open,plugin's_own_setting_off:_grant_held,cloud:records_revoked,revoked_and_setting_off,plan…,not_first_party…,plugin_switched_off}
--- FAIL: TestRunDeletes_FirstSightOffWithGrantHeld                          calls [], want one delete of p/held
--- FAIL: TestPluginSnapshotFirstSightOffWithGrantHeld/grant_held,_setting_off  puts 0 dels 0, want exactly one delete
```

Green: all PASS. "Setting on" and "satellite" (cloudsync) and "first sight
without the grant" (data, runner, `TestPluginSnapshotNeverOnIsNotDeleted`)
pass by design.

The full `internal/data` run then failed `TestSchemaTablesAreClassified`:
the new table was in neither the admin nor the non-admin sync list (F's
first table had the same gap; F's checks ran only the targeted tests). It
is now classified non-admin (till-local, main till only, never synced), and
the package passes.

Rule 2 as implemented (the sentence for the contract): "A pending DELETE is
cleared only by the cloud's answer to it or when a PUT of the same snapshot
is accepted; while both are pending, the till sends the PUT first if the
feature is on, and sends the DELETE and drops the queued PUT if it is off."

Red (tests changed first, new symbols stubbed to do nothing):

```
--- FAIL: TestCloudSnapshotSwitch_OffQueuesOneDeleteOnlyAfterOn        queued false err <nil>, want a new delete
--- FAIL: TestCloudSnapshotSwitch_OffOnOffBeforeUploadKeepsTheDelete   pending []: a queued put must not clear the delete
--- FAIL: TestCloudSnapshotSwitch_AcceptedUploadClearsTheDelete        the accepted upload must re-arm the delete
--- FAIL: TestCloudSnapshotSwitch_FailedDeleteWaitsForItsOwnRetry      pending [], want it back with one try counted
--- FAIL: TestCloudSnapshotDeleteForPlugin_QueuesDeletes               pending []
--- FAIL: TestCloudSnapshotSwitchState_8637/{all_open,plugin's_own_setting_off,cloud:records_revoked,plan_lacks…,not_first_party…,plugin_switched_off}
--- FAIL: TestCloudSnapshotDeclared_8637                               declared [], want {com.universaltill.cloudtest availability}
--- FAIL: TestUninstallQueuesCloudSnapshotDeletes_8637/never_put,_but_on  pending [], want one delete for the declared snapshot
--- FAIL: TestRunDeletes_DeclaredSnapshotSwitchedOffIsDeletedOnce      calls [], want one delete of p/a
--- FAIL: TestRunDeletes_QueuedPutGoesFirstWhileOn                     off sends the delete and drops the put
--- FAIL: TestRunDeletes_Answers/{deleted,final_refusal,server_error,unknown_403,network_error,rate_limited}
--- FAIL: TestPluginSnapshotSwitchedOffIsDeletedOnceAndReArmedByAnUpload  dels 0, want one delete once switched off
--- FAIL: TestPluginSnapshotNeverSentButOnIsDeletedOnSwitchOff         puts 0 dels 0, want one delete for the declared snapshot
--- FAIL: TestPluginSnapshotOffOnOff/{off_again_before_upload,upload_accepted}
--- FAIL: TestPluginSnapshotFailingDeleteDoesNotBlockUploads           puts 1 dels 0: the other snapshot must still be uploaded
--- FAIL: TestPluginSnapshotDeleteAnswers/{Service_Unavailable,Forbidden_something_new,Forbidden_main_till_required,Not_Found}
--- FAIL: TestPluginSnapshotSwitchIsCheckedAtMostEveryInterval         switch checked 2 times within the interval, want 1
```

Green: all PASS, with every other test in `internal/data`,
`internal/pluginsnapshotupload` and the cloudsync snapshot tests.
`TestPluginSnapshotNeverOnIsNotDeleted`, the satellite and uninstall
cloudsync tests and `TestRunDeletes_NeverOnOrUnknownDeletesNothing` pass by
design. `TestCloudRecordsSnapshotEnv_Wired` (pages) was updated in the same
step as the wiring, so it had no separate red. Restart: the state is in the
table, so the data tests cover it (each step is a separate repository call
on the same database); the 30 s check spacing is in memory and a restart
checks at once.

### I. Independent review of the core fixes: plugin_event retry

The coordinator's review found the snapshot DELETE logic sound and asked
for these plugin_event fixes.

- I1. The bound counted ticks, and every CloudSyncNow kick runs a tick, so
  5 tries could burn in a minute during a plugin update. Now the bound is
  time: a not-ready directive is asked at most once per minute
  (`pluginEventRetrySpacing`; ticks in between skip it, mark untouched), and
  it is answered failed only when BOTH 5 tries were made AND 2 hours passed
  since the first (`pluginEventMinWait`, which must not be shorter than the
  cloud's 2-hour request lifetime). The mark is "<tries> <first> <last>" on
  the database, so a restart keeps it; an older two-field mark reads its
  first try as the last. The plugin is idempotent per event, so asking again
  is safe, also after a timed-out ask it had already committed.
- I2. Each not-ready ask can block 15 s. After the first not-ready answer
  from a plugin in a tick, that plugin's other plugin_event directives wait
  for the next tick (pending, marks untouched).
- I3. A failed first-party check was final even when the package could not
  be read or verified right now. `tapFirstPartyVerdict` now says yes / no /
  unknown: no reserved prefix, no marketplace key, or a verified release
  without the first-party signature is a final "no"; an unreadable or
  unverifiable package (a package being replaced reads like an edited one)
  or no active build is "unknown", which `plugineventdeliver` turns into
  not-ready (bounded by I1, never delivered meanwhile). So a tampered
  package is answered failed after 2 hours, never delivered. The 30 s pass
  cache is now keyed to the installed build (active version plus the
  manifest file's size and modification time), so an install, update,
  rollback or uninstall makes a cached pass miss. That covers every install
  path without a hook in each, which is why it was done this way rather
  than by clearing the cache in each install, update and uninstall path.
- I4. Decision, no code change: a reply over 512 bytes is a plugin fault. It
  is posted as failed with the fixed message `plugin_error: reply too long`
  (the cloud reads only short results) and audited. The first-party
  plugin's replies are under 300 bytes. The posted message cannot be invalid
  JSON: an answer is posted only after `json.Compact` accepts it, and the
  refusal is a fixed plain message.
- I5 (a). A switch-off now always drops the snapshot's queued row (contract
  B2 rule 1), also for a snapshot never seen on (grant revoked before the
  first look); no delete is owed for it.
- I5 (b). Verified by a test: the tries marks are written without a change
  context, so they never enter the setting history the cloud receives
  (`ChangeLogToUpload`); the prefix is also per-till (never LAN-synced). No
  other path uploads settings in bulk from this till (searched `SettingsRepo.All`
  callers: the settings page and the settings service only).

Red (tests first):

```
--- FAIL: TestTickPluginEvent_NotReadyIsAskedAgainThenFinalOnce/{plugin_error,plugin_not_installed}  try 5 posted [… status:failed …], want the directive left pending
--- FAIL: TestTickPluginEvent_KicksWithinTheSpacingAskOnce        5 kicks within a minute asked 5 times, want 1
--- FAIL: TestTickPluginEvent_HungPluginIsAskedOncePerTick         one tick asked a hung plugin 3 times, want 1
--- FAIL: TestDeliver_FirstPartyUnverifiableIsNotReady             err event_not_allowed, want not ready (plugin_error)
--- FAIL: TestPluginEventPorts_FirstPartyVerdict                   ok false err <nil>, want not ready
--- FAIL: TestTapFirstPartyVerified_RealSignatures (verdict part)  …payment-lookalike: verdict 0, want 2 (and forged, not-ours, good)
--- FAIL: TestTapFirstPartyCache_ReplacedBuildIsCheckedAgain       checks 1: a replaced build passed on the old entry
--- FAIL: TestCloudSnapshotSwitch_OffDropsTheQueuedRowWithoutADelete  rows [{a …}]: a switch-off must drop the queued row
```

Green: all PASS. `TestTickPluginEvent_TriesMarkIsNotUploaded` (I5 b) passed
at once, as a check of existing behaviour. `TestTickPluginEvent_NotReadyThenAnswered`
now moves its clock past the spacing before the second ask, as the new rule
requires.

Gate finding after I: `guard-deadcode-baseline` reported
`resetPluginSnapshotObserved` (added with the G switch-check spacing) as
unreachable in the build: it is a test helper, so it moved to the cloudsync
test file next to `resetPluginSnapshotHold`. The earlier full guard run on
5d6f2ffb0 did not flag it; why is unverified.

### S. Review of the I commits: two should-fix items

- S1. The plugin_event port ran the first-party check twice (the cached
  check, then the verdict) and only an "unknown" from the second call was
  not ready. Mid-update the first could see no manifest and the second
  verify as yes, giving a final `event_not_allowed`. Now one verdict
  (`tapFirstPartyVerdictCached`, the same 30 s pass cache keyed to the
  installed build) and one branch: yes, no (final), unknown (not ready).
- S2. Clock changes. A clock set back made "now - last" negative, so the
  event waited until the clock caught up and never became final. Now a last
  ask after now does not hold it back, a first ask after now is moved to
  now, and the stale sweep judges a mark by its distance either way. For a
  clock jumping forward, the 2 hours are no longer "now - first": the mark
  keeps the time this till saw pass between its own asks, each gap capped at
  10 minutes (`pluginEventGapCap`), and final needs that to reach 2 hours
  as well as 5 tries. With asks at most once a minute, that is at least 13
  asks over 2 hours or more. Marks are "<tries> <first> <last> <time seen>";
  older two- and three-field marks read as no time seen, so they never end
  early. The stale-mark sweep now runs once per tick (one prefix read), also
  when no event is not ready.

Red (tests first, new names stubbed to the old behaviour):

```
--- FAIL: TestPluginEventPorts_FirstPartyVerdictAskedOnce/yes_then_unknown  ok false err <nil>, want yes
--- FAIL: TestTickPluginEvent_ClockBackIsAskedNextTick              after the clock went back: calls 1 posted [], want asked again and pending
--- FAIL: TestTickPluginEvent_ClockForwardIsNotFinalAfterQuickAsks  ask 5 after a 5 h jump posted [… status:failed …], want pending
--- FAIL: TestParsePluginEventMark_OldForms                         the four-field mark did not parse
--- FAIL: TestTick_SweepsStaleTriesMarksEveryTick                   old: kept true, want false; future: kept true, want false
```

These passed at once, because the old code already behaved that way:
`TestTickPluginEvent_TwoHoursFewerThanFiveTriesIsNotFinal`,
`TestTickPluginEvent_HeldBackIsAskedNextTick`, the other two sub-cases of
`…VerdictAskedOnce`, and the rewritten `…NotReadyIsAskedAgainThenFinalOnce`
(asks 10 minutes apart). `TestTapFirstPartyVerdictCached_ReusesAPass` was
written after the code.

Green: all PASS.

### Final review of d0bc845dd (2026-12-23)

An independent Opus Tester and Reviewer checked d0bc845dd. Verdict: no
blocker. Its gate, as it reported it:

- gofmt, `go build ./...`, `go vet` and golangci-lint clean.
- 216 of 229 ci.yml steps pass on macOS; the 12 that need Linux tools
  (GNU sed/date, PyYAML, jq) pass in Linux containers. 216 + 12 is 228: the
  report does not say which step the 229th is.
- All Go test groups pass, except `channelactions`
  `TestVendoredSchemaIsCurrent`, which fails only against the stale local
  `../ut-docs` and passes against ut-docs `origin/main`.
- Migrations 173 and 174 follow main's 172, with their checksums pinned.

Before these fixes origin/main (422b8749d) was merged in, with no
conflicts. Main added no migrations, so 173/174 stay contiguous and the pins
are unchanged.

Fixes:

- Should-fix (test). Nothing proved that `tapFirstPartyVerdictCached` caches
  only a "yes": a mutation that cached every verdict survived, and with it a
  cached "unknown" read as "yes" for 30 s. New test
  `TestTapFirstPartyVerdictCached_NoAndUnknownAreNotCached`: the stub answers
  unknown, then no, then yes; it must be asked 3 times and each call must
  return its answer.
- New test `TestTickPluginEvent_LongGapCountsOnlyTheCap`: one gap of 12 h
  between two asks adds exactly `pluginEventGapCap` (10 min) of time seen.
- `TestTickPluginEvent_ClockForwardIsNotFinalAfterQuickAsks` now also
  asserts the number of calls to the plugin after every tick.
- Stale comments rewritten in `internal/cloudsync/plugin_event.go`
  (`ErrPluginEventNotReady`, the constants block, the doubled
  `forgetStalePluginEventTries` comment) and `internal/pages/tap_provider.go`
  (`tapFirstPartyTTL`, `tapFirstParty`, `tapFirstPartyVerdictFn`). They had
  described 5 tries, 2 hours since the first ask, and a second verdict call
  after a failed check.

The code already behaved correctly, so both new tests passed at once. They
were proved real by applying a mutation for a moment and then restoring the
code.

Red with every verdict cached (`v != firstPartyYes ||` removed from the
cache store), where verdict 1 is yes and 2 is no:

```
--- FAIL: TestTapFirstPartyVerdictCached_NoAndUnknownAreNotCached (0.02s)
    tap_first_party_test.go:381: call 2: verdict 1, want the stub's 2
```

Red with the cap removed (`m.seen += gap`):

```
--- FAIL: TestTickPluginEvent_LongGapCountsOnlyTheCap (0.58s)
    plugin_event_tries_test.go:301: mark "2 2030-01-10T10:00:00Z 2030-01-10T22:00:00Z 12h0m0s": tries 2 seen 12h0m0s, want 2 tries and 10m0s seen
```

Green: both PASS with the code restored. The clock-forward test passes with
the new call count.

### Accepted without change

- A hung plugin now produces about one audit row and one warning per minute
  for at least 2 hours.
- A timed-out plugin call may still be running when the next ask comes; the
  runtime's call slots and the plugin's own transaction decide what happens
  (unverified).

- A DELETE can be sent while the feature is back on when nothing is queued;
  the page reopens on the plugin's next put (at most 15 minutes). Contract
  B2 rule 2 now reads "cleared only by the cloud's answer or an accepted
  PUT" (coordinator).
- A pending DELETE stays while the cloud keeps refusing the PUT; the cloud's
  sweep covers it.
- A snapshot renamed by a plugin update gets no DELETE for its old name; the
  cloud's 72 h / 90 day rules cover it.
- The DELETE backoff is 30 s doubling to 1 h, not B2's wording; the
  coordinator aligns the contract.
- The cloud will re-queue the announcement of a cloud-confirmed booking whose
  delivery failed (being built on the cloud side), so a final failed answer
  after 2 hours no longer loses an instant-mode booking.

- A put that lands in the moment between the switch check and the switch
  being recorded off is dropped with the queued row; the plugin puts again
  on its next trigger (coordinator note on F).
- Remaining gap after H: a plugin whose `cloud:records` grant was revoked
  before this till first looked gets no delete from this till (declined at
  install cannot be told apart from revoked); the cloud's own 72 h / 90 day
  rules cover it.
- While the upload is on but the queued put is refused or held by the
  cloud's gate, a pending delete waits behind it; the cloud keeps its old
  copy until the put is accepted or the switch goes off.
- The till hands events for one plugin over one at a time. Behind a plugin
  that is not ready, N queued events can therefore take about N x 2 h
  before the last one gets its final answer. The cloud re-announces a
  booking for up to 24 h before the visit, which covers this (final review
  of d0bc845dd).

- A till with no `sync.primary_url` that the cloud does not treat as the
  main till retries hourly, with an amber chip. The chip says the data is
  waiting; selling is not affected.
- After a gate re-opens, the upload can be up to 1 h late (the 403/404
  retry interval).
- Plugin stderr goes to the till log as it is. This is the runtime's
  existing behaviour for every plugin, not specific to this branch.

## Known follow-ups

- A snapshot put refused by the gate leaves no log line and no audit row.
- A marketplace install that fails before the network returns a generic
  retryable error and logs nothing (`internal/pages/plugin_api.go`, near
  `handleInstallFromMarketplace`).
- Released tills need the first-party publisher key compiled in before
  `cloud:records` is ever granted (ut-docs#8428).

## Cloud mirror

`internal/cloudsync/cloudsync.go` is listed in `scripts/ci/cloud-mirror-files.txt`,
so the PR description must link the matching ut-cloud PR
(`guard-cloud-mirror-link.sh`).
