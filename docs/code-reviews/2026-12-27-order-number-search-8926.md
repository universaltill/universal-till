# The search for a free order number no longer reads every sale (ut-docs#8926)

**Independent review: pending.**

Every sale asks which numbers of the till's block are held by open orders. With all 99 numbers in the list SQLite chose the index on `status` and read every completed sale. The trial before signing would have made a signed sale pay for this twice.

## What changed

- `heldBySaleSQL` keeps SQLite off that index (`+status`), so it uses `idx_sales_display_no`. The question and the answer are the same.
- `BenchmarkCheckSale` closes the last day first, as a real shop does.

## Risks

- A shop that never closes its day still looks through all sales with these numbers.

## Tests

`display_no_plan_test.go`, seen red with the old plan. `TestDisplayNoHeldBlock_MatchesPerNumberLookup` compares the answers. Times before and after are in the pull request.
