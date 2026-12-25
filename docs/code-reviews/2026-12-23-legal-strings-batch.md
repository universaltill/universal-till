# Review record: legal string batch of 2026-12-23

Cards: ut-docs#8686 (marketing-consent wording), ut-docs#8413 (German tax-office
sentence), ut-docs#8416 (card set-up phrase in the till's language),
ut-docs#8417 (small English fixes). Legal record: ut-docs
`legal-reviews/2026-12-23-legal-text-batch.md` and
`legal-reviews/2026-12-12-customer-marketing-consent-8120.md`. Accepted by Fable
review on the owner's delegation, 2026-12-23. AI review, not legal advice.

## What changed

- **Marketing-consent tick (ut-docs#8686).** `customers.consent.label` is now
  "Customer agreed to get offers and news from this shop"; a help line
  (`customers.consent.help`, new key, `review: legal`) stands under the tick on
  the customer form and in the manager's block of the customer panel, tied to
  the tick with `aria-describedby`. The status texts read "Agreed to offers and
  news" and "Not recorded". The old wording ("Marketing consent") did not say
  who agreed to what. No behaviour change: the tick is still never pre-ticked
  and the audit entry is unchanged.
- **German tax-office sentence (ut-docs#8413).** The guidance text gave one
  month for a new recording system and none for one taken out of use; it now
  gives both.
- **Card set-up phrase (ut-docs#8416).** The warning screen printed the phrase
  in the till's language, but the server compared the typed text with the
  English constant, so a translated phrase could never be accepted.
  `sdAckShown` returns the phrase the screen shows (translation, or English when
  the locale has none or has one with fewer than 8 letters); `sdAckOK` accepts
  that phrase or the English one, case-insensitively. The metadata tells the
  translator the phrase is typed by hand and sets `max_length: 32`.
- **Small English fixes (ut-docs#8417).** "Privacy policy" on About; "Earliest
  entry made" on the three day-end lines; straight quotes around "Send recovery
  receipt".
- Help topics `about`, `customers`, `multitill`, and their screenshots.

## CI finding after the push

The German render audit failed on "Privacy policy" on `/about`: the English
of an existing key (`about.privacy_link`) had changed, so the German pack's
translation of it became stale, the page fell back to English, and the audit
defers only new keys and keys whose English did not change. The link now has
a new key, `about.privacy_policy_link`; Weblate translates it after merge.
No pixel changes (same English text), so the surface record was refreshed
with `update-docs-shots-surface-hash.sh` instead of new screenshots.

## Tests

- `internal/pages/fiscal_device_setup_ack_8416_test.go`: written first, red
  (helpers missing). Covers a translated phrase, the English fallback, and the
  refusal of a phrase too short to guard a set-up that cannot be undone.
- `internal/pages/fiscal_device_setup_ack_http_8416_test.go` (build tags
  `tsecryptovision tsesim`, name matches the CI filter `SigningDevice`): a
  German phrase from a locale file is printed by the warning screen and
  accepted by the start request; a wrong phrase gets 422. Reverting the POST
  handler to the English constant makes it fail (checked by hand).
- `internal/pages/legal_strings_1223_test.go`: pins the English wording, the
  help line under the tick, and that the tick is not pre-ticked.
- Four pinned tests updated for the changed strings.

## Independent review

A separate Fable agent read the diff before the push. No High finding. Fixed
before the push: any non-empty translation of the phrase was accepted, so a
language pack could reduce it to two letters (now at least 8 letters, else
English); only the helpers were tested (handler test added); the help line had
an inline style and no link to the tick for screen readers. Left open:
`sdAckOK` does not fold the Turkish dotted and dotless i; the English phrase is
always accepted, so nobody is locked out.

## Local gate

`gofmt`, `go build ./...`, `go vet` (with the hardware tags for
`internal/pages`), `golangci-lint` (0 issues), `shellcheck`, and the guard
commands of the CI build job were run locally. `go test ./...` ran through 92
packages, `internal/pages` among them (ok), before it was stopped to merge
main. Three packages failed for reasons outside this change: two tests compare
a vendored schema with the sibling ut-docs checkout of this machine, and one
timing test missed its 100 ms limit by 10 ms under a load average above 100.
Four guards cannot run on this machine (hosted-runner download, qemu, the
sibling ut-docs checkout). The packages after `internal/pluginchangenotice` in
the alphabet were not run locally; CI runs them.
