# Payment warnings show money, not minor units (ut-docs#8997)

For till 0.47.0. "amount 1200 EUR" for 12.00 now reads "amount EUR 12.00".

**Seen by the shop.** Every `Warnf` and `Errorf` line goes to the Problems list and, with the heartbeat, to my.

**Changed**
- `httpx.FormatMoneyCode`: ISO code, Latin digits, whatever the shop's display settings. The decimals are
  the ones the till writes the currency with (same rule as `saleCurrencyDecimals`), so a till that keeps two decimals
  for BHD is right too. `FormatMoneyIn` would be ten times off there, so it is not used.
- 11 payment warnings in `abandoned_tender.go`, `leg_attention.go`, `leg_reconcile.go`, `payment_leg_journal.go`,
  `pos_api.go`. "Payment outcome UNKNOWN" had no currency; it has one now.
- `sync_sales.go`, `sync_vouchers.go`: two errors that carried raw amounts into a problem. The errors themselves are
  unchanged, because other code matches on their text.
- `cloudsync_wire.go`: the answer to a price change from the cloud. No reader of the old text was found in ut-cloud or
  ut-my-shop.

**Left alone**
- The signing text in `fiscal_sign_journal.go`: fixed in the signing work. The test has an exception for that one
  text; remove it after the merge.
- Lines written with `log.Printf` or `Infof`: they do not reach the Problems list.
- Limits that say "minor units" themselves (highest price, highest voucher amount).

**Grouping of problems.** `internal/problemclass` matches on words, never on an amount. The till's list is in memory and
empty after an update, so old and new texts never meet there. Entries already stored in my. keep the old text.

**Tests.** `TestProblems_PaymentWarningsShowMoney` (EUR, JPY, BHD, also after log redaction),
`TestProblems_NoRawMinorUnitsInAWarning` (reads all Go files), `TestFormatMoneyCode`, and one each for the replay error
and the cloud answer.

Red first: with the old warnings the EUR, JPY and BHD cases failed and the scan named all 11 lines.

Independent review of 65de11093b50cfea3d8465da3b163b06941c6df3: approved by reading, on condition that the
TestProblems_*, TestFormatMoneyCode, TestCloudSetPrice_AnswersWithMoney, leg journal, reconcile, SyncSales and
SyncVouchers tests are green in 3209's CI.

- Low 1, fixed after that commit: the cause in "card refund SENT" could hold raw amounts (`errorTextWithMoney`).
- Low 2, for the signing work: its new text should use `FormatMoneyCode`. No effect in EUR.
- Six of the 11 warnings and the voucher line are covered only by the source test or not at all; accepted.
