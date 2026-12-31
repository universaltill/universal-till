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
- Known gap in the data, not here: the DE pack names its regions and some towns
  in English (Bavaria, Munich), so typing "Bay" or "Mün" does not find them.
