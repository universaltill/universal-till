# First-run notices in one language, an honest read record, a prompt language pack (ut-docs#9045, part A)

Independent review by an agent that wrote none of the code. A separate Tester
passed it after one fix round. **Verdict: ready to commit. The pull request is
opened but NOT merged:** the rule "a notice is wholly one language" differs from
accepted ADR-0160 §6 (fallback text by text). The product owner has been asked on
the card whether part A may merge before the proposed §13 (ut-docs#9062) is accepted.

Pre-flight: help topic updated (`web/help/en/shop-details.md`); docs-shots updated
(`shop-details` in ar, fa, tr, and the manifest; guard green); README n/a (says
nothing about this); reference page and ADR deferred → ut-docs#9062; `en.json` and
`en.meta.json` n/a (no new key); plans, plugin contract, cloud screens n/a.

## What ships

- **One language per notice.** The privacy and registration notice (27 lines) shows
  in the reader's language only when every line has a text there; otherwise all of
  it is English. The sharing notice beside the contact details (12 lines) follows
  the same rule, decided on its own. The lists are in
  `internal/noticeread/text_keys.go`; the rule is in `httpx.T`, so templates and Go
  code both follow it.
- **`lang` and `dir` on the notices**, so an English notice on an Arabic page reads
  left to right.
- **The read record names the language on screen.** The wizard, `/notice-read` and
  Settings → Privacy post it in a hidden field, `notice_lang`.
- **Finishing set-up wakes the plugin update scheduler**, so an online till looks for
  its language pack at once.

Until part B (approved Arabic first-run texts in the binary, waiting on §13) an
Arabic first run shows these notices wholly in English and records `en`.

## The read record is not tamper-proof

The server records the posted language only when it is `en` or the request's own
language (normalised); anything else, or no field, is `en`. A hand-made request from
the shop's own manager can therefore still record, say, `ar` for a page that showed
English. Accepted: only that shop's manager can send it, the till's own forms never
do, and the shop already controls its own database. A signed token would not change
that. The record is good evidence of what an unaltered till showed, not proof against
the shop that holds it.

## Findings

| # | Severity | Finding | Result |
|---|---|---|---|
| 1 | Low | The tests that keep the key lists complete read a fixed list of templates. A notice line on a new page or partial would have been missed | Fixed: they read every template under `web/ui`. A probe partial with an unlisted key turns the test red |
| 2 | Info | A forged `notice_lang` can name the request's language | Accepted, see above |
| 3 | Info | The lists are matched by key name. A line with a name outside the known patterns is caught only inside a sharing block | Accepted; the comment on each list says a new line belongs there |

## Checked, no finding

- **Every confirming path** uses the posted, checked value: the wizard (read before
  anything changes the shop's language), `/notice-read`, Settings, and the manager-PIN
  prompt, which carries the field. Nothing works the language out again at submit.
- **The fallback never claims too much:** a missing, foreign or malformed value is `en`.
- **Escaping:** the attributes go through `html/template`; the one hand-built hint
  escapes the language, and its `dir` is one of two constants.
- **The nudge** never blocks (buffer of one, dropped when one is pending). It is not
  sent after a refused set-up, a failed cloud pairing, or when the till is known to be
  offline. While reachability is still unknown, one background attempt can happen.
- **No double pass:** the scheduler's single goroutine takes both the nudge and the
  timer, so they run one after the other. The other caller of the pass
  (`sync_admin.go`) runs on a joined till, where the pass only counts. A manager
  pressing Update during a pass was possible before and is unchanged.
- `ar.json`, `fa.json` and `tr.json` are untouched. No SQL, money or migration change.
- The three pictures were looked at: notice in English, left to right, page around it
  unchanged. In Turkish "WHAT IS SENT" no longer has a dotted İ. The commit must not
  carry `Docs-Shots-Unchanged: true`.

## Tests

With `TZ=UTC` (ut-docs#8938): build, vet, gofmt; `noticeread` and `httpx`; the notice,
nudge and scheduler tests of `internal/pages` with `-race`. Guards: docs-shots, i18n,
data-access, help-topics, help-drift, RTL CSS, compliance-claims, fixed-dates. All pass.

Five production changes were broken one at a time, and the tests went red each time:
the one-language rule, the check of the posted language, the wizard's record taken at
submit, the pairing and offline conditions of the nudge (together), and a key removed
from the list.

Not run here: the full Go suite, Playwright and golangci-lint (CI runs them; the
developer's lint run was clean, before the test change in finding 1). Not seen in a
browser by anyone: a notice wholly in Arabic, which needs a pack or part B; handler
tests cover it.

## Left for later, not in this pull request

- English fallback with the full stop at the wrong end, on a right-to-left page: the
  `/notice-read` address line and "Your choice" heading; the wizard's contact-details
  title, hint, labels and buttons.
- `settings.shop_details.locate_explain` is marked legal but is in neither list.
- Part B: the approved Arabic texts.
