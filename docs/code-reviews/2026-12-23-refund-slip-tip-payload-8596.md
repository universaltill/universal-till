# Refund slip text and tip payload proof (ut-docs#8596)

Pre-flight: card re-read with comments; lane label ours; no other lane on the card; no other branch or PR names 8596.

What changed: a payment plugin's refund answer may carry `receipt_text`. Core now keeps it on the return's payment (same sanitising and 4,096 cap as a sale's) so the refund receipt prints it. The shared test card plugin records each authorize payload per test database, and new tests prove `tip` reaches the plugin (JSON tender and the pay-screen tip fields) and is absent on a leg with no tip. Help: printing and payments pages.

Card items checked and found already done: the pay screen has a tip row before the method buttons (`payments.tips_enabled`, ut-docs#7107), and the reader picker form includes the tip fields; the cloud authorize binding bounds `/requested_amount/tip` between 0 and the amount (ut-cloud `teya_relay_scope_test.go`).

Split off: the reset-archive column (migration 175, branch `fix/8596-archive-slip`, waits for migrations 173 and 174), and the cloud journal / LAN copy of the slip (needs an ADR-0276 and ADR-0155 allow-list decision).

Independent review (Opus, read-only, fresh agent): no blockers. Traced every path through the refund handler: the slip is attached only after a delivered refund hook, only to the return's single payment, never logged, never sent to the fiscal signer; a replica's return carries it in the journal replay. Fixed: the printing help section now covers refunds and says an over-long slip is left out whole (it said "cut off"); the payload log is deleted in test cleanup. Accepted: when the provider refunded but the return could not be saved, the slip is lost with the rolled-back return (the provider keeps its own copy; the "Refunded, no return recorded" row still names the receipt).

TDD: `TestReceiptText_RefundSlipStoredAndPrinted` failed before the change (`return receipt_text = ""`) and passes after. The tip payload tests pin behaviour that already existed.
