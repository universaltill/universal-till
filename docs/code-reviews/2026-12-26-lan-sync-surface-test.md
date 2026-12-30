# 2026-12-26 — LAN sync surface test

Adds one regression test; no behaviour
change. It passes against `main` as it stands.

## What is pinned

`internal/pages/lan_surface_sweep_test.go`:

- `TestLANSyncRoutesRefuseWithoutCredential` discovers every registered
  `/api/sync/` route from the source, then calls each one from an
  off-device address with no bearer and with a wrong bearer. Every route
  must answer 4xx or higher in both cases. This locks in the network guard
  so a later route addition cannot silently answer an unauthenticated
  request from the shop network with success.
- Verified: `go test ./internal/pages -run
  TestLANSyncRoutesRefuseWithoutCredential -count=1` → ok, exit 0 (all
  discovered routes refused; a wrong bearer returns 401/403).

No production code changed.
