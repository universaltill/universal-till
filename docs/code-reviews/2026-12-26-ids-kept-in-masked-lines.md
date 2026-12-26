# Review: ids stay readable in masked log lines (2026-12-26)

- About 1 in 200 sale and request ids passed for an IBAN in the problem list and in bug reports, so a warning no longer named the sale or the payment. `maskContacts` now looks for IBANs with the ids blanked out.
- Only a full id (8-4-4-4-12 hex) is left alone. An IBAN before, behind or glued to an id is masked.
- Tests: `TestMaskLineKeepsIDsAndStillMasksIBANs`, with the two ids CI failed on; red before the change.

Independent review: the verdict is a comment on PR #3187.
