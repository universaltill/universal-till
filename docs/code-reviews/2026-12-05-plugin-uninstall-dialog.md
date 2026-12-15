# Review: generic plugin uninstall dialog (ut-docs#70)

Reviewer: Fable (author Sonnet). Tester: separate agent, real driven run.

What shipped: uninstall dialog on /plugins: generic warning, "Export its data first" link when the
plugin has exports, "Delete its saved data now" checkbox (off by default) when it has saved data,
retained plugins (keep_years) show the reason instead of the box, plugindb.HasData, help topic,
generic css `.plugin-view > * {flex-shrink:0}` (overlay table was squeezed to 29px), Playwright specs.
No plugin-specific names in core.

Findings: U1 false-pass e2e (fixed, mutation shown failing); U2 retained plugin showed an impossible
action (fixed); U3 unused key (removed); U4 focus return (restored); U5 Go markup test (hardened);
U6 delete-now does not reach replica tills (accepted, card). Tester: native-confirm-6116 spec updated;
touch targets 44px.
Verification: build, vet, gofmt; targeted pages/plugins/plugindb tests, full go test earlier (only two
vendored-schema tests fail, also on pristine main: sibling ut-docs checkout differs); Playwright 16 pass;
screenshots at 1024x600 and 360x800 viewed. Not verified: real touch, RTL, German wrap.
docs-shots: manifest not hand-edited; regeneration needs Linux fonts (CI).
Verdict: APPROVE.
Pre-flight: till help updated (plugins.md); en.json + en.meta.json; docs-shots regenerate in CI; ADR n/a (ADR-0121 s8, ADR-0247); review record this file.
