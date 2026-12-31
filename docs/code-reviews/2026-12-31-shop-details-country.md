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
