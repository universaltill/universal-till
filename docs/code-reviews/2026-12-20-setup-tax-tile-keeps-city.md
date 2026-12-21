# Review: setup wizard keeps the town or city through the German tax tile (2026-12-20)

## Change
Step 3's German tax tile has two small forms of its own (Install, Skip for now)
that posted only `country` and redirected to `/setup?tax_country=DE...`. The
redirect re-rendered step 2's required town or city (ut-docs#7717) empty, so the
operator finished the whole wizard and was sent back to step 2 at "Start
selling". Every German setup went through it.

Fix: both forms also post `city`; the handlers validate it with `setupCity`
(`config.NormalizePlaceName`) and append `&city=` to the redirect; `renderWizard`
puts a valid city back into step 2's field on a GET with an honoured
`tax_country` resume only.

## Found
Plugin test run 2026-12-20 on a German test till built from origin/main:
Germany, Berlin, Next, Install on the tax tile, then all steps, "Start selling"
returned to step 2 with "Enter your town or city".

## TDD
`internal/pages/setup_tax_tile_keeps_city_test.go`: forms carry the city,
both redirects carry it, the resumed page restores it, invalid or stray values
are not echoed. The first three failed before the fix and pass after it.

## Independent review
Fresh reviewer agent, no findings: every wizard-bound redirect in both handlers
builds on the city-carrying `resume`; the echo goes through `html/template`
attribute escaping and `NormalizePlaceName`; the Location header is a fixed path
with `url.QueryEscape`; `city` is in the same Alpine `x-data` as `country`; the
new GET block never runs on a POST re-render.

## Driven run
Fixed build on the Mac (own data dir, registration off): Germany, Berlin,
Install, then Skip; the city field still read Berlin after each round-trip, and
"Start selling" completed in one pass (`store.city` = Berlin).
