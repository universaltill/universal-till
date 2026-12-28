# Review record: the floor plan is reported to my. (ut-docs#3386, view)

Date: 2026-12-26. Branch `feat/3386-my-floor-plan`, built on `d2557e2de`. **Independent review: approved by a417dd10f0d999d01 at af14174c6a403f55b3f26ef9a0537fffbbc66d1e.**

## What changed

- The check-in key `floor_plan` was reserved and always empty. It now holds every table, the ones turned off too: id, name,
  area, seats, shape, position and on/off, in the order of the till's own editor.
- No table yet is an empty list, so the cloud can tell "no tables" from "this till does not report". A read error sends
  nothing, and the cloud keeps the plan it has.

## Decisions to check

- The guest token of a table is not in the report, nor whether an order is open on it. A test reads the whole JSON for both.
- No migration, no new setting. Nothing changes on the till's screens.

## Tests

Red first (null instead of a list), then green: `internal/pages/cloudsync_floor_plan_test.go`.
