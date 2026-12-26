# Review record: webhook fields of a direct delivery channel (ut-docs#6988)

- Scope: `internal/plugins/manifest.go`, `manifest_channel.go`. ADR-0288 Decisions 6 and 7.
- Why: ut-cloud signs these fields. A till that drops one computes other bytes than the
  signature covers. A till still refuses to install a cloud-hosted plugin.
- New, all `omitempty` (a manifest without them signs as before): `answer`, `store_ref_pointer`,
  `order_ref_pointer`; under `verify`: `separator`, `timestamp_header`, `timestamp_unit`,
  `max_age_s`, `token_scheme`. New rule: `static_token`, delivery channels only.
- Seen failing first: `timestamp_unit` dropped on re-marshal; `static_token` refused.
- ut-cloud's upload gate stays the strict check of values; the till checks shape only.
- ut-cloud's `TestCanonicalManifestMirrorsPOS` run against this branch: the webhook types match.
  Its one difference left (`Actions`) comes from the cloud branch being behind its main.
- Merge order: together with the ut-cloud delivery core. Alone, it turns that mirror test red.

Wording: `channel_orders.refused.order_changed` told a refused accept to "cancel again"; now
"Check it and try again." in en, tr, ar, fa (tr, ar, fa not checked by a native speaker).

Independent review: pending.
