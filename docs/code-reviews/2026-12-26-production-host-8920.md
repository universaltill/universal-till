# The production host of fiskaltrust (ut-docs#8920)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a. The owner accepted the ADR-0226 amendment on 2026-12-27. No shop signs for real before the list "before the first real sale" is complete.**

## What changed
- The list of provider hosts names one production host, for fiskaltrust only, inside `provider_permissions` only.
- Each host belongs to one environment. A shop in the sandbox can never reach production, and a shop in production can never reach the sandbox.
- The production host counts only while the shop's switch for real signing is on and the shop is known not to be a test shop. It is read at every call; anything unknown or unreadable closes it.

## Risks
- It opens no shop by itself: the plugin still has no production PosSystemId and refuses production before any request.
- An older till refuses a plugin release that names the production host and keeps the version it has. The release needs `min_pos_version` of the first till with this change; ut-cloud checks it.
- Cloud mirror: ut-cloud `pkg/manifest/provider_permissions.go`, same card.

## Tests
Seen failing first, then passing: twelve combinations of country, provider, environment, switch and test mark, both hosts each time; the switch going off; manifests with the host in the right and wrong places. No production address was called.
