# Review: cloud-links answer encoded once per fingerprint, gzip when asked (ut-docs#8088 F5)

- **Date:** 2026-12-12
- **Card:** universaltill/ut-docs#8088, item F5 (cloud-links bundle size, the open item left by the F6 review `2026-12-12-pull-tick-unreachable-main-8088.md`).
- **Branch:** `perf/8088-cloud-links-gzip` (base origin/main 96cf954)
- **Roles:** BA + Architect design by the orchestrator; Dev by a separate dev agent (test-first: the new tests were compile-red before the code); Tester by a separate agent (PASS, mutation-checked). Independent review by a different model in a separate agent, which did not write the code.
- **Pre-flight:** help topic n/a (background LAN sync between tills, nothing a shop owner sees or does); en.json n/a (no new strings, one log line only); migration n/a (no schema change); `docs/data-model.md` updated (the cloud-links sentence); ut-docs reference n/a (no contract or wire-shape change: same JSON after decompression, standard HTTP content negotiation); ADR n/a (ADR-0162 §4 amendment unchanged: fingerprint, `have`/`unchanged` and full-set convergence are untouched; a delta/bucketed mode would need an amendment first); README n/a; cloud mirror n/a (`sync_admin.go` and the new file are not in `scripts/ci/cloud-mirror-files.txt`); follow-ups listed below for the card.

## What changed
- **Before:** `GET /api/sync/cloud-links` took the (already generation-cached) bundle from `SyncCloudLinksRepo.Dump` but ran `json.NewEncoder` over the whole set on every request whose `?have=` missed, and sent it uncompressed. Nothing logged the size. Measured: 5,000 links = 2.52 MB plain per changed answer per replica.
- **After:** new `internal/pages/sync_cloud_links_wire.go`. `cloudLinksWire.body` encodes the answer once per bundle fingerprint (a content hash from `CloudLinksBundle.Fingerprint`, so a cache hit always matches the rows) under a mutex, appends the `\n` `json.Encoder` wrote, gzips it once at `BestSpeed`, and keeps both byte slices. `writeCloudLinks` sends the gzip bytes with `Content-Encoding: gzip` when the request accepts gzip, the plain bytes otherwise, always with `Vary: Accept-Encoding` and an exact `Content-Length`. A bundle of 20,000+ links or 8 MiB+ logs one warning (rows, raw bytes, gzip bytes, "ut-docs#8088") at most hourly per process. The `?have=<current fp>` answer is unchanged (small, plain, not cached). Auth, 409-from-a-replica and the 500 paths are unchanged. Replica code (`fetchCloudLinks`, `applyCloudLinks`) is untouched.

## Design choice
Picked: cache encoded + gzip bytes per fingerprint, plus a size warning. No migration, no wire change, every row still sent on every changed answer (a replica always converges; a promoted replica missing a link would duplicate rows in the cloud), and older replicas benefit at once because Go's default transport already sends `Accept-Encoding: gzip` and decompresses transparently.

Rejected:
- **True delta** (per-row change sequence + delete tombstones + epoch/full-resync fallback): needs a migration with triggers, a new `?since=` wire mode, a delta `Apply` that keeps the keep-on-invalid-row and delete-then-re-point invariants, tombstone pruning and an ADR-0162 §4 amendment. Each piece is a place a link can silently go missing; well over one pass.
- **Bucketed fingerprints** (hash(entity, cloud_id) mod 256; fetch only changed buckets): no migration and real convergence, but a new wire mode, per-bucket Apply scoping and N round trips. The better follow-up if the warning ever fires.
- **A row cap**: rejected outright, a capped bundle makes `Apply` delete links.

## Wire compatibility
- New main, old replica: the old replica's transport asks for gzip and decompresses; JSON identical. A client sending no Accept-Encoding (or refusing gzip) gets plain JSON as before.
- Old main, new replica: replica code unchanged, so today's behaviour (plain JSON, or 401/404 from a pre-#7183 main).
- HEAD: the `GET` pattern also serves HEAD; headers (including `Content-Length` of the variant that GET would send) are right and net/http drops the body.

