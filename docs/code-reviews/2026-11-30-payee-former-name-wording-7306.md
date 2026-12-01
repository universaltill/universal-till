# Review: payee removal dialog says what the label becomes (ut-docs#7306, follow-up of the 2026-11-28 record)

Reviewer + Tester: orchestrator session (one English string, no code), owner decision 2026-11-30 (option 1 after trying the dialog on a test copy).

## Finding
The dialog said the name "is replaced by 'Former worker'". The code (`internal/pages/tips_payee_manage.go`) writes "Former worker " plus the first six characters of the worker's id so that several removed workers stay apart in the payout list, so the label is e.g. "Former worker 4f3a9b". The dialog did not mention the short code.

## Change
`reports.tips.payee_remove_confirm_paid` (en): "...replaced by "Former worker" plus a short code, for example "Former worker 4f3a9b", and cannot be recovered...". The rest of the sentence (the retention warning and the GB three years) is unchanged. The key stays `review: legal` in the meta file; the owner OKed the sentence with this addition on 2026-11-30. Only `en.json` carries this key (other languages come through Weblate).

## Verified
`go test ./internal/pages/ -run Payee|Tips|Locale` and `./web/locales` pass. The short code is a fragment of an opaque id, not personal data.
