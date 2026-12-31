# Review: place suggestions and data credits (ut-docs#8845)

Independent review, not by the author. **Verdict: good, no change needed.**

- Waiting: the first failure follows the server's Retry-After, later ones wait longer, up to a day. "Not published" and "turned off" are asked again after a day.
- A download is used only when its size and sha256 match the list, it unpacks within the limit, and it is the pack that was asked for. A damaged file is removed.
- Without a connection or a pack the address fields stay plain text. Nothing runs on the sale path, and downloads wait while somebody is selling.
- The credit line comes from the pack and is shown as text, word for word, under the suggestions and on About. It names the licence address and says the data was changed. The Unicode copyright line comes from the installed licence, with no fixed year. No Royal Mail line, as UK postcodes are not shipped.
- Towns are found as typed (Köln) and in plain letters (Koeln); `%` and `_` are ordinary text.

Checked: tests of the changed packages, lint, and the language, help, layout and public-link guards.
