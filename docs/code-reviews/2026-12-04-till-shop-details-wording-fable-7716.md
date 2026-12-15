# Fable text review: till "Shop details" status lines and the rejected bug-report line (ut-docs#7716 / #7738 / #7817)

Date: 2026-12-04. Reviewer: Fable 5.2, fresh context, roles `legal` + `ux` loaded (and `dev` for the edit gate).

**Owner delegation.** On 2026-12-04 the owner delegated approval of the till wording to Fable ("approve the text with Fable and then release it fast"). This record is that approval. The owner had already agreed to the 8 legal items on ut-docs#7716 (comment of 2026-12-03, "I am agree").

AI review, not legal advice; residual risk accepted by the owner on #7716.

Reviewed tree: worktree `temp/fast-1204/wt-rel`, universal-till `origin/main` 46cc30fbc. Cloud facts: ut-cloud `origin/main` db1a9d0e. Docs: ut-docs `origin/main`.

## Result

| Key | Verdict |
|---|---|
| `settings.shop_details.status_shared` | Approved, unchanged |
| `settings.shop_details.status_pending` | Approved, unchanged (one follow-up) |
| `settings.shop_details.status_not_collected` | **Changed** (two inaccuracies) |
| `settings.shop_details.status_held_older` | Approved, unchanged |
| `settings.shop_details.status_sent` | Approved, unchanged |
| `issuereport.status.failing_reason.rejected` | Approved, unchanged (one suggestion) |
| `settings.shop_details.status_withdrawing` (glance) | **Changed** (wrong till named) |
| `settings.shop_details.status_off`, `status_stopped` (glance) | Consistent, unchanged |

With the two changes below, the till wording is approved for release.

## Facts relied on

| # | Fact | Source |
|---|---|---|
| F1 | The intake switch `till_shop_details_ingest_enabled` ships off. | ut-cloud `pkg/featureflag/keys.go:25,44` |
| F2 | While the switch is off and sharing is "on", the cloud ignores the seven values: not stored, not hashed. A withdrawal is applied whatever the switch says. | ut-cloud `internal/claims/shop_profile_till.go:113-118, 163-172` |
| F3 | The main till puts the `shop_details` block, with the values, in its sync report whenever sharing is on. The till only learns "not collecting" from the cloud's answer to a report that carried the values. | universal-till `internal/cloudsync/cloudsync.go:1622, 1787-1797, 2059-2075`; contract `reference/contracts/till-shop-details-v1.md` "Sync report" |
| F4 | The cloud does not keep the raw block elsewhere: it logs field names only, and the fleet record is built field by field without `shop_details`. | ut-cloud `internal/httpapi/handlers/stores_till_shop_details.go:28-30, 49-54`; `stores.go:1281-1285, 1457` |
| F5 | The city and country (tier 1) are applied whatever the switch says. | ut-cloud `shop_profile_till.go:108-112, 221-227` |
| F6 | A shop with an account can type address and contact details at my.; that write never changes the sharing record. | ut-cloud `internal/claims/shop_profile.go:346` (`SaveShopProfile`); contract "Reads" |
| F7 | Answer: `held` comes from the stored sharing state, `shared_since` is `sharing_changed_at`, `report: stored` only when the stored tier-2 hash equals this report's, `collecting` is the switch now. | ut-cloud `shop_profile_till.go:445-475` |
| F8 | Till mapping: stored+shared+date → `status_shared`; not_stored+not collecting+held shared → `status_held_older`; not_stored+not collecting+held none/withdrawn → `status_not_collected`; missing/malformed answer → `status_sent` with the till's answer time; digest mismatch, "waiting" or bad date → `status_pending`. | universal-till `internal/shopdetails/answer.go:56-107`; `internal/pages/shop_details.go:183-229` |
| F9 | The answer is recorded only from a 200 or a 402 body. | universal-till `cloudsync.go:1892, 1933` |
| F10 | The sharing and withdrawal state are shop-wide keys (`shop.details.*`), so a joined till shows the same line; only the main till sends. | universal-till `internal/shopdetails/shopdetails.go:54`, `answer.go:13-26`; contract "Till side" |
| F11 | A bug report is "rejected" on a final 400/413/422. The cloud refuses an empty note before it stores anything. The till keeps the report locally and never posts it again. | universal-till `internal/issuereport/bundle.go:133-139`, `internal/cloudsync/issue_reports.go:119-124, 156-159`; ut-cloud `internal/httpapi/handlers/issue_reports.go:382-391`; ADR-0242 |

## Per key

### `settings.shop_details.status_not_collected` — CHANGED

