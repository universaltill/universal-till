# Shop details / address countries - Tester notes (2026-12-13)

Driven run, branch feat/shop-details-address-countries (HEAD 5110657ca). No full suites rerun (orchestrator did).
Setup: `go build -o $T/new .`; origin/main binary built in a temp worktree; env `UT_AUTH=off UT_OPEN_BROWSER=0 UT_LAN_DISCOVERY=0 UT_UPDATE_CHECK=0 UT_NEVER_REGISTER=1`,
`UT_DATA_DIR=<mktemp> UT_LISTEN_ADDR=127.0.0.1:19187`. Auth off as in e2e/run-till.sh (so owner login was not exercised).

| Item | Result |
|---|---|
| origin/main binary creates DB at migration 150 | PASS |
| This branch's binary on that DB (upgrade) -> schema_migrations max 157; setting_change_log + customer_address tables present | PASS |
| Branch binary on fresh DB -> max 157 | PASS |
| GET /settings, /settings/recent-changes, /customers, /customers/new, /about, /about/licences | 200 each (upgrade + fresh) |
| /about shows GeoNames, "Copyright (c) 1991-Present Unicode, Inc." (+ Unicode License v3), Royal Mail copyright and database right 2010-2026 | PASS |
| Shop details form (#settings-shop-details): `data-testid="shop-details-send-note"` one-line note present; no hx-get/hx-trigger inside the form (the only hx-get on /settings is the unrelated shop-details-notice mount in the page shell, `every 300s`) | PASS |
| POST /ui/customers (full address, with Origin header) | 303; customer listed on /customers; also fresh DB 303 |
| POST /api/customers/quick-add: valid 200 (id returned); same phone again 409 duplicate_customer; empty name 400 invalid_name; Origin evil.com 403; Sec-Fetch-Site cross-site 403 | PASS |
| Server logs: no [ERROR], panic, template error or 5xx (upgrade and fresh) | PASS |

Unverified: real owner login/session (auth off), cashier quick-add gating, address lookup against live Universal Till/OpenStreetMap (network),
visual look of any page (no screenshots read), RTL/dark/kiosk. No extra Go tests written; no gap found.
Cleanup: servers killed, temp worktree and temp dirs removed. Nothing committed.