## Findings
Reviewer: a different model from the author, separate agent. Read the diff, the repo's `Dump` cache and `Fingerprint`, `fetchCloudLinks`, the sales-mirror gzip precedent; checked there is no global compression middleware (no double gzip); ran the tests with `-race`.

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | low | `writeCloudLinks` chose gzip with `strings.Contains(Accept-Encoding, "gzip")` (copied from `writeSalesMirrorData`), so a client sending `gzip;q=0` (an explicit refusal, RFC 9110 §12.5.3) still got a gzip body it may not decode. No till client sends that today (Go's transport sends plain `gzip`), but the handler is the server half of a contract. | **Fixed:** new `acceptsGzip` parses the comma list, matches `gzip`/`x-gzip` case-insensitively and honours `q` (`q=0`, unparsable q, `identity`, `*` → plain; plain is always a valid answer). Tests `TestCloudLinksAcceptsGzip_8088` (table) and `TestCloudLinksEndpoint_PlainWhenGzipRefused_8088` (real handler). The endpoint test was seen **red** with the old substring test restored ("Content-Encoding = \"gzip\" for a refused gzip"), green with the fix. |
| R2 | nit | Two concurrent requests holding different bundles (one Dump just before a generation bump, one after) can overwrite each other's cache entry, causing one extra encode. Each request still serves exactly the bundle it dumped. | Accepted: transient, correct, bounded by one encode per interleaving. |
| R3 | nit | The mutex is held during the encode + gzip, so concurrent first requests for a new fingerprint queue behind one encode. | Accepted: that is the point (one encode per fingerprint); the alternative is N parallel encodes of the same bytes. |
| R4 | nit | The main now holds bundle + raw + gzip copies of the set (~1.2x the plain JSON on top of the Dump cache). | Accepted for now (out-of-scope line below). |
| R5 | info | `writeSalesMirrorData` (sync_sales_mirror.go) has the same substring `Accept-Encoding` test. | Not changed here (outside this card's diff); one-line follow-up below. |

Test quality: the endpoint tests drive the real `registerSyncAdmin` handler on an `httptest` server with a `DisableCompression` transport, so they see wire bytes; the round-trip test uses a default-transport client through the real `fetchCloudLinks` + `applyCloudLinks` with 1,200 links (more than one 500-row apply chunk). The warning test uses a fixed 2030 date (outside the 60-day fixed-date window) and an injected clock.

## Verification
- Tester (separate agent): PASS. Mutations, each restored after: no gzip branch → `GzipWhenAccepted` red; no fingerprint cache → `EncodesOncePerFingerprint` red; always gzip → `EncodesOncePerFingerprint`, `GzipWhenAccepted`, `PlainWithoutAcceptEncoding`, `UnchangedStaysSmall` red. Size at 5,000 links (uuid cloud and local ids): plain 2,520,998 B, gzip (BestSpeed) 418,623 B, ratio 0.17. gofmt clean, `go build ./...`, vet, golangci-lint 0 issues; guards data-access, i18n, fixed-dates, core-neutral, private-repo-links, mail-addresses, compliance-claims, competitor-naming green. `go test ./...`: 156 packages ok; only `internal/plugins` hit the 10-minute timeout (wasm-slow sandbox, package untouched by this diff). shellcheck not installed (no shell file changed).
- Reviewer after the R1 fix: `go test ./internal/pages/ -run 'CloudLinks|8088|7183' -count=1` ok (also with `-race`), `gofmt -l .` clean, `golangci-lint run ./internal/pages/...` 0 issues.
- No driven two-till run: backend LAN sync with no UI; the round-trip test covers fetch + apply over real HTTP.

## Follow-ups (for ut-docs#8088)
- Incremental transfer (bucketed fingerprints, or per-row sequence + tombstones), only if the size warning fires on a real till; needs an ADR-0162 §4 amendment first.
- Replica-side `Apply` still reads its whole `cloud_links` per changed bundle (O(n) CPU; writes stay O(changes)).
- Main memory holds bundle + raw + gzip copies; acceptable at 30k links, revisit with the incremental follow-up.
- Compressing the other sync GETs (admin/plugins bundles) — separate card if wanted.
- `writeSalesMirrorData` should use `acceptsGzip` too (R5).

## Verdict
Ship after the R1 fix (in the working tree). F5 can be ticked on ut-docs#8088 with the follow-ups above as card lines.
