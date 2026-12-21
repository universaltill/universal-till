# Review: boot cleanup of stale cloud-hosted install rows (ut-docs#7769 follow-up)

Date: 2026-12-21. Branch `fix/7769-cloud-plugin-store-1220`. Follow-up to PR #2886.

## What changed
- An older wip for ut-docs#7769 was merged; every conflict keeps main's version (the detail-page cloud panel, type label fallback, plans URL and help reached main through #2886 in a later shape). Dropped as superseded: `CapWebShopSync`/`CapMarketplaceChannels` (main gates channels with `entitlement.PlanAtLeast`) and edits to the unrendered `plugin_filters`/`plugin_list` partials.
- Kept: at boot, `clearCloudHostedStatusAtBoot` (internal/app) deletes the FAILED `plugin_install_status` rows of listings the cached catalogue marks cloud-hosted (`plugins.ClearCloudHostedInstallStatus`, `data.InstallStatusRepo.DeleteFailedForListings`, one statement). Never fetches, never fatal. Why it matters: the store tile already ignores such rows, but the heartbeat still reports every failed row to the cloud as an install error.

## Independent review (Fable)
0 BLOCKING. SHOULD-FIX, both fixed:
1. The delete removed rows in any state, including `active` (the listing-to-plugin mapping used by sync, updates and revocation). Now `state = 'failed'` only; the test adds an active row of a cloud listing that must survive.
2. The boot wiring was untested. Added `TestClearCloudHostedStatusAtBoot` (no cached catalogue: nothing cleared; cached catalogue: only the cloud listing's failed row goes).
NITs fixed: single `IN (...)` statement instead of a per-id loop; comment says "at each boot"; the test uses the migrated test DB instead of hand-written DDL.

## Tests (red, then green)
- `go test ./internal/plugins/ -run ClearCloudHosted`: red with the implementation at origin/main (build failure: undefined `ClearCloudHostedInstallStatus`); red with the delete stubbed out (`cleared 0, want 2`); red before the state filter (`cleared 3, want 2`); green after.
- `go test ./internal/app/ -run ClearCloudHostedStatusAtBoot`: red with the boot hook short-circuited (both rows kept), green after.
