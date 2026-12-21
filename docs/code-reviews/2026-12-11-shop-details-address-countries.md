# Shop details address form, all countries, postcode lookup (2026-12-11)

Status: debug-mode work in progress; owner review in a browser before any push. Independent review and the full gate run after the owner says "good".

## Scope
- Settings > Shop details reordered as an address (country, postcode + Find address, street, building, town or city, contact), required fields with inline validation, Save disabled with an explanation, consent text clipped to two lines with a More button, notice collapsed.
- One country list (`internal/countries`, ISO 3166-1 plus XK) with names as `country.iso.<code>` keys (en.json + en.meta.json), sorted by the UI language's collation; used by the wizard (search box over every country) and the Shop details country pick.
- Postcode lookup (`internal/addresslookup`): server-side, https only, TLS verified, no redirects, private/loopback/link-local refused at dial time, 6 s timeout, 32 KiB cap, only country + postcode sent. Provider: zippopotam.us (free, no key). No country-specific code (retry with the first block of the postcode).
- "Use my current location": per-failure messages; coarse position first, precise second. Android: WebChromeClient geolocation callback + ACCESS_COARSE_LOCATION in the sideload flavor only.
- Cloud copy rule (`shopdetails.Reconcile`): empty here + filled in the cloud = take the cloud value; both filled and different = list, newer side tagged, manager picks; never silent overwrite. The till has no inbound channel for the cloud copy yet (see the cloud-side card in the PR).

## Findings to verify
- Position handling: coordinates are read in `shop-locate.js` into two locals, posted in the body, forwarded by `geolocate.Reverse`; never stored, logged or put in an error (unchanged, re-checked).
- Core neutrality: first lookup design named countries (GB provider, country lists); replaced by a country-free design after `guard-core-neutral` flagged it.
- The Settings form's Save is strict (every required field); the wizard and API stay lenient. Erasing details from the till moved from "empty the fields and save" to a **Remove details from this till** button (legal wording of `settings.shop_details.remove_hint` adjusted, needs the legal pass).
- Not verified: real Android WebView/GPS, Android goldens (gradle merged manifests), docs-shots, translations.
