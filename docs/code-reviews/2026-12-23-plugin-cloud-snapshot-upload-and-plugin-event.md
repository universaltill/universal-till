# Review: main till uploads plugin cloud snapshots; plugin_event directive reaches its plugin (ut-docs#8637, ut-docs#3162)

Date: 2026-12-23. Lane: debug mode (built and driven on the Mac against a local debug cloud).

Branch: `debug/online-booking` (universal-till). Diff: `git diff origin/main...HEAD`.

## What the branch does

1. Upload step of the plugin cloud snapshot queue (ut-docs#8637). The queue
   repository gains `Sendable`, `MarkSent`, `MarkRefused` and `Overdue`;
   migration `171_plugin_cloud_snapshot_retry.sql` adds `retry_at` (checksum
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
   asks that one plugin. Its JSON answer (cut at 512 bytes) is the result
   message. The audit row carries plugin, event and result, never the payload.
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
  the plugin again. A till-state failure (`till_busy`) leaves it pending.

## Tests

The developer reported each of these red before the code; this record does not
claim more than that report and the tests passing now.

- `internal/cloudsync/plugin_snapshot_upload_8637_test.go`
- `internal/cloudsync/plugin_event_3162_test.go`
- `internal/data/plugin_cloud_snapshot_upload_test.go`
- `internal/db/shipped_migrations_test.go` (checksum pin for migration 171)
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
