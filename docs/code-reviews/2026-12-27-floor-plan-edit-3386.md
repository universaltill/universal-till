# Review record: the floor plan edited from my. (ut-docs#3386, editing)

Date: 2026-12-27. Branch `feat/3386-my-floor-plan`, on top of the report commit `e87e8ce9b`. **Independent review: approved by a417dd10f0d999d01 at af14174c6a403f55b3f26ef9a0537fffbbc66d1e.**

## What changed

- Three directive types that were reserved now do their work, on the main till only: `save_table` (add or change name, area,
  seats, shape), `set_table_enabled` and `set_floor_plan` (positions).
- Each edit carries the values the editor saw. The till writes only while its row still has them, in the UPDATE itself, so
  a change made at the till between the check and the write is not lost either. Otherwise it refuses with "changed on the till
  in the meantime".
- The same checks as the till's own page (64 bytes, 0 to 999 seats, position inside the canvas) and the same audit entries.

## Decisions to check

- An edit whose result the till already has counts as applied: a directive that is delivered twice does not turn into a refusal.
- A table with an open order can be moved and deactivated, as on the till's own page.
- The guest token is made when a table is added and no edit touches it.
- `set_floor_plan` takes each table on its own: the ones that did not change are moved, the others are named in the refusal.
- No migration. The refusal key reaches my. as a key only with PR 3193; without it my. recognises the message's fixed start.

## Tests

Red first (8 tests, "not supported"), then green: `internal/pages/cloudsync_floor_plan_test.go`.
Real run against a local cloud: move, change, add, off, on, a change refused because the till was first, QR tokens unchanged.
