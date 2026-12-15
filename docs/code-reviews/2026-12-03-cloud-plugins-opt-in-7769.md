# Code review: Plugin Store cloud badge/filter, no install of cloud plugins, type labels (ut-docs#7769)

Date: 2026-12-03. Reviewer: Opus 5.5 (independent combined reviewer, batch fast-1203/cp).
Branch: feat/7769-cloud-plugins. Full report: temp/fast-1203/cp/reviewer-report.md.

## What shipped
- marketplace client: `Hosts`, `ChannelKind`, `IsCloudHosted()` (no hosts -> channel type = cloud).
- Store page: Cloud badge, synthetic Cloud filter chip, detail panel (link / plan / neutral with QR),
  no Download/Install, stale failed row ignored, "unassigned" vendor hidden.
- Store download/install refuse cloud listings (409, neutral text) from the cached catalogue and from
  the manifest (`ErrCloudHostedPlugin` -> neutral `plugins.install.error.cloud_only`, never "compatible").
- `httpx.PluginTypeLabel` + `pluginTypeLabel` template func (never a raw key); `plugins.type.channel/layout/other`.
- `entitlement.PlanAtLeast`; `enroll.MyShopPluginsURL`; help plugins.md + channel-orders.md.

## Findings
| # | Sev | Finding | Status |
|---|---|---|---|
| I1 | Important | `MyShopPluginsURL` -> `<cloud>/plugins?…`: route does not exist in ut-cloud; "Open in my." and its QR are dead links in link mode | open (ut-cloud redirect; ship cloud first) |
| L2 | Low | Cloud catalogue never sends `channel_kind`, so marketplace/delivery listings use the Shop rung on the till | open (ut-cloud one field) |
| N1 | Nit | help/en/plugins.md says "Open Plugins in my." and "See plans"; UI says "Open in my." and "See plans and billing" | open, trivial |
| N2 | Nit | Cloud badge: aria-label on a role-less span with aria-hidden children | optional |

## Verification
- go build ./..., go vet (pages, plugins, httpx, enroll, entitlement) clean.
- go test httpx, enroll, entitlement, plugins/marketplace PASS; pages -run Store|Cloud|PluginType|Channel|Subscription|PlanPurchase PASS;
  plugins -run Classify|CloudHosted|CanonicalType|Label|InstallStatus|TypeLabel PASS (reviewer run).
- Tester drove the store unpaired at 1024x600/1280x800 (neutral mode only; link/plan modes not driven).

## Verdict
Changes required: I1 (dead link) before release; N1 trivial.

## Deferred
- `make docs-shots` on Linux (plugins-store.png with the Cloud chip).
- Full internal/plugins suite on CI (slow on macOS).

Pre-flight: till user-visible behaviour -> web/help plugins.md + channel-orders.md updated (N1 label
drift), docs-shots deferred (Linux); new en.json keys -> en.meta.json updated (13 keys, English only);
plugin type labels -> ADR-0002 taxonomy unchanged, every canonical type has a key (guard test);
manifest field n/a (hosts read only); README n/a; review record: this file.
