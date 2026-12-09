# Review: removed payee stores a language-neutral code (ut-docs#7319)

Date: 2026-12-09 · Author model: Sonnet 5.5 · Reviewer: Opus 5.5 (independent) · Tester: Opus 5.5 (separate agent)

## Change
- `data.AuthRepo.RemovePayee(ctx, id, actorID, now)` no longer takes a name. A payee that allocations name is
  anonymised with display name `"~"` plus the first six characters of its id (`data.RemovedPayeeStoredName`).
  This value is not language text and cannot collide with a real payee, because a leading `~` is refused.
- One resolver, `workerDisplayName(locale, u)` in `internal/pages/reports_page.go`. It is used by the tips detail,
  the Worker filter (now a resolved `{ID, Name}` list), the yüzde usulü detail and "recorded by", the CSV export and
  the tips-suggest names. For a removed payee (`data.IsRemovedPayee`: the username marker `payee:~<id>`) it renders
  the new key `reports.tips.payee_former_name_code` ("Former worker {code}") through `httpx.TM` in the viewer's
  locale, and never uses the stored text. Rows stored before this change in another language, or with a `%!`
  formatting error, therefore render correctly with no migration.
- The old `%s` key `reports.tips.payee_former_name` and its `fmt.Sprintf(httpx.T(...))` call are removed.
- The code goes to msgfmt as a named type (`opaqueCode`). Without it, an all-digit code such as `569434` came out
  as "569,434" (number grouping). The new tests found this.
- Docs first: ut-docs#8069 (ADR-0063 Amendment 1, `reference/contracts/tips-suggest.md`) is merged.

## Findings (independent review: approve)
1. Low, fixed: the `withDeBundle` cleanup ignored a failure to reload the real locale bundle, so later tests could
   run on the stub bundle. It now reports the error with `t.Errorf`.
2. Low, fixed in ut-docs#8069: the ADR said "every till" shows the label. A follower on an older release shows the
   bare `~code` until it updates. That is accepted, and the ADR now says so.
3. Low, fixed: two assertions joined their checks with OR, so each passed if either half matched. The detail `<td>`
   and the `<option value=id>` are now asserted separately (regexp on the option).
- Nit, not changed: `RemovedPayeeCode` slices bytes. Ids are ASCII UUIDs.
- Out of scope, existing before this change: the yüzde usulü Worker filter uses `PayoutWorkers`, so a retired payee
  cannot be filtered there, although the contract keeps retired payees in the Worker filter. Filed as a follow-up.

## Verification
- Mutation checks by the Tester: six single changes (stored text, removed-payee branch skipped, the filter using
  `.DisplayName`, `opaqueCode` taken out, username marker ignored, and one more). Each turned the right tests red,
  and the tree was restored (same diff hash before and after).
- Gate: `gofmt` clean, `golangci-lint` 0 issues, 12 relevant guards exit 0 (i18n, i18n-meta, fixed-dates,
  data-access, help-topics among them). `go test ./...` passes. `internal/plugins` passed when run alone (968 s);
  it hit the 10-minute default only when run alongside `pages` on the test box, and CI runs it separately with 20
  minutes.
- Driven run (real binary, temp data dir): created a payee, recorded a 500-minor payout naming it, and removed it
  from a German request. The stored name was `~ad0c7b`. The tips report in en and de showed "Former worker ad0c7b"
  in both the Worker column and the filter; de falls back to English because the tree has no de pack, and locale
  switching was checked with tr. The CSV export shows the same label. No screenshots were taken, and RTL and dark
  theme were not checked; the English text and layout are unchanged.

Pre-flight: ADR-0063 Am. 1 + tips-suggest contract updated first (ut-docs#8069); help `web/help/en/reports.md`
already says "Former worker" plus a short code (unchanged); en.json + en.meta.json only (ADR-0160); no migration;
review record this file.

CI fix: `guard-docs-shots` flagged `reports_page.go` and `reports_tab_tips.html`. No screenshotted pixel changes: English text is unchanged, and the Worker filter renders the same name for every non-removed payee. The surface record (`web/help/img/manifest.json`) was refreshed with `update-docs-shots-surface-hash.sh`, as #7315 did.