- **Old:** `Universal Till is not collecting shop details yet, so it holds none of yours. Your main till sends them once it starts.`
- **New:** `Universal Till is not collecting these details yet. Your main till sends them when it connects, but Universal Till does not keep them until collecting starts.`
- **Why (High, likely):** this is the line every shop sees at release, because the switch is off (F1).
  1. "Your main till sends them once it starts" is false. The till already sends the values at each connection; the cloud drops them (F2, F3). A notice that says data is not sent while it is being transmitted fails the transparency duty (UK GDPR Art. 5(1)(a), Art. 13) and contradicts legal record s.6a/6c ("While it is ticked, your main till sends the details you entered to our cloud").
  2. "it holds none of yours" overstates. The cloud holds the city and country from the same card (F5; the card's own help line says the town or city is always sent), and may hold address and contact details the shop typed at my. (F6).
- **New text checked against the facts:** not collecting (F1); sent at each connection (F3); not kept (F2, F4); kept once collecting starts, with no date promised (F2: the same report applies once the switch is on). "these details" is the wording of the approved tick label and notice (s.6a). It claims nothing about what the cloud holds from other sources. True for `held` none and withdrawn.
- 158 characters (old: 118). No placeholder. It wraps like the other lines; no layout change.

### `settings.shop_details.status_withdrawing` — CHANGED (found in the consistency glance)

- **Old:** `Sharing stopped. Universal Till deletes its copy at this till's next connection.`
- **New:** `Sharing stopped. Universal Till deletes its copy when your main till next connects.`
- **Why (Medium):** only the main till sends the withdrawal, and the line also shows on joined tills (F10). On a joined till "this till's next connection" names the wrong till, and the shop waits for a deletion that does not happen. The new wording is the approved s.6a wording (`share_stop`, `unshare_confirm`: "when your main till next connects") and matches `status_pending`. ux.md §8 had left this as a follow-up; it is a one-line English fix, so it is done here.

### `settings.shop_details.status_shared` — approved

- **Text:** `Shared with Universal Till since %s.`
- Shown only when the cloud's record was made from exactly this report and the state is shared with a valid date (F7, F8). The date is the time the sharing state or notice version last changed, which is what "since" says (ux.md §3).
- Residual (Low): if the cloud refuses one field's value, the rest still counts as stored. The till checks the same rules before sending, so this needs a till/cloud rule mismatch.

### `settings.shop_details.status_held_older` — approved

- **Text:** `Universal Till holds an earlier copy of these details, shared since %s. Your latest changes are not collected yet.`
- Shown only when the cloud's state is shared, this report is not the stored one, and the switch is off (F7, F8). It neither says the cloud holds nothing nor that the new values were stored. It does not say the changes are unsent, so it does not repeat the error fixed above.

### `settings.shop_details.status_sent` — approved

- **Text:** `Sent to Universal Till on %s. It has not confirmed that it stored them.`
- Shown when the answer carries no usable block: an older cloud, a guard that did not hold, a malformed answer (F8). The date is the till's own answer time, recorded only on a 200 or 402 (F9), so "sent" is true and "stored" is not claimed. Meets the rule "not confirmed stored".

### `settings.shop_details.status_pending` — approved

- **Text:** `Will be sent at your main till's next connection.`
- True for an edit not yet answered, offline, and the "waiting" state (the block goes out again at each connection). Names the main till, correct on joined tills.
- Follow-up (Low, needs code, not wording): with "Send usage facts" off and no earlier answer, this line shows above `status_stopped` ("Nothing is sent while..."). The second line is the true one. The card should show only the stopped line in that case.

### `issuereport.status.failing_reason.rejected` — approved

- **Text:** `The cloud could not accept this report, so it will not be sent again.`
- Accurate (F11): the cloud refused it for good and the till does not retry. For the ADR-0242 case (an old voice-only report) the cloud stored nothing, and the text does not claim otherwise. "The cloud" is the word the sibling reason lines already use.
- Suggestion (Low, not blocking): the line does not say what to do next. A later change could add "If the problem is still there, send a new report."

### `status_off`, `status_stopped` — consistent

- `Not shared. These details stay on this till.` matches the approved `setup.details.kept_local` (s.6a).
- `Nothing is sent while "Send usage facts" is off (Settings > Privacy).` matches the built switch for shop details and the s.6b path names. A pending withdrawal is still sent, which is in the shop's favour.

## Changes left in the worktree (not committed)

Worktree `temp/fast-1204/wt-rel`, new branch `fix/7716-shop-details-wording`, one file:

- `web/locales/en.json` line 4355 (`status_not_collected`) and line 4359 (`status_withdrawing`).

`web/i18n-meta/en.meta.json` is unchanged: no key or placeholder changed, and `guard-i18n-meta.sh` passes. No other locale touched (ADR-0160).

Checks run on the changed tree:

- `go test ./internal/pages -run 'ShopDetails|MyReports'`: ok
- `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-compliance-claims.sh`, `guard-competitor-naming.sh`: all exit 0

Not checked: no driven run and no screenshot at 1024×600 or 360px (the new line is 40 characters longer than the old one and sits in a wrapping paragraph); German and RTL rendering wait for Weblate.

## Follow-ups (outside "en.json only")

1. `web/help/en/shop-details.md` line 32 still says "not collecting shop details yet and holds none of yours". It has the same overstatement as the old line and should follow the new wording.
2. `en.meta.json` description of `status_not_collected` says "holds none from this shop"; align it so translators are not steered back to the old claim.
3. `status_pending` shown together with `status_stopped` (see above).
4. A next step on the rejected-report line (see above).
5. Other locales: both changed keys need re-translation in Weblate.
