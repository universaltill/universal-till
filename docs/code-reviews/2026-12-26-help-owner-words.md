
# Help pages found by owners' own words (2026-12-26)

Only the `keywords:` line of the help pages changes, in en, de, tr, fa and ar.
Example: "give money back" for refunds. For after v0.46.0. Measured in ut-cloud
(`internal/helpdocs/testdata/owner-questions.tsv`): with the new scoring there,
108 of 114 questions find the right page first, 63 without these keywords.

The search in the till's own help also reads keywords. The independent review
measured it: right page first for 80 of 108 questions, before 31. Four got
worse, because that search does not ignore common words such as "how"; giving
it the cloud's word lists is later work.

No native speaker has read the words. After merging, re-pin
ut-cloud's help index.

Independent review: approved. After it, "order from the table" moved from
self-order to tables, and "contactless" was dropped from payments: the pages
did not hold them.
