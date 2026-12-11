# Review: red "No internet" chip next to "Synced 1 min ago" (2026-12-11)

Live incident: a Samsung Galaxy Tab A8 LTE (SM-X205), Android till app v0.39.0,
Wi-Fi with working internet, showed the red chip "No internet" while the same
status bar said "Synced 1 min ago". The cause is not yet known: netreach and
netaccess are identical between v0.38.0 and v0.39.0, so this is probably not a
v0.39.0 regression. This change makes the cause visible and stops the false
claim; it does not fix the unknown root cause.

## Change

1. internal/netreach: the Monitor records the last probe failure as a closed
   code (dns, timeout, refused, no_route, tls, proxy, blocked, other) and when
   the probe ran. Never the URL, host, IP or error text. One log line per
   change of code (cloud Monitor only) goes into the log ring.
2. GET /ui/net-status gains `reason`, `checked_at` and `last_sync_age_s`
   (additive; `cloud_reachable` unchanged; demo/disabled monitor gives nulls).
   The age is computed on the till so a skewed device clock cannot distort it.
3. base.html: a cloud check-in younger than 5 minutes overrides a failed probe
   and a false navigator.onLine for the "No internet" display (not on a till
   with a main-till link, ut-docs#2742 semantics unchanged). Without a recent
   check-in the chip behaves as before. The chip tooltip shows the reason code
   (new key status.no_internet_reason).
4. Bug-report bundles carry `net_reach_reason` in meta.json.

## Decisions and deviations

- netaccess has no private-address refusal, only the demo-till refusal, so the
  class is named `blocked`, not `blocked_private_address`. `no_route` was added
  (network/host unreachable) because it is the common Wi-Fi-without-uplink case.
- A recent check-in overrides only the failed probe, not a false
  navigator.onLine: the light keeps reading Offline then, because sales are
  recorded offline from it (ADR-0044 D1; see review finding 1).
- Four golden pages (salon, items demotion) were regenerated: their only diff
  is this change in the shared status-bar script and attribute.

## Tests

- netreach: reason class per error kind, monitor records reason and time, a
  success clears the reason, nil monitor.
- pages: payload shape, nulls when unknown, reason only while unreachable,
  future sync clamps to 0.
- issuereport: net_reach_reason round-trips in meta.json.
- e2e (Chromium, real till): probe false + sync 60 s => Online; probe false +
  sync 600 s => No internet with tooltip; never synced => No internet;
  navigator.onLine false + sync 60 s => Offline.

## Not verified

The real Android WebView was not tested; neither was a device with the
failing probe. Whether navigator.onLine is false there, or the probe fails
(a candidate worth checking first: Go's resolver on Android), stays open until
the reason code arrives from the tablet.

## Independent review (2026-12-11): changes requested, all applied

Verified by the reviewer: /ui/net-status needs a session (303 to /login); no
host, IP, URL or error text leaks; fiscal known-offline and signer probes are
untouched; goldens clean; revert-checks fail as expected; a driven run showed
reason dns/timeout, the chip No internet with tooltip, and a recent check-in
giving Online.

1. MEDIUM: the recent-sync override beat navigator.onLine false, so the chip
   said Online while sales were recorded offline. Fixed: recentSync() is
   applied only in the online, not linked, probe-false branch; the e2e case
   now expects Offline; help sentence and topic hash adjusted.
2. LOW: a last_checkin_at in the future returned age 0. Fixed: more than 120 s
   ahead gives null, up to 120 s ahead gives 0; test (1 h ahead null, 30 s
   ahead 0).
3. LOW: a probe cut off by shutdown recorded a reason and logged a warning.
   Fixed: it only clears inFlight; test added.
4. LOW: the help text promised long-press; title tooltips do not show on
   long-press in an Android WebView. Reworded: reason shown on mouse hover and
   in the bug report and log.
5. Nit: the handler read the check-in with a background context; it now uses
   the request context.

Not verified: real Android WebView (SM-X205), demo mode, German and RTL render.
