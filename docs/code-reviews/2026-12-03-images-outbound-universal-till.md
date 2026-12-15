# Review: till allows push_fields "image" (ADR-0212, ut-docs#6975, ut-docs#7821)

Combined Tester + Reviewer, batch "outbound image push" (ut-cloud, ut-plugin-channel-shopify, ut-infra, universal-till).

## What shipped
- `internal/plugins/manifest_channel.go`: `"image"` added to `channelPushFields`, so a channel plugin
  manifest listing it (Shopify 0.9.1) is no longer refused at install (the ut-docs#6975 symptom 1).
- `internal/plugins/manifest_channel_test.go`: the "every field" case now lists `image`.

## Findings
- None blocking in this repo. The list now equals ut-cloud `pkg/manifest.channelPushFields`
  (already had `image`); the Tester diffed both lists and the plugin's `check-push-fields.sh` ALLOWED.

## Extra verification
- Tester: mutation removing `image` fails `TestParseManifest_ChannelPushFields` and a throwaway test that
  parsed the real Shopify 0.9.1 manifest; `go test -timeout 40m ./internal/plugins/...` ok; guards ok.
- Reviewer: `go test ./internal/plugins/ -run TestParseManifest_Channel` ok; `gofmt -l` clean.

## Deferred / release order
- Tills released before this change still refuse a manifest with `image`: the Shopify 0.9.1 release
  must wait until a till release carrying this change is out (there is no min-till-version field on
  manifests). Tracked on ut-docs#6975.
- `internal/plugins` takes ~17 min on a loaded machine and exceeded the default `go test` 10 m timeout
  (pre-existing; worth a CI timeout check).

Pre-flight: till user-visible behaviour: n/a (validator only, no screen or help topic lists push_fields); manifest field: both mirrors updated (till here, ut-cloud `pkg/manifest` already had it), ADR-0002 taxonomy n/a (no new type); `en.json`: none; README: n/a; ADR: ADR-0212 Accepted (ut-docs#7821), no change; review record: here; follow-ups: release order above on ut-docs#6975.

Verdict: approve.
