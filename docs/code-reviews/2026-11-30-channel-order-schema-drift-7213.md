# Review: channel-order schema drift (ut-docs#7213)

Branch `fix/7213-channel-order-schema-drift` (uncommitted diff at review time).
Combined independent Tester + Reviewer: Opus 5.5 (did not write the code), 2026-11-30.

Pre-flight: diff read in full; schema (`ut-docs/reference/contracts/channel-order-v1.json`) and
`sales-channel-v1.md` §14 item 3 / §5.1 version gate read; vendored `testdata/channel-order-v1.json`
is byte-identical to ut-docs main (re-vendored on main in d635a243); no migration, SQL, money, i18n,
UI, help or plugin-signing surface touched; no seed/test data names a real shop; no secrets.

## What shipped
- `internal/cloudsync/channel_order_directive.go`: `delivery` accepts the three optional keys the
  re-vendored schema added (`aggregator`, `channel_link_ref`, `origin_channel`) and validates them as the
  schema does (string, length 1..32 / 1..128 / 1..32, `^[a-z0-9-]+$` on `aggregator` and
  `origin_channel`). They are not stored. Before this, a schema-valid aggregator order was refused
  "delivery has an unknown field".
- `TestChannelOrderDecoderMatchesContractSchema_NestedObjects`: field-set parity, both directions,
  between schema and decoder for `delivery`, `delivery.fees[]` and `lines[].modifiers[]` (top level
  and line were already covered).
- `TestDecodeChannelOrder_AggregatorFields`: accept, 11 refusals, and max-length edges.
- `.github/workflows/ci.yml` e2e job: runs `TestChannelOrderVendoredSchemaIsCurrent` with
  `CHANNEL_ORDER_SCHEMA` pointed at the job's `.docs-hub` ut-docs checkout, gated on
  `DOCS_READ_TOKEN` like the checkout step, and fails unless the `--- PASS:` line is present (so a
  skip, a missing file or a drift all fail).

## Findings
| # | Severity | Finding | Outcome |
|---|---|---|---|
| F1 | nit | `channel_order_directive.go:420` `r.str` counts bytes; schema `maxLength` counts characters. For `channel_link_ref` (no pattern) a schema-valid non-ASCII value of 65..128 characters but >128 bytes would be refused. `aggregator`/`origin_channel` are ASCII by pattern, so bytes = characters there. | Accepted: the field is an opaque aggregator id (ASCII in practice), the refusal is fail-safe, and it matches the decoder's existing byte convention (`courier_ref`, `pickup_code`, `note`). |
| F2 | nit | `ci.yml:1062` GitHub's default `run` shell is `bash -e` without `pipefail`, so `go test ... \| tee` hides go test's exit code. | Accepted: the following `grep -q '--- PASS: ...'` is what gates; verified it fails on drift and on a missing file. An explicit `set -o pipefail` would only make the intent clearer. |
| F3 | info | Without `DOCS_READ_TOKEN` the step is skipped; only the job's existing generic warning says so. | Accepted: same as the neighbouring docs-hub steps. |
| F4 | info | The gate compares against ut-docs `main`, so a schema change merged in ut-docs turns every universal-till PR's e2e job red until the copy is re-vendored. | Intended (card AC: the next drift fails a PR). The ut-cloud copy (§13.9) is out of scope here. |
| F5 | info | Not storing the three keys. | Acceptable: §14 item 3 lists them as optional delivery keys with no storage duty; they carry no contact data; the schema descriptions call them informational. |

No must-fix findings.

## Verification (commands run, results)
- `gofmt -l internal/cloudsync`: no output.
- `go vet ./internal/cloudsync/`: ok.
- `go test -count=1 ./internal/cloudsync/ -run 'ChannelOrder|DecodeChannelOrder|Tick_ChannelOrder'`: ok.
- `CHANNEL_ORDER_SCHEMA=../ut-docs/reference/contracts/channel-order-v1.json go test -count=1 -run '^TestChannelOrderVendoredSchemaIsCurrent$' -v ./internal/cloudsync/`: PASS; the step's grep matches.
- `bash scripts/ci/guard-fixed-dates.sh`: no fixed date in 2026-11-30..2027-01-29.
- `ci.yml` parses as YAML (`yaml.safe_load`).
- TDD red re-verified inline (backup, revert, run, restore, sha256 check `OK`):
  - `channel_order_directive.go` reset to HEAD: `TestDecodeChannelOrder_AggregatorFields` fails
    "refused: delivery has an unknown field: aggregator"; `..._NestedObjects` fails for all three
    schema delivery fields.
  - keys kept, validation loop removed: all 11 refusal cases fail "want a refusal".
  - Restored; file checksum matches the pre-revert copy.
- CI step simulated under `bash -e` with `RUNNER_TEMP` set: schema with one byte appended → exit 1;
  `CHANNEL_ORDER_SCHEMA` pointing at a missing file → exit 1; current schema → exit 0.

## Not verified
- The step on a real GitHub runner (needs a push; `DOCS_READ_TOKEN` and the `.docs-hub` path were
  checked against the existing checkout step only).

## Verdict
Ship.
- F2 applied by the orchestrator after review: `set -o pipefail` added to the step.
