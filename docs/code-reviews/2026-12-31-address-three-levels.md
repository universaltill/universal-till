# Address form: country, region, town, postcode, then the street

Owner request 2026-12-31. Shop details and customer addresses share the form.

- The town box asks with nothing typed and gets the 30 biggest towns of the
  chosen country and region (`/ui/refdata/lookup?kind=cities`, empty `q`).
- `kind=known` tells whether a town and postcode are of a country or region.
  After another country or region is picked, what is known not to be there is
  emptied and named under the postcode. A town neither side knows stays: the
  packs do not have every village. A found address fills all fields and is
  never emptied.
- The region list ends with a row that turns it back into a text box.
- All answers come from the installed pack; nothing leaves the till.
- Packs with local names show Bayern and München, found by Bavaria and Munich
  too. An older pack without them still shows its one, partly English, name.
- Independent review and its fixes: `2026-12-31-till-address-release.md`.
