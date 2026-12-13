# Review: sales mirror honours a refused gzip (`gzip;q=0`) (ut-docs#8140)

- **Date:** 2026-12-13
- **Card:** universaltill/ut-docs#8140, first line only (follow-up F5 of ut-docs#8088). The two conditional lines (incremental cloud-links transfer, replica Apply memory) stay open on the card; they need an ADR-0162 §4 amendment first.
- **Branch:** `fix/8140-sales-mirror-accepts-gzip` (base origin/main dbf9e8a)
- **Roles:** one-file fix, so BA/Architect/Dev were done by the orchestrator, test-first `[no-subagent: one-function fix with an existing helper and precedent]`. Tester and Reviewer were separate agents on a different model from the author.
- **Pre-flight:** help topic n/a (till-to-till LAN sync, nothing a shop owner sees); en.json n/a (no strings); migration n/a; ut-docs reference n/a (standard HTTP content negotiation, same JSON after decoding, no wire-shape change); ADR n/a; README n/a; cloud mirror n/a (`internal/pages/sync_sales_mirror.go` is not in `scripts/ci/cloud-mirror-files.txt`); follow-ups stay on the card.

## What changed
- **Before:** `writeSalesMirrorData` gzipped whenever `Accept-Encoding` merely contained `gzip`, so `gzip;q=0` (an explicit refusal) and unrelated codings like `notgzip` still got gzip. It set `Vary` only on gzipped answers.
- **After:** it uses `acceptsGzip` (`sync_cloud_links_wire.go`, ut-docs#8088), so q-values and `x-gzip` are handled, and it sets `Vary: Accept-Encoding` on every success answer, like `writeCloudLinks`.
- Clients: the replica puller (`sync_sales_mirror_pull.go`) uses Go's transport, which sends `Accept-Encoding: gzip` and decompresses itself. Its behaviour doesn't change.

## Verification
- New `internal/pages/sync_sales_mirror_gzip_8140_test.go` (8 cases): red without the fix (Vary missing; gzip for `gzip;q=0`, `gzip;q=0, identity`, `gzip; q=0.000`, `notgzip, br`), green with it. Re-verified by both the Tester and the Reviewer.
- Tester mutations: dropping the Vary line and restoring `strings.Contains` both turn it red.
- `go build ./...`, `go vet ./internal/pages`, `gofmt -l`, `golangci-lint run ./internal/pages/...` (0 issues), `go test ./internal/pages -run 'SalesMirror|CloudLinks'`, `go test ./internal/fleetlink/... ./internal/data/...`, `guard-data-access.sh`, `guard-fixed-dates.sh` all pass.
- Gap (accepted): no route-level test through the mux. The two callers pass `w`, `r` and the page straight through, and the existing harness doesn't touch encoding.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | low | `writeSalesMirrorError` sets no `Vary` | Accepted. Error bodies are plain JSON whatever the header says. |
| 2 | nit | No test case for `*`, upper-case `GZIP` or a malformed q | Accepted. `acceptsGzip` is pinned by the ut-docs#8088 test. |

**Verdict:** approve.
