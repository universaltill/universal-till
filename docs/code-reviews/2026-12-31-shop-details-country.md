# Shop details: the customer address form, country included

Owner request 2026-12-30.

- **Why it was missing.** Shop details already used the shared address form, but
  passed no `ShowCountry`: the country sat in a control of its own and was a
  read-only line once set, because it has tax and fiscal effects.
- **Now.** One form for both. The shop's country is the form's searchable picker
  and posts `country` (still only `store.country`). A change needs a
  confirmation (`country_was` / `country_confirmed`), checked by the server; a
  page showing an out-of-date country never puts it back.
- **Safe path.** `shop_details_country.go` runs the invariant of the other
  writers (`fiscal_country_change.go`): owner only while a signing device is
  confirmed, the old country's posture cleared and audited, locale re-derived,
  base plugins queued, phone numbers re-normalised. A joined till writes through
  its main till. Who may not change it sees the name and a "?".
- **Fixed on the way.** After a save the card is drawn again in place, and its
  scripts did not run again (search, suggestions, validation, location were
  dead until a reload). The edit page of a customer address had no working
  picker or suggestions: the script stopped at the missing search box.
- **Setup wizard.** Checked, unchanged: its country step already lists every
  country with a search box. A till that joins is not asked for a country.

## Independent review (2026-12-31)

Reviewed by an agent that did not write the change. Verdict: ship after the
fixes below; each had a failing test first.

- **Fixed: an unknown country was dropped in silence.** A posted code that is in
  no list saved the rest and answered "saved". It is refused now (400) and
  nothing is stored. In the browser, text that is no country went back to the
  old name without a word, and Enter on it sent the form. Both address forms now
  say it under the field; Enter sends nothing; a full name typed is taken.
- **Fixed: order of the country list.** "ger" listed Algeria before Germany.
  Names that start with the text come first, then names that contain it.
- **Tightened:** a yes counts for one pick only; another pick asks again.
- **Checked, no finding.** On this form a change needs the confirmation, the
  settings permission and, with a confirmed signing device, the owner (a PIN
  given by a manager does not lift that). A joined till writes through its main
  till, which runs its own checks. A found address never replaces the shop's
  country. The cloud's shop details sync never writes a country
  (`internal/shopdetails/profile.go`). Only `store.country` holds it. Every
  country can be picked; the list is in the page, so it works offline.
- **Looked at** in the browser: 1280x800, 390x844 and right-to-left. Rows are
  44 px high.
- **Known, unchanged:** the raw key editor (All Settings), the older settings
  save and the cloud's `set_setting` also write `store.country`. They clear the
  old country's signing state as before (the two screens also check for the
  owner) but do not ask this form's question.
- **Manual pictures.** `make docs-shots` in a Linux container (280 passed). Kept:
  the four `shop-details-card.png`. Left out: `tips-payees.png`, where only
  today's date differs.
